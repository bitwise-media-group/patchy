// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package investigation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kevents "k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/agentresult"
	"github.com/bitwise-media-group/patchy/internal/envelope"
	"github.com/bitwise-media-group/patchy/internal/heldresult"
	"github.com/bitwise-media-group/patchy/internal/jobs"
	"github.com/bitwise-media-group/patchy/internal/pause"
	"github.com/bitwise-media-group/patchy/internal/priority"
	"github.com/bitwise-media-group/patchy/internal/runarchive"
	"github.com/bitwise-media-group/patchy/internal/schedule"
	"github.com/bitwise-media-group/patchy/internal/stats"
	"github.com/bitwise-media-group/patchy/internal/templates"
)

// InvestigationPhaseIndex indexes Investigations by status.phase for the
// scheduler's slot accounting.
const InvestigationPhaseIndex = "status.phase"

// schedulerRequest is the singleton request every watch event maps to: one
// serialized decision point, with MaxConcurrentReconciles=1 as the mutex.
const schedulerRequest = "\x00scheduler"

// defaultCalibrationTimeout bounds the advisory rollup read in calibration.
// Generous for a cache hit, short enough that a cache that will never sync
// costs the launch a moment rather than the controller its only worker.
const defaultCalibrationTimeout = 5 * time.Second

// Runner is the subset of the jobs client this controller needs.
type Runner interface {
	Create(ctx context.Context, spec jobs.Spec) (string, error)
	Result(ctx context.Context, jobName string) (jobs.RunOutput, error)
	Status(ctx context.Context, jobName string) (jobs.Status, error)
	Delete(ctx context.Context, jobName string) error
}

// InvestigationReconciler grants bounded slots to pending investigations
// (severity-priority order), launches the agent Job, and applies the result
// when the Job completes.
type InvestigationReconciler struct {
	client.Client
	// Runner creates and observes agent Jobs (in the agents namespace).
	Runner Runner
	// Namespace the CRs live in.
	Namespace string
	// MaxConcurrent bounds simultaneously running investigations.
	MaxConcurrent int
	// MaxAttempts bounds analysis attempts per finding before Failed.
	MaxAttempts int32
	// ConfidenceThreshold gates automated remediation queueing.
	ConfidenceThreshold float64
	// Aging lifts long-waiting investigations.
	Aging schedule.AgingPolicy
	// InvestigateHarness/InvestigateModel are the harness id and canonical
	// model the analysis stage runs on, resolved at startup; the Job carries
	// them so its pod runs the harness its runner image was built for.
	InvestigateHarness string
	InvestigateModel   string
	// Archive writes each finished run to the long-term archive; nil keeps
	// transcripts in ConfigMaps only.
	Archive *runarchive.Archiver
	// Events receives the Warning an abandoned archive raises; nil discards.
	Events kevents.EventRecorder
	// Now tells time; nil means time.Now.
	Now func() time.Time
	// calibrationTimeout bounds the advisory rollup read (tests shorten it);
	// zero means defaultCalibrationTimeout.
	calibrationTimeout time.Duration
	// Log receives diagnostics; nil discards.
	Log *slog.Logger
	// APIReader reads the held-result ConfigMaps, which are not cached; nil
	// uses the client.
	APIReader client.Reader

	// held are the runs waiting for the pipeline to resume.
	held pause.Held
}

// Reconcile handles both the singleton scheduling request and per-object
// runs.
func (r *InvestigationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Name == schedulerRequest {
		return r.schedule(ctx)
	}
	return r.run(ctx, req)
}

// schedule grants free slots to the highest-priority pending
// investigations. Slot accounting comes from the cluster, never memory.
func (r *InvestigationReconciler) schedule(ctx context.Context) (ctrl.Result, error) {
	pl, err := pause.Get(ctx, r.Client, r.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pl.Suspended() {
		// No grants while the pipeline is suspended: the queue keeps its
		// order, and the resume wakes the scheduler.
		return ctrl.Result{}, nil
	}
	now := r.now()
	var list v1alpha1.InvestigationList
	if err := r.List(ctx, &list, client.InNamespace(r.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	running := 0
	var pending []schedule.Candidate
	for i := range list.Items {
		inv := &list.Items[i]
		switch inv.Status.Phase {
		case v1alpha1.RunRunning:
			running++
		case v1alpha1.RunPending, "":
			if !inv.DeletionTimestamp.IsZero() {
				continue
			}
			sev := v1alpha1.Level(inv.Labels[v1alpha1.LabelSeverity])
			pending = append(pending, schedule.Candidate{
				Name:      inv.Name,
				Priority:  priority.Score(sev, "", "", "", priority.DefaultWeights),
				QueuedAt:  inv.CreationTimestamp.Time,
				Paused:    pl.PausedBetween(inv.CreationTimestamp.Time, now),
				Expedited: r.expedited(ctx, inv.Namespace, inv.Spec.FindingRef.Name),
			})
		}
	}
	maxConcurrent := r.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = 3
	}
	for _, name := range schedule.Pick(pending, maxConcurrent-running, now, r.Aging) {
		if err := r.grant(ctx, name); err != nil {
			return ctrl.Result{}, err
		}
	}
	// Safety tick: re-inspect even if an event is lost.
	return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
}

// expedited reads the parent finding's expedite mark (cached client; a miss
// ranks the run normally).
func (r *InvestigationReconciler) expedited(ctx context.Context, namespace, finding string) bool {
	if finding == "" {
		return false
	}
	var fnd v1alpha1.Finding
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: finding}, &fnd); err != nil {
		return false
	}
	return fnd.Spec.Expedite != nil
}

// grant moves one investigation to Running (idempotent).
func (r *InvestigationReconciler) grant(ctx context.Context, name string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var inv v1alpha1.Investigation
		if err := r.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: name}, &inv); err != nil {
			return client.IgnoreNotFound(err)
		}
		if inv.Status.Phase != "" && inv.Status.Phase != v1alpha1.RunPending {
			return nil
		}
		inv.Status.Phase = v1alpha1.RunRunning
		return r.Status().Update(ctx, &inv)
	})
}

// run drives one investigation: launch its Job when granted, apply its
// result when the Job finishes, clean up on deletion.
func (r *InvestigationReconciler) run(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var inv v1alpha1.Investigation
	if err := r.Get(ctx, req.NamespacedName, &inv); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !inv.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, &inv)
	}

	switch inv.Status.Phase {
	case v1alpha1.RunRunning:
		if inv.Status.JobRef == nil {
			// A run granted just before the pipeline was suspended waits
			// for the resume to start its agent.
			if suspended, err := pause.Suspended(ctx, r.Client, inv.Namespace); err != nil {
				return ctrl.Result{}, err
			} else if suspended {
				r.held.Hold(req.NamespacedName)
				return ctrl.Result{}, nil
			}
			return r.launch(ctx, &inv)
		}
		return r.collect(ctx, &inv)
	default:
		return ctrl.Result{}, nil // Pending waits for a grant; terminal is done
	}
}

// artifactPollInterval paces a granted run waiting for its Repository's
// artifact to become Ready again (after a source-controller restart, it is
// re-fetched before any Job may use it).
const artifactPollInterval = 5 * time.Second

// launch creates the agent Job for a granted investigation. It waits while
// the Repository's artifact is not Ready: a Job created from a stale status
// would fetch a URL the artifact server no longer serves.
func (r *InvestigationReconciler) launch(ctx context.Context, inv *v1alpha1.Investigation) (ctrl.Result, error) {
	var fnd v1alpha1.Finding
	fndKey := types.NamespacedName{Namespace: inv.Namespace, Name: inv.Spec.FindingRef.Name}
	if err := r.Get(ctx, fndKey, &fnd); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	var repo v1alpha1.Repository
	if inv.Spec.RepositoryRef == nil {
		return ctrl.Result{}, r.fail(ctx, inv, &fnd, "aborted", "investigation has no repository artifact", nil, nil)
	}
	repoKey := types.NamespacedName{Namespace: inv.Namespace, Name: inv.Spec.RepositoryRef.Name}
	if err := r.Get(ctx, repoKey, &repo); err != nil {
		return ctrl.Result{}, err
	}
	if !repo.ArtifactReady() {
		if c := repo.ArtifactStalled(); c != nil {
			return ctrl.Result{}, r.fail(ctx, inv, &fnd, agentresult.OutcomePrepareFailed,
				fmt.Sprintf("repository %s artifact unavailable (%s): %s", repo.Name, c.Reason, c.Message), nil, nil)
		}
		return ctrl.Result{RequeueAfter: artifactPollInterval}, nil
	}
	handoff, err := templates.RenderFindingIssue(&fnd)
	if err != nil {
		return ctrl.Result{}, err
	}

	repoName := ""
	if fnd.Spec.Repository != nil {
		repoName = fnd.Spec.Repository.Name
	}
	jobName, err := r.Runner.Create(ctx, jobs.Spec{
		Repo:           repoName,
		Attempt:        int(inv.Spec.Attempt),
		Phase:          "investigate",
		Harness:        r.InvestigateHarness,
		Model:          r.InvestigateModel,
		BaseSHA:        repo.Status.ResolvedSHA,
		IssueMarkdown:  handoff,
		Kind:           string(v1alpha1.RunKindInvestigation),
		Owner:          inv.Name,
		Finding:        fnd.Name,
		ArtifactURL:    repo.Status.Artifact.URL,
		ArtifactDigest: repo.Status.Artifact.Digest,
		Calibration:    r.calibration(ctx, repoName),
		// A leaked secret's locations ride to the pod so the runner can
		// scrub the literal from everything the run emits.
		Secret:          fnd.IsSecret(),
		SecretLocations: jobs.SecretLocations(&fnd),
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("launch investigation job: %w", err)
	}

	return ctrl.Result{}, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Investigation
		if err := r.Get(ctx, client.ObjectKeyFromObject(inv), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		cur.Status.JobRef = &v1alpha1.JobReference{Namespace: jobNamespace(jobName), Name: jobName}
		return r.Status().Update(ctx, &cur)
	})
}

// jobNamespace is stamped for observability; the jobs client owns the real
// namespace, so this is cosmetic here (empty means "the agents namespace").
func jobNamespace(string) string { return "" }

// collect waits for the Job to finish and applies its result.
func (r *InvestigationReconciler) collect(ctx context.Context, inv *v1alpha1.Investigation) (ctrl.Result, error) {
	if meta.IsStatusConditionTrue(inv.Status.Conditions, v1alpha1.ConditionResultHeld) {
		return r.release(ctx, inv)
	}
	st, err := r.Runner.Status(ctx, inv.Status.JobRef.Name)
	if err != nil {
		if kerrors.IsNotFound(err) {
			// The Job vanished (TTL, manual delete) without a result.
			return ctrl.Result{}, r.settle(ctx, inv, heldresult.Result{Failure: &heldresult.Failure{
				Outcome: "aborted", Detail: "agent job vanished before reporting",
			}})
		}
		return ctrl.Result{}, err
	}
	if !st.Done {
		return ctrl.Result{}, nil // the Job watch re-queues us on completion
	}

	out, err := r.Runner.Result(ctx, inv.Status.JobRef.Name)
	if ns, ok := errors.AsType[*jobs.NeverStartedError](err); ok {
		// The pod died before the agent ran (most often the prepare step
		// failing to fetch the artifact). That Job can never report, so the
		// run fails and the finding re-queues within its attempt budget
		// instead of backing off on a Job that cannot succeed.
		return ctrl.Result{}, r.settle(ctx, inv, heldresult.Result{Failure: &heldresult.Failure{
			Outcome: agentresult.OutcomePrepareFailed, Detail: ns.Detail(),
		}})
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	// Persist before applying: this is the only moment the conversation is
	// still readable, since the Job's TTL takes the pod and its log with it.
	// Nothing has been written yet, so a pass that defers to retry the
	// archive leaves the run exactly as it found it.
	rec, retryAfter := r.collector().Collect(ctx, r.archiveRun(ctx, inv, st), out, runarchive.Target{
		Labels: transcriptLabels(inv), GVK: invGVK,
	})
	if retryAfter > 0 {
		return ctrl.Result{RequeueAfter: retryAfter}, nil
	}
	return ctrl.Result{}, r.settle(ctx, inv, heldresult.Result{Events: out.Events, Record: rec})
}

// settle applies a collected run's result, or, while the pipeline is
// suspended, keeps it for the resume: the run's work is collected and
// archived, but the finding does not move. A result too large to keep is
// applied at once rather than lost.
func (r *InvestigationReconciler) settle(
	ctx context.Context, inv *v1alpha1.Investigation, res heldresult.Result,
) error {
	suspended, err := pause.Suspended(ctx, r.Client, inv.Namespace)
	if err != nil {
		return err
	}
	if suspended {
		kept, err := heldresult.Put(ctx, r.Client, inv, invGVK, transcriptLabels(inv), res)
		if err != nil {
			return err
		}
		if kept {
			r.held.Hold(client.ObjectKeyFromObject(inv))
			return r.markHeld(ctx, inv)
		}
		r.log().LogAttrs(ctx, slog.LevelWarn, "investigation result too large to hold; applying it while suspended",
			slog.String("investigation", inv.Name))
	}
	return r.applyResult(ctx, inv, res)
}

// release applies a result held while the pipeline was suspended, once it
// has resumed.
func (r *InvestigationReconciler) release(ctx context.Context, inv *v1alpha1.Investigation) (ctrl.Result, error) {
	if suspended, err := pause.Suspended(ctx, r.Client, inv.Namespace); err != nil {
		return ctrl.Result{}, err
	} else if suspended {
		r.held.Hold(client.ObjectKeyFromObject(inv))
		return ctrl.Result{}, nil
	}
	res, err := heldresult.Get(ctx, r.reader(), inv.Namespace, inv.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if res == nil {
		res = &heldresult.Result{Failure: &heldresult.Failure{
			Outcome: "aborted", Detail: "the result held while patchy was suspended is gone",
		}}
	}
	r.log().LogAttrs(ctx, slog.LevelInfo, "applying an investigation result held while suspended",
		slog.String("investigation", inv.Name))
	return ctrl.Result{}, r.applyResult(ctx, inv, *res)
}

// applyResult routes a collected result: a run that never reported fails,
// anything else goes through apply.
func (r *InvestigationReconciler) applyResult(
	ctx context.Context, inv *v1alpha1.Investigation, res heldresult.Result,
) error {
	if f := res.Failure; f != nil {
		var fnd v1alpha1.Finding
		key := types.NamespacedName{Namespace: inv.Namespace, Name: inv.Spec.FindingRef.Name}
		if err := r.Get(ctx, key, &fnd); err != nil {
			return client.IgnoreNotFound(err)
		}
		return r.fail(ctx, inv, &fnd, f.Outcome, f.Detail, nil, res.Record)
	}
	return r.apply(ctx, inv, res.Events, res.Record)
}

// markHeld sets the ResultHeld condition on a run whose result waits for
// the resume.
func (r *InvestigationReconciler) markHeld(ctx context.Context, inv *v1alpha1.Investigation) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Investigation
		if err := r.Get(ctx, client.ObjectKeyFromObject(inv), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !meta.SetStatusCondition(&cur.Status.Conditions, heldCondition(cur.Generation)) {
			return nil
		}
		return r.Status().Update(ctx, &cur)
	})
}

// heldCondition is the ResultHeld condition of a run waiting for the resume.
func heldCondition(generation int64) metav1.Condition {
	return metav1.Condition{
		Type: v1alpha1.ConditionResultHeld, Status: metav1.ConditionTrue,
		Reason:             v1alpha1.ReasonPipelineSuspended,
		Message:            "the run finished while patchy was suspended; its result is applied on resume",
		ObservedGeneration: generation,
	}
}

// reader is where held results are read from.
func (r *InvestigationReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// collector is the transcript and archive policy for collected runs.
func (r *InvestigationReconciler) collector() *runarchive.Collector {
	return &runarchive.Collector{Client: r.Client, Archiver: r.Archive, Events: r.Events, Log: r.Log}
}

// archiveRun describes the run for its archive manifest. The lookups are
// best-effort: a manifest without its finding or base SHA is still worth
// writing.
func (r *InvestigationReconciler) archiveRun(
	ctx context.Context, inv *v1alpha1.Investigation, st jobs.Status,
) runarchive.Run {
	run := runarchive.Run{
		Kind: v1alpha1.RunKindInvestigation, Object: inv, Attempt: inv.Spec.Attempt, FinishedAt: st.FinishedAt,
	}
	if r.Archive == nil {
		return run
	}
	var fnd v1alpha1.Finding
	if r.Get(ctx, types.NamespacedName{Namespace: inv.Namespace, Name: inv.Spec.FindingRef.Name}, &fnd) == nil {
		run.Finding = &fnd
	}
	if ref := inv.Spec.RepositoryRef; ref != nil {
		var repo v1alpha1.Repository
		if r.Get(ctx, types.NamespacedName{Namespace: inv.Namespace, Name: ref.Name}, &repo) == nil {
			run.BaseSHA = repo.Status.ResolvedSHA
		}
	}
	return run
}

// invGVK identifies the owner reference a transcript carries.
var invGVK = metav1.TypeMeta{
	APIVersion: v1alpha1.GroupVersion.String(),
	Kind:       "Investigation",
}

// transcriptLabels key a transcript to its run, so an operator can find one
// from the finding without walking owner references.
func transcriptLabels(inv *v1alpha1.Investigation) map[string]string {
	return map[string]string{
		v1alpha1.LabelFinding: inv.Spec.FindingRef.Name,
		v1alpha1.LabelOwner:   inv.Name,
		v1alpha1.LabelRunKind: string(v1alpha1.RunKindInvestigation),
		v1alpha1.LabelAttempt: strconv.Itoa(int(inv.Spec.Attempt)),
	}
}

// apply routes the Job's investigation event onto the child and the Finding.
func (r *InvestigationReconciler) apply(
	ctx context.Context, inv *v1alpha1.Investigation, events []envelope.Event,
	transcript *runarchive.Record,
) error {
	var fnd v1alpha1.Finding
	key := types.NamespacedName{Namespace: inv.Namespace, Name: inv.Spec.FindingRef.Name}
	if err := r.Get(ctx, key, &fnd); err != nil {
		return client.IgnoreNotFound(err)
	}

	var result *envelope.Investigation
	if transcript != nil && transcript.FailDetail != "" {
		// A required archive failed: no verdict is routed from a run whose
		// record cannot be kept. The agent's accounting still lands.
		for _, e := range events {
			if e.Type == envelope.TypeInvestigation {
				result = e.Investigation
			}
		}
		return r.fail(ctx, inv, &fnd, runarchive.OutcomeArchiveFailed, transcript.FailDetail,
			stageOf(result), transcript)
	}
	for _, e := range events {
		switch e.Type {
		case envelope.TypeInvestigation:
			result = e.Investigation
		case envelope.TypeFatal:
			return r.fail(ctx, inv, &fnd, "aborted", e.Error, stageOf(result), transcript)
		}
	}
	if result == nil {
		return r.fail(ctx, inv, &fnd, "aborted", "agent job produced no investigation event", nil, transcript)
	}
	if result.Outcome != envelope.OutcomeOK {
		return r.fail(ctx, inv, &fnd, string(result.Outcome), result.Detail, &result.Stage, transcript)
	}

	// Stamp the child (single writer: this controller).
	if err := r.stampChild(ctx, inv, result, v1alpha1.RunComplete, transcript); err != nil {
		return err
	}

	// Route the finding.
	to, priorityLevel, holds := r.route(&fnd, result)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.Get(ctx, key, &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		summary := &v1alpha1.InvestigationSummary{
			Name:           inv.Name,
			Attempt:        inv.Spec.Attempt,
			Outcome:        string(result.Outcome),
			Recommendation: v1alpha1.Recommendation(result.Recommendation),
			DismissReason:  dismissReasonOf(result),
			Confidence:     agentresult.FormatConfidence(result.Confidence),
			Exploitability: v1alpha1.Rating(result.Exploitability.Rating),
			Likelihood:     v1alpha1.Rating(result.Likelihood.Rating),
			Impact:         v1alpha1.Rating(result.Impact.Rating),
			AwaitApproval:  len(holds) > 0,
			HoldReasons:    holds,
			Estimate:       estimateOf(result),
			CompletedAt:    timePtr(r.now()),
		}
		cur.Status.Investigation = summary
		cur.Status.Priority = priorityLevel
		cur.Status.ActiveRun = nil
		meta.SetStatusCondition(&cur.Status.Conditions, metav1.Condition{
			Type:               v1alpha1.ConditionInvestigated,
			Status:             metav1.ConditionTrue,
			Reason:             nonEmpty(result.Recommendation, "Unknown"),
			ObservedGeneration: cur.Generation,
		})
		if cur.Status.Phase == v1alpha1.PhaseInvestigating {
			if err := v1alpha1.SetPhase(&cur, to, r.now()); err != nil {
				return err
			}
		}
		return r.Status().Update(ctx, &cur)
	})
}

// route maps a completed analysis onto the finding's next phase
// (Investigating→Queued/AwaitingApproval/Dismissed/HandedOff), the display
// priority level, and every reason the remediation must wait for a human. A
// non-empty reason set is exactly what sends the finding to
// AwaitingApproval.
func (r *InvestigationReconciler) route(
	fnd *v1alpha1.Finding, result *envelope.Investigation,
) (v1alpha1.Phase, v1alpha1.Level, []v1alpha1.HoldReason) {
	level := v1alpha1.Level(result.Priority)
	secret := fnd.IsSecret()
	switch v1alpha1.Recommendation(result.Recommendation) {
	case v1alpha1.RecommendationIgnore:
		// Dismissing a leaked secret resolves its alert on GitHub, and a
		// wrong call there leaves a live credential unwatched. Only a
		// confident ignore does that; anything less goes to a human.
		if secret && result.Confidence < r.ConfidenceThreshold {
			return v1alpha1.PhaseHandedOff, level, nil
		}
		return v1alpha1.PhaseDismissed, level, nil
	case v1alpha1.RecommendationManual:
		return v1alpha1.PhaseHandedOff, level, nil
	case v1alpha1.RecommendationRemediate:
		if fnd.Spec.Repository == nil {
			return v1alpha1.PhaseHandedOff, level, nil
		}
		holds := holdReasons(result)
		// Confidence is the controller's threshold, so it joins the set here
		// rather than in the pod.
		if result.Confidence < r.ConfidenceThreshold {
			holds = append(holds, v1alpha1.HoldLowConfidence)
		}
		// A secret's cleanup PR never runs unattended: the code change
		// cannot rotate the credential, so a human confirms that first.
		if secret {
			holds = append(holds, v1alpha1.HoldSecretRotation)
		}
		if len(holds) > 0 {
			return v1alpha1.PhaseAwaitingApproval, level, holds
		}
		return v1alpha1.PhaseQueued, level, nil
	default:
		return v1alpha1.PhaseHandedOff, level, nil
	}
}

// dismissReasonOf lifts the agent's dismiss reason, only for an ignore
// verdict and only in the API's vocabulary; anything else is dropped (the
// write-back then defaults to false positive) rather than failing the run.
func dismissReasonOf(result *envelope.Investigation) v1alpha1.DismissReason {
	if v1alpha1.Recommendation(result.Recommendation) != v1alpha1.RecommendationIgnore {
		return ""
	}
	switch r := v1alpha1.DismissReason(result.DismissReason); r {
	case v1alpha1.DismissFalsePositive, v1alpha1.DismissUsedInTests, v1alpha1.DismissWontFix:
		return r
	default:
		return ""
	}
}

// holdReasons maps the runner's hold vocabulary onto the API's. The runner
// raises the reasons only it can see (the breaking-change flag, the estimate
// against the automated budget it was configured with); AwaitApproval is a
// bare fallback so an older runner that reports no reasons still holds.
func holdReasons(result *envelope.Investigation) []v1alpha1.HoldReason {
	holds := make([]v1alpha1.HoldReason, 0, len(result.HoldReasons))
	for _, h := range result.HoldReasons {
		holds = append(holds, v1alpha1.HoldReason(h))
	}
	if len(holds) == 0 && result.AwaitApproval {
		holds = append(holds, v1alpha1.HoldBreakingChangeAvailable)
	}
	return holds
}

// calibration renders how earlier estimates in this repository compared to
// reality, as JSON for the investigation prompt. It prefers the repository's
// own history and falls back to the estate-wide one when that is too thin;
// with neither it returns empty, and the prompt omits the section rather than
// anchoring the agent on an average of nothing.
//
// The section is advisory: every failure path here returns empty rather than
// failing the run, because a missing rollup must never cost an investigation.
// That includes the read never returning. The Get goes through the cached
// client, so a rollup informer that cannot sync (RBAC denied, CRD absent)
// blocks on cache sync until its context is done, and with
// MaxConcurrentReconciles=1 a reconciler parked there deadlocks the whole
// controller. The deadline below prevents that.
func (r *InvestigationReconciler) calibration(ctx context.Context, repo string) string {
	timeout := r.calibrationTimeout
	if timeout <= 0 {
		timeout = defaultCalibrationTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	scopes := []struct {
		scope v1alpha1.RollupScope
		label string
	}{
		{v1alpha1.RollupScope{Type: v1alpha1.ScopeRepository, Key: repo}, repo},
		{v1alpha1.RollupScope{Type: v1alpha1.ScopeTotal}, "all repositories"},
	}
	for _, s := range scopes {
		if s.scope.Type == v1alpha1.ScopeRepository && repo == "" {
			continue
		}
		var ru v1alpha1.FindingRollup
		key := types.NamespacedName{Namespace: r.Namespace, Name: stats.ScopeObjectName(s.scope)}
		if err := r.Get(ctx, key, &ru); err != nil {
			// A deadline here means the rollup cache never synced, which is
			// an operator-visible misconfiguration rather than a thin
			// history. Say so once instead of silently omitting the section.
			if ctx.Err() != nil {
				if r.Log != nil {
					r.Log.Warn("estimate calibration unavailable", "error", err)
				}
				return ""
			}
			continue
		}
		c := stats.CalibrationFrom(&ru.Status, s.label)
		if c == nil {
			continue
		}
		blob, err := json.Marshal(c)
		if err != nil {
			if r.Log != nil {
				r.Log.Warn("encode estimate calibration", "error", err)
			}
			return ""
		}
		return string(blob)
	}
	return ""
}

// stageOf is the stage of an investigation event that may not have arrived.
func stageOf(result *envelope.Investigation) *envelope.Stage {
	if result == nil {
		return nil
	}
	return &result.Stage
}

// estimateOf lifts the analysis's cost prediction, or nil when it made none.
func estimateOf(result *envelope.Investigation) *v1alpha1.AgentEstimate {
	if result.EstimatedMaxTurns <= 0 && result.EstimatedTokenBudget <= 0 {
		return nil
	}
	return &v1alpha1.AgentEstimate{
		MaxTurns:    int32(result.EstimatedMaxTurns),
		TokenBudget: int64(result.EstimatedTokenBudget),
	}
}

// fail stamps a failed run and either reverts the finding for a retry
// (Investigating→Enhanced) or exhausts it (Investigating→Failed). reported
// is the agent's own stage when it got far enough to emit one. Its
// accounting is kept, so a failed run still lands its harness, model, turns,
// tokens and cost on the child and in the rollups. reported is nil for a run
// that produced no event at all.
func (r *InvestigationReconciler) fail(
	ctx context.Context, inv *v1alpha1.Investigation, fnd *v1alpha1.Finding,
	outcome, detail string, reported *envelope.Stage, transcript *runarchive.Record,
) error {
	result := &envelope.Investigation{Stage: agentresult.FailedStage(reported, outcome, detail)}
	if err := r.stampChild(ctx, inv, result, v1alpha1.RunFailed, transcript); err != nil {
		return err
	}
	maxAttempts := r.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 2
	}
	to := v1alpha1.PhaseEnhanced
	// An archive outage is not something another attempt fixes, so a
	// required-archive failure stops at Failed for a human retry rather
	// than spending the remaining attempts on it.
	if inv.Spec.Attempt >= maxAttempts || outcome == runarchive.OutcomeArchiveFailed {
		to = v1alpha1.PhaseFailed
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Phase != v1alpha1.PhaseInvestigating {
			return nil
		}
		if err := v1alpha1.SetPhase(&cur, to, r.now()); err != nil {
			return err
		}
		cur.Status.ActiveRun = nil
		cur.Status.LastFailureReason = agentresult.TruncateDetail(outcome + ": " + detail)
		return r.Status().Update(ctx, &cur)
	})
}

// stampChild writes the run result onto the Investigation.
func (r *InvestigationReconciler) stampChild(
	ctx context.Context, inv *v1alpha1.Investigation, result *envelope.Investigation,
	phase v1alpha1.RunPhase, transcript *runarchive.Record,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Investigation
		if err := r.Get(ctx, client.ObjectKeyFromObject(inv), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		cur.Status.Phase = phase
		cur.Status.Stage = agentresult.FromStage(&result.Stage)
		transcript.Apply(cur.Status.Stage, &cur.Status.Conditions, cur.Generation)
		cur.Status.Report = agentresult.TruncateReport(result.ReportMarkdown)
		if phase == v1alpha1.RunComplete {
			cur.Status.Exploitability = agentresult.Analysis(result.Exploitability)
			cur.Status.Likelihood = agentresult.Analysis(result.Likelihood)
			cur.Status.Impact = agentresult.Analysis(result.Impact)
			cur.Status.Recommendation = v1alpha1.Recommendation(result.Recommendation)
			cur.Status.Confidence = agentresult.FormatConfidence(result.Confidence)
			cur.Status.Severity = v1alpha1.Level(result.Severity)
			cur.Status.Priority = v1alpha1.Level(result.Priority)
			holds := holdReasons(result)
			cur.Status.AwaitApproval = len(holds) > 0
			cur.Status.HoldReasons = holds
			// Model plus the prediction. The turn/token grant is not set
			// here: the spawner resolves it against the automated budget,
			// the manual budget, and whether a human approved the estimate.
			if est := estimateOf(result); result.RemediationModel != "" || est != nil {
				cur.Status.RemediationParameters = &v1alpha1.AgentParameters{
					Model:    result.RemediationModel,
					Estimate: est,
				}
			}
		}
		meta.SetStatusCondition(&cur.Status.Conditions, metav1.Condition{
			Type:               v1alpha1.ConditionComplete,
			Status:             metav1.ConditionTrue,
			Reason:             nonEmpty(string(result.Outcome), "Unknown"),
			Message:            result.Detail,
			ObservedGeneration: cur.Generation,
		})
		releaseHeld(&cur.Status.Conditions, cur.Generation)
		return r.Status().Update(ctx, &cur)
	})
}

// releaseHeld marks a held result as applied, in the same write that
// settles the run, so a run is never left both settled and held.
func releaseHeld(conds *[]metav1.Condition, generation int64) {
	if meta.FindStatusCondition(*conds, v1alpha1.ConditionResultHeld) == nil {
		return
	}
	meta.SetStatusCondition(conds, metav1.Condition{
		Type: v1alpha1.ConditionResultHeld, Status: metav1.ConditionFalse,
		Reason: v1alpha1.ReasonPipelineResumed, Message: "applied after patchy resumed",
		ObservedGeneration: generation,
	})
}

// finalize cleans the child's Job/Secret before letting deletion proceed
// (the FinalizerJobs contract).
func (r *InvestigationReconciler) finalize(ctx context.Context, inv *v1alpha1.Investigation) error {
	if inv.Status.JobRef != nil {
		if err := r.Runner.Delete(ctx, inv.Status.JobRef.Name); err != nil && !kerrors.IsNotFound(err) {
			return err
		}
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Investigation
		if err := r.Get(ctx, client.ObjectKeyFromObject(inv), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		fins := cur.GetFinalizers()
		out := fins[:0]
		for _, f := range fins {
			if f != v1alpha1.FinalizerJobs {
				out = append(out, f)
			}
		}
		if len(out) == len(fins) {
			return nil
		}
		cur.SetFinalizers(out)
		return r.Update(ctx, &cur)
	})
}

// SetupWithManager wires the reconciler: Investigations, plus agent-Job
// completions mapped back (by owner label, filtered to this kind), all also
// fanned into the singleton scheduling request.
func (r *InvestigationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	mapJob := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		if obj.GetLabels()[v1alpha1.LabelRunKind] != string(v1alpha1.RunKindInvestigation) {
			return nil
		}
		owner := obj.GetLabels()[v1alpha1.LabelOwner]
		if owner == "" {
			return nil
		}
		return []ctrl.Request{
			{Namespace: r.Namespace, Name: owner},
			{Namespace: r.Namespace, Name: schedulerRequest},
		}
	})
	mapSelf := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		return []ctrl.Request{
			{Namespace: obj.GetNamespace(), Name: obj.GetName()},
			{Namespace: obj.GetNamespace(), Name: schedulerRequest},
		}
	})
	return ctrl.NewControllerManagedBy(mgr).
		Watches(&v1alpha1.Investigation{}, mapSelf).
		Watches(&batchv1.Job{}, mapJob).
		Watches(&v1alpha1.Pipeline{}, r.held.Resumed(), builder.WithPredicates(pause.Toggled)).
		Watches(&v1alpha1.Pipeline{}, pause.EnqueueOne(schedulerRequest), builder.WithPredicates(pause.Toggled)).
		Named("investigation").
		Complete(r)
}

func timePtr(t time.Time) *metav1.Time {
	mt := metav1.NewTime(t)
	return &mt
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (r *InvestigationReconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *InvestigationReconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}
