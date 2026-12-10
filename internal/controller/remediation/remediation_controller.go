// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package remediation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/agentresult"
	"github.com/bitwise-media-group/patchy/internal/envelope"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/heldresult"
	"github.com/bitwise-media-group/patchy/internal/jobs"
	"github.com/bitwise-media-group/patchy/internal/pause"
	"github.com/bitwise-media-group/patchy/internal/report"
	"github.com/bitwise-media-group/patchy/internal/runarchive"
	"github.com/bitwise-media-group/patchy/internal/schedule"
	"github.com/bitwise-media-group/patchy/internal/templates"
)

// remSchedulerRequest is the singleton request every watch event maps to.
const remSchedulerRequest = "\x00scheduler"

// CRRunner is the subset of the jobs client the remediation engine needs.
type CRRunner interface {
	Create(ctx context.Context, spec jobs.Spec) (string, error)
	Result(ctx context.Context, jobName string) (jobs.RunOutput, error)
	Status(ctx context.Context, jobName string) (jobs.Status, error)
	Delete(ctx context.Context, jobName string) error
}

// ForgeWriter performs the two forge writes remediation owns: the branch
// push (Git Data API, scoped write token) and the pull request. It wraps
// internal/forge + internal/ghpush; tests substitute a fake.
type ForgeWriter interface {
	// Push replays the changeset as branch on the repository, returning the
	// pushed commit's SHA. commit, when set, is the commit an earlier
	// attempt created, reused if the forge still has it. A failure after
	// the commit exists is a *ghclient.PushError carrying it.
	Push(ctx context.Context, namespace, repoURL, branch string, cs *envelope.Changeset, commit string) (string, error)
	// EnsurePR opens (or finds, idempotently by head branch) the pull
	// request for branch.
	EnsurePR(ctx context.Context, namespace, repoURL, branch, title, body string) (number int64, url string, err error)
}

// RemediationReconciler grants bounded slots to pending remediations in
// priority order, launches the agent Job, and applies results: push + PR on
// success, retry or exhaustion on failure.
type RemediationReconciler struct {
	client.Client
	// APIReader reads past the informer cache (the manager's
	// GetAPIReader), for the stash ConfigMap the controller has no
	// list/watch on; nil falls back to the Client (tests).
	APIReader client.Reader
	// ForgeRetry decides how long a failing push or pull request is
	// retried before it waits for a human retry.
	ForgeRetry forgeerr.Policy
	// Runner creates and observes agent Jobs.
	Runner CRRunner
	// Forge performs the branch push and PR creation.
	Forge ForgeWriter
	// Namespace the CRs live in.
	Namespace string
	// MaxConcurrent bounds simultaneously running remediations (default 1).
	MaxConcurrent int
	// MaxAttempts bounds remediation attempts per finding.
	MaxAttempts int32
	// Aging lifts long-waiting remediations.
	Aging schedule.AgingPolicy
	// Enabled is the set of harness ids this deployment can run. launch
	// re-checks the spawner-resolved harness against it, so an enabled-set
	// change between spawn and launch fails the run cleanly instead of
	// creating an unrunnable Job.
	Enabled []string
	// Archive writes each finished run to the long-term archive; nil keeps
	// transcripts in ConfigMaps only.
	Archive *runarchive.Archiver
	// Events receives the Warning an abandoned archive raises; nil discards.
	Events events.EventRecorder
	// Now tells time; nil means time.Now.
	Now func() time.Time
	// Log receives diagnostics; nil discards.
	Log *slog.Logger

	// held are the runs waiting for the pipeline to resume.
	held pause.Held
}

// Reconcile handles the singleton scheduler request and per-object runs.
func (r *RemediationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Name == remSchedulerRequest {
		return r.schedule(ctx)
	}
	return r.run(ctx, req)
}

// schedule grants free slots to the highest-priority pending remediations.
func (r *RemediationReconciler) schedule(ctx context.Context) (ctrl.Result, error) {
	pl, err := pause.Get(ctx, r.Client, r.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pl.Suspended() {
		// No grants while the pipeline is suspended: the queue keeps its
		// order and priorities, and the resume wakes the scheduler.
		return ctrl.Result{}, nil
	}
	now := r.now()
	var list v1alpha1.RemediationList
	if err := r.List(ctx, &list, client.InNamespace(r.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	running := 0
	var pending []schedule.Candidate
	for i := range list.Items {
		rem := &list.Items[i]
		switch rem.Status.Phase {
		case v1alpha1.RunRunning:
			// A collected run (its stage recorded) has finished its agent;
			// only the push and the pull request remain, which may wait an
			// hour on a rate limit or indefinitely on a human retry. The
			// slots bound agent runs, so it no longer holds one.
			if rem.Status.Stage == nil {
				running++
			}
		case v1alpha1.RunPending, "":
			if !rem.DeletionTimestamp.IsZero() {
				continue
			}
			pending = append(pending, schedule.Candidate{
				Name:      rem.Name,
				Priority:  rem.Spec.Priority,
				QueuedAt:  rem.CreationTimestamp.Time,
				Paused:    pl.PausedBetween(rem.CreationTimestamp.Time, now),
				Expedited: r.expedited(ctx, rem.Namespace, rem.Spec.FindingRef.Name),
			})
		}
	}
	maxConcurrent := r.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = 1
	}
	for _, name := range schedule.Pick(pending, maxConcurrent-running, now, r.Aging) {
		if err := r.grant(ctx, name); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
}

// expedited reads the parent finding's expedite mark (cached client; a miss
// ranks the run normally).
func (r *RemediationReconciler) expedited(ctx context.Context, namespace, finding string) bool {
	if finding == "" {
		return false
	}
	var fnd v1alpha1.Finding
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: finding}, &fnd); err != nil {
		return false
	}
	return fnd.Spec.Expedite != nil
}

// grant moves one remediation to Running and its finding to Remediating
// (Queued→Remediating).
func (r *RemediationReconciler) grant(ctx context.Context, name string) error {
	var findingName string
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var rem v1alpha1.Remediation
		if err := r.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: name}, &rem); err != nil {
			return client.IgnoreNotFound(err)
		}
		if rem.Status.Phase != "" && rem.Status.Phase != v1alpha1.RunPending {
			return nil
		}
		now := metav1.NewTime(r.now())
		rem.Status.Phase = v1alpha1.RunRunning
		rem.Status.GrantedAt = &now
		findingName = rem.Spec.FindingRef.Name
		return r.Status().Update(ctx, &rem)
	})
	if err != nil || findingName == "" {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var fnd v1alpha1.Finding
		if err := r.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: findingName}, &fnd); err != nil {
			return client.IgnoreNotFound(err)
		}
		if fnd.Status.Phase != v1alpha1.PhaseQueued {
			return nil
		}
		if err := v1alpha1.SetPhase(&fnd, v1alpha1.PhaseRemediating, r.now()); err != nil {
			return err
		}
		fnd.Status.ActiveRun = &v1alpha1.ActiveRun{Kind: v1alpha1.RunKindRemediation, Name: name}
		return r.Status().Update(ctx, &fnd)
	})
}

// run drives one remediation object.
func (r *RemediationReconciler) run(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var rem v1alpha1.Remediation
	if err := r.Get(ctx, req.NamespacedName, &rem); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !rem.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, &rem)
	}
	switch rem.Status.Phase {
	case v1alpha1.RunRunning:
		if rem.Status.JobRef == nil {
			// A run granted just before the pipeline was suspended waits
			// for the resume to start its agent.
			if suspended, err := pause.Suspended(ctx, r.Client, rem.Namespace); err != nil {
				return ctrl.Result{}, err
			} else if suspended {
				r.held.Hold(req.NamespacedName)
				return ctrl.Result{}, nil
			}
			return r.launch(ctx, &rem)
		}
		return r.collect(ctx, &rem)
	default:
		return ctrl.Result{}, nil
	}
}

// artifactPollInterval paces a granted run waiting for its Repository's
// artifact to become Ready again (after a source-controller restart, it is
// re-fetched before any Job may use it).
const artifactPollInterval = 5 * time.Second

// launch creates the remediation agent Job (credential-less artifact flow;
// the investigation report rides along as the analysis input). It waits
// while the Repository's artifact is not Ready: a Job created from a stale
// status would fetch a URL the artifact server no longer serves.
func (r *RemediationReconciler) launch(ctx context.Context, rem *v1alpha1.Remediation) (ctrl.Result, error) {
	var fnd v1alpha1.Finding
	fndKey := types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.FindingRef.Name}
	if err := r.Get(ctx, fndKey, &fnd); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	var repo v1alpha1.Repository
	repoKey := types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.RepositoryRef.Name}
	if err := r.Get(ctx, repoKey, &repo); err != nil {
		return ctrl.Result{}, err
	}
	if !repo.ArtifactReady() {
		if c := repo.ArtifactStalled(); c != nil {
			return ctrl.Result{}, r.fail(ctx, rem, agentresult.OutcomePrepareFailed,
				fmt.Sprintf("repository %s artifact unavailable (%s): %s", repo.Name, c.Reason, c.Message), nil, nil)
		}
		return ctrl.Result{RequeueAfter: artifactPollInterval}, nil
	}
	var inv v1alpha1.Investigation
	invKey := types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.InvestigationRef.Name}
	if err := r.Get(ctx, invKey, &inv); err != nil {
		return ctrl.Result{}, err
	}
	handoff, err := templates.RenderFindingIssue(&fnd)
	if err != nil {
		return ctrl.Result{}, err
	}

	// The spawner resolved the model to a harness (and thus a runner image and
	// credential). Re-check it is still enabled; an enabled-set change between
	// spawn and launch fails the run cleanly rather than creating a Job for a
	// runner that no longer exists.
	harnessID := rem.Spec.Parameters.Harness
	if harnessID == "" || !slices.Contains(r.Enabled, harnessID) {
		return ctrl.Result{}, r.fail(ctx, rem, "aborted",
			fmt.Sprintf("harness %q for model %q is not enabled", harnessID, rem.Spec.Parameters.Model), nil, nil)
	}

	repoName := ""
	if fnd.Spec.Repository != nil {
		repoName = fnd.Spec.Repository.Name
	}
	jobName, err := r.Runner.Create(ctx, jobs.Spec{
		Repo:                  repoName,
		Attempt:               int(rem.Spec.Attempt),
		Phase:                 "remediate",
		Harness:               harnessID,
		Model:                 rem.Spec.Parameters.Model,
		BaseSHA:               repo.Status.ResolvedSHA,
		IssueMarkdown:         handoff,
		InvestigationMarkdown: inv.Status.Report,
		Kind:                  string(v1alpha1.RunKindRemediation),
		Owner:                 rem.Name,
		Finding:               fnd.Name,
		ArtifactURL:           repo.Status.Artifact.URL,
		ArtifactDigest:        repo.Status.Artifact.Digest,
		// The grant the spawner resolved. The pod treats its own automated
		// budget as a floor beneath this, so a run is never starved by what
		// the investigation predicted.
		MaxTurns:    rem.Spec.Parameters.MaxTurns,
		TokenBudget: rem.Spec.Parameters.TokenBudget,
		// A leaked secret's cleanup: the prompt's secret rules, and the
		// locations the runner scrubs the literal by.
		Secret:          fnd.IsSecret(),
		SecretLocations: jobs.SecretLocations(&fnd),
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("launch remediation job: %w", err)
	}
	return ctrl.Result{}, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Remediation
		if err := r.Get(ctx, client.ObjectKeyFromObject(rem), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		cur.Status.JobRef = &v1alpha1.JobReference{Name: jobName}
		return r.Status().Update(ctx, &cur)
	})
}

// collect applies the result once the Job finishes.
func (r *RemediationReconciler) collect(ctx context.Context, rem *v1alpha1.Remediation) (ctrl.Result, error) {
	if meta.IsStatusConditionTrue(rem.Status.Conditions, v1alpha1.ConditionResultHeld) {
		return r.release(ctx, rem)
	}
	if rem.Status.Stage != nil {
		// Collected on an earlier pass: the agent's work is recorded and
		// stashed, and only the forge writes remain. The Job is not
		// consulted again, so its TTL cannot turn a waiting push into
		// "agent job vanished".
		return r.publish(ctx, rem, nil)
	}
	st, err := r.Runner.Status(ctx, rem.Status.JobRef.Name)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return r.settle(ctx, rem, heldresult.Result{Failure: &heldresult.Failure{
				Outcome: "aborted", Detail: "agent job vanished before reporting",
			}})
		}
		return ctrl.Result{}, err
	}
	if !st.Done {
		return ctrl.Result{}, nil
	}
	out, err := r.Runner.Result(ctx, rem.Status.JobRef.Name)
	if ns, ok := errors.AsType[*jobs.NeverStartedError](err); ok {
		// The pod died before the agent ran (most often the prepare step
		// failing to fetch the artifact). That Job can never report, so the
		// run fails and the finding re-queues within its attempt budget
		// instead of backing off on a Job that cannot succeed.
		return r.settle(ctx, rem, heldresult.Result{Failure: &heldresult.Failure{
			Outcome: agentresult.OutcomePrepareFailed, Detail: ns.Detail(),
		}})
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	// Persist before applying: this is the only moment the conversation is
	// still readable, since the Job's TTL takes the pod and its log with it.
	// It also comes before the push, so a run whose required archive fails
	// never reaches the forge. Nothing has been written yet, so a pass that
	// defers to retry the archive leaves the run exactly as it found it.
	transcript, retryAfter := r.collector().Collect(ctx, r.archiveRun(ctx, rem, st), out, runarchive.Target{
		Labels: transcriptLabels(rem), GVK: remGVK,
	})
	if retryAfter > 0 {
		return ctrl.Result{RequeueAfter: retryAfter}, nil
	}
	return r.settle(ctx, rem, heldresult.Result{Events: out.Events, Record: transcript})
}

// settle applies a collected run's result, or, while the pipeline is
// suspended, keeps it for the resume: the run's work is collected and
// archived, but the finding does not move and nothing is pushed. A result
// too large to keep is applied at once rather than lost; its push still
// waits, because publish checks the switch too.
func (r *RemediationReconciler) settle(
	ctx context.Context, rem *v1alpha1.Remediation, res heldresult.Result,
) (ctrl.Result, error) {
	suspended, err := pause.Suspended(ctx, r.Client, rem.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if suspended {
		kept, err := heldresult.Put(ctx, r.Client, rem, remGVK, transcriptLabels(rem), res)
		if err != nil {
			return ctrl.Result{}, err
		}
		if kept {
			r.held.Hold(client.ObjectKeyFromObject(rem))
			return ctrl.Result{}, r.markHeld(ctx, rem)
		}
		r.log().LogAttrs(ctx, slog.LevelWarn, "remediation result too large to hold; recording it while suspended",
			slog.String("remediation", rem.Name))
	}
	return r.dispatch(ctx, rem, res)
}

// release applies a result held while the pipeline was suspended, once it
// has resumed.
func (r *RemediationReconciler) release(ctx context.Context, rem *v1alpha1.Remediation) (ctrl.Result, error) {
	if suspended, err := pause.Suspended(ctx, r.Client, rem.Namespace); err != nil {
		return ctrl.Result{}, err
	} else if suspended {
		r.held.Hold(client.ObjectKeyFromObject(rem))
		return ctrl.Result{}, nil
	}
	res, err := heldresult.Get(ctx, r.reader(), rem.Namespace, rem.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if res == nil {
		res = &heldresult.Result{Failure: &heldresult.Failure{
			Outcome: "aborted", Detail: "the result held while patchy was suspended is gone",
		}}
	}
	r.log().LogAttrs(ctx, slog.LevelInfo, "applying a remediation result held while suspended",
		slog.String("remediation", rem.Name))
	return r.dispatch(ctx, rem, *res)
}

// markHeld sets the ResultHeld condition on a run whose result waits for
// the resume.
func (r *RemediationReconciler) markHeld(ctx context.Context, rem *v1alpha1.Remediation) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Remediation
		if err := r.Get(ctx, client.ObjectKeyFromObject(rem), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !meta.SetStatusCondition(&cur.Status.Conditions, metav1.Condition{
			Type: v1alpha1.ConditionResultHeld, Status: metav1.ConditionTrue,
			Reason:             v1alpha1.ReasonPipelineSuspended,
			Message:            "the run finished while patchy was suspended; its result is applied on resume",
			ObservedGeneration: cur.Generation,
		}) {
			return nil
		}
		return r.Status().Update(ctx, &cur)
	})
}

// releaseHeld marks a held result as applied, in the same write that
// records the run, so a run is never left both recorded and held.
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

// dispatch routes a collected result: a run that never reported fails; a
// failed, fatal or unsuccessful run fails or hands off; a successful one
// is stashed, recorded and published.
func (r *RemediationReconciler) dispatch(
	ctx context.Context, rem *v1alpha1.Remediation, res heldresult.Result,
) (ctrl.Result, error) {
	if f := res.Failure; f != nil {
		return ctrl.Result{}, r.fail(ctx, rem, f.Outcome, f.Detail, nil, res.Record)
	}
	transcript, evs := res.Record, res.Events
	var result *envelope.Remediation
	if transcript != nil && transcript.FailDetail != "" {
		for _, e := range evs {
			if e.Type == envelope.TypeRemediation {
				result = e.Remediation
			}
		}
		return ctrl.Result{}, r.fail(ctx, rem, runarchive.OutcomeArchiveFailed, transcript.FailDetail,
			stageOf(result), transcript)
	}
	for _, e := range evs {
		switch e.Type {
		case envelope.TypeRemediation:
			result = e.Remediation
		case envelope.TypeFatal:
			return ctrl.Result{}, r.fail(ctx, rem, "aborted", e.Error, stageOf(result), transcript)
		}
	}
	switch {
	case result == nil:
		return ctrl.Result{}, r.fail(ctx, rem, "aborted", "agent job produced no remediation event", nil, transcript)
	case result.Outcome != envelope.OutcomeOK:
		return ctrl.Result{}, r.fail(ctx, rem, string(result.Outcome), result.Detail, &result.Stage, transcript)
	case !result.Success:
		return ctrl.Result{}, r.handOff(ctx, rem, result, transcript)
	default:
		in := &publishInput{ReportMarkdown: result.ReportMarkdown, Changeset: result.Changeset}
		// Keep the change before recording the run as collected: from then
		// on the Job is never read again, and a push that waits for a human
		// retry must not need the agent to run again.
		if err := r.stash(ctx, rem, in); err != nil {
			return ctrl.Result{}, err
		}
		// The run's cost, report and transcript are known now. Recording
		// them before the forge writes lets the status page show them while
		// the push or the pull request is still to happen, which can take an
		// hour when GitHub rate limits the installation. It also frees the
		// run's scheduler slot.
		if err := r.recordResult(ctx, rem, result, transcript); err != nil {
			return ctrl.Result{}, err
		}
		return r.publish(ctx, rem, in)
	}
}

// publish performs a collected run's forge writes (push, then pull
// request) and settles the run. in is the publish input when the caller
// holds it; nil loads it (stash, archive, Job).
//
// A failure is classified. A rate limit requeues at its deadline. Any other
// forge error is recorded on the Remediation and its Finding and retried
// with backoff; a permanent one, or a temporary one past the retry window,
// stalls the run until a human retries the Finding. Then only the forge
// writes run again, reusing the commit when the forge still has it.
func (r *RemediationReconciler) publish(
	ctx context.Context, rem *v1alpha1.Remediation, in *publishInput,
) (ctrl.Result, error) {
	var fnd v1alpha1.Finding
	fndKey := types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.FindingRef.Name}
	if err := r.Get(ctx, fndKey, &fnd); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if fnd.Status.Phase != v1alpha1.PhaseRemediating {
		// A human handed the finding off (closed its tracking issue) while
		// the fix waited to be pushed. Nothing will push it now.
		return ctrl.Result{}, r.abandon(ctx, rem, fmt.Sprintf(
			"the finding moved to %s before the fix was pushed", fnd.Status.Phase))
	}
	pl, err := pause.Get(ctx, r.Client, rem.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pl.Suspended() {
		// The fix is collected and kept; the push and the pull request wait
		// for the resume.
		r.held.Hold(client.ObjectKeyFromObject(rem))
		return ctrl.Result{}, nil
	}
	now := r.now()
	if fe := rem.Status.ForgeError; fe != nil {
		switch {
		case fe.Stalled() && !v1alpha1.ForgeRetryRequested(&fnd, fe):
			// Waiting for a human. Keep the Finding's mirror in step (an
			// earlier pass may have failed to write it).
			return ctrl.Result{}, r.mirrorForgeError(ctx, rem, fe)
		case fe.Stalled():
			r.log().LogAttrs(ctx, slog.LevelInfo, "retrying stalled remediation forge write",
				slog.String("remediation", rem.Name), slog.String("operation", fe.Operation),
				slog.String("by", fnd.Spec.Retry.By))
		default:
			if wait, ok := forgeerr.WaitPaused(fe, now, pl); ok {
				return ctrl.Result{RequeueAfter: wait}, nil
			}
		}
	}
	if in == nil {
		var err error
		if in, err = r.loadPublishInput(ctx, rem); err != nil {
			return ctrl.Result{}, err
		}
	}
	if in == nil || in.Changeset == nil || fnd.Spec.Repository == nil {
		detail := "success without changeset or repository"
		if in == nil {
			detail = "the fix's change is no longer available to push; another attempt will run the agent again"
		}
		return ctrl.Result{}, r.failCollected(ctx, rem, "aborted", detail)
	}

	err = r.succeed(ctx, rem, &fnd, in)
	if err == nil {
		return ctrl.Result{}, nil
	}
	if limit, limited := ghclient.LimitOf(err, time.Now()); limited {
		// The push or the PR waits for the limit to lift, then retries,
		// which is safe to repeat. Requeuing at the deadline, not on the
		// work queue's backoff, means it neither spins while the limit
		// holds nor idles long after it lifts. A rate limit is a known
		// wait, so it spends none of the forge retry window.
		after, _ := ghclient.RequeueAfter(err, time.Now())
		r.rateLimited(ctx, rem, err, limit, after)
		return ctrl.Result{RequeueAfter: after}, nil
	}
	if step, ok := errors.AsType[*forgeStepError](err); ok {
		return r.forgeFailed(ctx, rem, step, now)
	}
	return ctrl.Result{}, err
}

// forgeFailed records a failed push or pull request on the Remediation and
// its Finding, and decides what happens next: a retry after backoff, or a
// stall that waits for a human retry.
func (r *RemediationReconciler) forgeFailed(
	ctx context.Context, rem *v1alpha1.Remediation, step *forgeStepError, now time.Time,
) (ctrl.Result, error) {
	failure := forge.Classify(step.err)
	pl, _ := pause.Get(ctx, r.Client, rem.Namespace) // a failed read counts the window unshifted
	next := r.ForgeRetry.RecordPaused(rem.Status.ForgeError, step.op, failure, now, pl)
	commit := step.commit
	if pe, ok := errors.AsType[*ghclient.PushError](step.err); ok {
		commit = pe.Commit
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Remediation
		if err := r.Get(ctx, client.ObjectKeyFromObject(rem), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Phase != v1alpha1.RunRunning {
			return nil
		}
		cur.Status.ForgeError = &next
		cur.Status.RateLimit = nil
		if commit != "" {
			cur.Status.Commit = commit
		}
		if err := r.Status().Update(ctx, &cur); err != nil {
			return err
		}
		rem.Status = cur.Status
		return nil
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.mirrorForgeError(ctx, rem, &next); err != nil {
		return ctrl.Result{}, err
	}

	attrs := make([]slog.Attr, 0, 6)
	attrs = append(attrs,
		slog.String("remediation", rem.Name), slog.String("operation", step.op),
		slog.String("reason", next.Reason), slog.Int("attempts", int(next.Attempts)),
		slog.String("error", step.Error()))
	if next.Stalled() {
		r.log().LogAttrs(ctx, slog.LevelWarn, "remediation forge write stalled; waiting for a retry", attrs...)
		if r.Events != nil {
			r.Events.Eventf(rem, nil, corev1.EventTypeWarning, v1alpha1.ReasonForgeError, "ForgeWrite",
				"could not %s (%s), waiting for a retry: %s %s", step.op, next.Reason, next.Message, next.Hint)
		}
		return ctrl.Result{}, nil
	}
	after := next.RetryAt.Sub(now)
	r.log().LogAttrs(ctx, slog.LevelInfo, "remediation forge write failed; will retry",
		append(attrs, slog.Duration("retry_after", after))...)
	if r.Events != nil {
		r.Events.Eventf(rem, nil, corev1.EventTypeWarning, v1alpha1.ReasonForgeError, "ForgeWrite",
			"could not %s (%s), retrying at %s: %s", step.op, next.Reason,
			next.RetryAt.UTC().Format(time.RFC3339), next.Message)
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// remediationOps are the Finding forgeErrors entries this controller owns.
var remediationOps = []string{opPush, opPullRequest}

// mirrorForgeError copies the run's forge error onto its Finding (the only
// place the status page, the CLI and the tracking issue read it from),
// replacing whichever remediation operation was recorded before.
func (r *RemediationReconciler) mirrorForgeError(
	ctx context.Context, rem *v1alpha1.Remediation, fe *v1alpha1.ForgeError,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		key := types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.FindingRef.Name}
		if err := r.Get(ctx, key, &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		have := v1alpha1.ForgeErrorFor(cur.Status.ForgeErrors, fe.Operation)
		if have != nil && have.Attempts == fe.Attempts && have.Stalled() == fe.Stalled() && have.Reason == fe.Reason {
			return nil // unchanged; a write would only requeue the finding
		}
		clearRemediationForgeErrors(&cur)
		v1alpha1.SetForgeError(&cur.Status.ForgeErrors, *fe)
		v1alpha1.SyncStalledCondition(&cur)
		return r.Status().Update(ctx, &cur)
	})
}

// clearRemediationForgeErrors drops the remediation's forge errors from a
// Finding, reporting whether there were any. The caller syncs Stalled.
func clearRemediationForgeErrors(f *v1alpha1.Finding) bool {
	removed := false
	for _, op := range remediationOps {
		if v1alpha1.RemoveForgeError(&f.Status.ForgeErrors, op) {
			removed = true
		}
	}
	return removed
}

// abandon settles a collected run whose finding has left Remediating: the
// run fails, and its forge errors leave the Finding. The finding's phase is
// someone else's now and is not touched.
func (r *RemediationReconciler) abandon(ctx context.Context, rem *v1alpha1.Remediation, detail string) error {
	if err := r.settleCollected(ctx, rem, v1alpha1.RunFailed, "aborted", detail, nil); err != nil {
		return err
	}
	r.dropStash(ctx, rem)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		key := types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.FindingRef.Name}
		if err := r.Get(ctx, key, &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !clearRemediationForgeErrors(&cur) {
			return nil
		}
		v1alpha1.SyncStalledCondition(&cur)
		return r.Status().Update(ctx, &cur)
	})
}

// failCollected fails a collected run (one whose stage is recorded) and
// retries or exhausts its finding, keeping the recorded accounting.
func (r *RemediationReconciler) failCollected(
	ctx context.Context, rem *v1alpha1.Remediation, outcome, detail string,
) error {
	if err := r.settleCollected(ctx, rem, v1alpha1.RunFailed, outcome, detail, nil); err != nil {
		return err
	}
	r.dropStash(ctx, rem)
	result := &envelope.Remediation{Outcome: envelope.Outcome(outcome), Detail: detail}
	return r.finishFinding(ctx, rem, result, r.failTarget(rem, outcome), outcome+": "+detail)
}

// settleCollected moves a collected run to its final phase. The stage
// recorded at collection stays, with the outcome and detail stamped on it,
// so the accounting the rollups count is the agent's own.
func (r *RemediationReconciler) settleCollected(
	ctx context.Context, rem *v1alpha1.Remediation, phase v1alpha1.RunPhase, outcome, detail string,
	extra func(*v1alpha1.Remediation),
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Remediation
		if err := r.Get(ctx, client.ObjectKeyFromObject(rem), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Phase != v1alpha1.RunRunning {
			return nil
		}
		cur.Status.Phase = phase
		cur.Status.RateLimit = nil
		cur.Status.ForgeError = nil
		if cur.Status.Stage == nil {
			cur.Status.Stage = &v1alpha1.StageResult{}
		}
		cur.Status.Stage.Outcome = outcome
		cur.Status.Stage.Detail = agentresult.TruncateDetail(detail)
		if extra != nil {
			extra(&cur)
		}
		meta.SetStatusCondition(&cur.Status.Conditions, metav1.Condition{
			Type:               v1alpha1.ConditionComplete,
			Status:             metav1.ConditionTrue,
			Reason:             nonEmptyReason(outcome),
			Message:            agentresult.TruncateDetail(detail),
			ObservedGeneration: cur.Generation,
		})
		return r.Status().Update(ctx, &cur)
	})
}

// recordResult writes the collected run's accounting, report and transcript
// onto the Remediation while it is still Running, ahead of the push and the
// pull request. It writes once: a later pass (after a rate limit or a failed
// push) finds the result recorded and leaves it, so the status write does
// not requeue the run in a loop. The run settles, and the rollups count it,
// only when stampChild records the outcome.
func (r *RemediationReconciler) recordResult(
	ctx context.Context, rem *v1alpha1.Remediation, result *envelope.Remediation,
	transcript *runarchive.Record,
) error {
	if rem.Status.Stage != nil {
		return nil
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Remediation
		if err := r.Get(ctx, client.ObjectKeyFromObject(rem), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Stage != nil || cur.Status.Phase != v1alpha1.RunRunning {
			return nil
		}
		cur.Status.Stage = agentresult.FromStage(&result.Stage)
		transcript.Apply(cur.Status.Stage, &cur.Status.Conditions, cur.Generation)
		cur.Status.Report = agentresult.TruncateReport(result.ReportMarkdown)
		cur.Status.Confidence = agentresult.FormatConfidence(result.Confidence)
		releaseHeld(&cur.Status.Conditions, cur.Generation)
		if err := r.Status().Update(ctx, &cur); err != nil {
			return err
		}
		rem.Status = cur.Status
		return nil
	})
}

// The forge writes a remediation can wait on, as RateLimitHold operations.
const (
	opPush        = v1alpha1.ForgeOpPush
	opPullRequest = v1alpha1.ForgeOpPullRequest
)

// forgeStepError tags a succeed error with the forge write it came from.
type forgeStepError struct {
	op string
	// commit is the pushed commit, when the push got through and the pull
	// request did not.
	commit string
	err    error
}

func (e *forgeStepError) Error() string { return e.err.Error() }
func (e *forgeStepError) Unwrap() error { return e.err }

// rateLimited records on the Remediation that its forge writes are waiting
// for a GitHub rate limit (status.rateLimit and an event), so a finished
// run whose pull request is held does not look like a hung Running one. It
// is best-effort: the requeue happens either way.
func (r *RemediationReconciler) rateLimited(
	ctx context.Context, rem *v1alpha1.Remediation, cause error, limit ghclient.RateLimitedError,
	after time.Duration,
) {
	op := opPullRequest
	if step, ok := errors.AsType[*forgeStepError](cause); ok {
		op = step.op
	}
	if r.Log != nil {
		r.Log.LogAttrs(ctx, slog.LevelInfo, "remediation forge writes rate limited",
			slog.String("remediation", rem.Name), slog.String("operation", op),
			slog.Duration("retry_after", after), slog.String("error", cause.Error()))
	}
	if r.Events != nil {
		r.Events.Eventf(rem, nil, corev1.EventTypeNormal, v1alpha1.ReasonRateLimited, "ForgeWrite",
			"GitHub %s rate limit; will %s at %s: %v", limit.Reason, op,
			time.Now().Add(after).UTC().Format(time.RFC3339), cause)
	}
	hold := v1alpha1.RateLimitHold{Until: metav1.NewTime(limit.Until), Reason: limit.Reason, Operation: op}
	// Every status write requeues the Remediation (its watch has no
	// predicate), so the hold is rewritten only when the wait changes.
	if v1alpha1.SameRateLimitHold(rem.Status.RateLimit, &hold) {
		return
	}
	_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Remediation
		if err := r.Get(ctx, client.ObjectKeyFromObject(rem), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if v1alpha1.SameRateLimitHold(cur.Status.RateLimit, &hold) {
			return nil
		}
		cur.Status.RateLimit = &hold
		return r.Status().Update(ctx, &cur)
	})
}

// collector is the transcript and archive policy for collected runs.
func (r *RemediationReconciler) collector() *runarchive.Collector {
	return &runarchive.Collector{Client: r.Client, Archiver: r.Archive, Events: r.Events, Log: r.Log}
}

// archiveRun describes the run for its archive manifest. The lookups are
// best-effort: a manifest without its finding or base SHA is still worth
// writing.
func (r *RemediationReconciler) archiveRun(
	ctx context.Context, rem *v1alpha1.Remediation, st jobs.Status,
) runarchive.Run {
	run := runarchive.Run{
		Kind: v1alpha1.RunKindRemediation, Object: rem, Attempt: rem.Spec.Attempt, FinishedAt: st.FinishedAt,
	}
	if r.Archive == nil {
		return run
	}
	var fnd v1alpha1.Finding
	if r.Get(ctx, types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.FindingRef.Name}, &fnd) == nil {
		run.Finding = &fnd
	}
	var repo v1alpha1.Repository
	if r.Get(ctx, types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.RepositoryRef.Name}, &repo) == nil {
		run.BaseSHA = repo.Status.ResolvedSHA
	}
	return run
}

// remGVK identifies the owner reference a transcript carries.
var remGVK = metav1.TypeMeta{
	APIVersion: v1alpha1.GroupVersion.String(),
	Kind:       "Remediation",
}

// transcriptLabels key a transcript to its run, so an operator can find one
// from the finding without walking owner references.
func transcriptLabels(rem *v1alpha1.Remediation) map[string]string {
	return map[string]string{
		v1alpha1.LabelFinding: rem.Spec.FindingRef.Name,
		v1alpha1.LabelOwner:   rem.Name,
		v1alpha1.LabelRunKind: string(v1alpha1.RunKindRemediation),
		v1alpha1.LabelAttempt: strconv.Itoa(int(rem.Spec.Attempt)),
	}
}

// succeed pushes the changeset, opens the PR, and moves the finding to
// InReview (Remediating→InReview). The changeset never touches any CR. A
// forge failure comes back as a *forgeStepError naming the write.
func (r *RemediationReconciler) succeed(
	ctx context.Context, rem *v1alpha1.Remediation, fnd *v1alpha1.Finding, in *publishInput,
) error {
	branch := "patchy/" + fnd.Name
	commit, err := r.Forge.Push(ctx, rem.Namespace, fnd.Spec.Repository.URL, branch, in.Changeset, rem.Status.Commit)
	if err != nil {
		return &forgeStepError{op: opPush, err: fmt.Errorf("push remediation branch: %w", err)}
	}

	issueNumber := 0
	if fnd.Status.Tracking != nil {
		issueNumber = int(fnd.Status.Tracking.IssueNumber)
	}
	// The stored report carries its machine frontmatter; the PR body is
	// presentation, so render the markdown body only.
	reportBody := report.StripFrontmatter(in.ReportMarkdown)
	body, err := templates.PRBody(issueNumber, reportBody, fnd.IsSecret())
	if err != nil {
		body = reportBody
	}
	number, url, err := r.Forge.EnsurePR(ctx, rem.Namespace, fnd.Spec.Repository.URL, branch,
		templates.FindingIssueTitle(fnd), body)
	if err != nil {
		return &forgeStepError{op: opPullRequest, commit: commit, err: fmt.Errorf("open remediation PR: %w", err)}
	}
	// Link the archive to what it became. Best-effort: the PR is open, and
	// the archive already holds the change itself.
	if rem.Status.Stage != nil {
		push := runarchive.Push{Branch: branch, Commit: commit}
		push.PullRequest.Number, push.PullRequest.URL = number, url
		r.collector().RecordPush(ctx, rem.Status.Stage.Archive, push)
	}

	if err := r.settleCollected(ctx, rem, v1alpha1.RunComplete, string(envelope.OutcomeOK), "",
		func(cur *v1alpha1.Remediation) {
			cur.Status.Success = true
			cur.Status.Branch = branch
			cur.Status.Commit = commit
			cur.Status.PushedCommit = commit
			cur.Status.PullRequest = &v1alpha1.PullRequestRef{Number: number, URL: url}
		}); err != nil {
		return err
	}
	r.dropStash(ctx, rem)

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		cur.Status.Remediation = &v1alpha1.RemediationSummary{
			Name: rem.Name, Attempt: rem.Spec.Attempt,
			Outcome: string(envelope.OutcomeOK), Success: true, Branch: branch,
			CompletedAt: timePtr(r.now()),
		}
		cur.Status.PullRequest = &v1alpha1.PullRequestStatus{Number: number, URL: url, State: "open"}
		cur.Status.ActiveRun = nil
		if clearRemediationForgeErrors(&cur) {
			v1alpha1.SyncStalledCondition(&cur)
		}
		if cur.Status.Phase == v1alpha1.PhaseRemediating {
			if err := v1alpha1.SetPhase(&cur, v1alpha1.PhaseInReview, r.now()); err != nil {
				return err
			}
		}
		return r.Status().Update(ctx, &cur)
	})
}

// handOff records an agent's "not safely fixable" verdict
// (Remediating→HandedOff).
func (r *RemediationReconciler) handOff(
	ctx context.Context, rem *v1alpha1.Remediation, result *envelope.Remediation,
	transcript *runarchive.Record,
) error {
	if err := r.stampChild(ctx, rem, result, v1alpha1.RunComplete, transcript, func(cur *v1alpha1.Remediation) {
		cur.Status.Success = false
		cur.Status.Confidence = agentresult.FormatConfidence(result.Confidence)
	}); err != nil {
		return err
	}
	return r.finishFinding(ctx, rem, result, v1alpha1.PhaseHandedOff, "agent reported the finding is not safely fixable")
}

// stageOf is the stage of a remediation event that may not have arrived.
func stageOf(result *envelope.Remediation) *envelope.Stage {
	if result == nil {
		return nil
	}
	return &result.Stage
}

// fail retries (Remediating→Queued) or exhausts (Remediating→Failed).
// reported is the agent's own stage when it emitted one. Its accounting
// survives the failure so the run's turns, tokens and cost still reach the
// child and the rollups: a failed run spent real money, and the
// estimate-against-actual averages depend on it being counted. reported is
// nil when no event arrived at all.
func (r *RemediationReconciler) fail(
	ctx context.Context, rem *v1alpha1.Remediation, outcome, detail string, reported *envelope.Stage,
	transcript *runarchive.Record,
) error {
	result := &envelope.Remediation{Stage: agentresult.FailedStage(reported, outcome, detail)}
	if err := r.stampChild(ctx, rem, result, v1alpha1.RunFailed, transcript, nil); err != nil {
		return err
	}
	return r.finishFinding(ctx, rem, result, r.failTarget(rem, outcome), outcome+": "+detail)
}

// failTarget is where a failed run sends its finding: back to Queued for
// another attempt, or to Failed once attempts run out.
func (r *RemediationReconciler) failTarget(rem *v1alpha1.Remediation, outcome string) v1alpha1.Phase {
	maxAttempts := r.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 2
	}
	// An archive outage is not something another attempt fixes: stop at
	// Failed for a human retry rather than spending attempts on it.
	if rem.Spec.Attempt >= maxAttempts || outcome == runarchive.OutcomeArchiveFailed {
		return v1alpha1.PhaseFailed
	}
	return v1alpha1.PhaseQueued
}

// finishFinding applies the post-run phase and summary to the finding.
func (r *RemediationReconciler) finishFinding(
	ctx context.Context, rem *v1alpha1.Remediation, result *envelope.Remediation,
	to v1alpha1.Phase, reason string,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		key := types.NamespacedName{Namespace: rem.Namespace, Name: rem.Spec.FindingRef.Name}
		if err := r.Get(ctx, key, &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Phase != v1alpha1.PhaseRemediating {
			return nil
		}
		cur.Status.Remediation = &v1alpha1.RemediationSummary{
			Name: rem.Name, Attempt: rem.Spec.Attempt,
			Outcome: string(result.Outcome), Success: false,
			CompletedAt: timePtr(r.now()),
		}
		cur.Status.ActiveRun = nil
		cur.Status.LastFailureReason = agentresult.TruncateDetail(reason)
		if clearRemediationForgeErrors(&cur) {
			v1alpha1.SyncStalledCondition(&cur)
		}
		if err := v1alpha1.SetPhase(&cur, to, r.now()); err != nil {
			return err
		}
		return r.Status().Update(ctx, &cur)
	})
}

// stampChild writes the run result onto the Remediation.
func (r *RemediationReconciler) stampChild(
	ctx context.Context, rem *v1alpha1.Remediation, result *envelope.Remediation,
	phase v1alpha1.RunPhase, transcript *runarchive.Record, extra func(*v1alpha1.Remediation),
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Remediation
		if err := r.Get(ctx, client.ObjectKeyFromObject(rem), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		cur.Status.Phase = phase
		cur.Status.RateLimit = nil
		cur.Status.ForgeError = nil
		cur.Status.Stage = agentresult.FromStage(&result.Stage)
		transcript.Apply(cur.Status.Stage, &cur.Status.Conditions, cur.Generation)
		cur.Status.Report = agentresult.TruncateReport(result.ReportMarkdown)
		if extra != nil {
			extra(&cur)
		}
		meta.SetStatusCondition(&cur.Status.Conditions, metav1.Condition{
			Type:               v1alpha1.ConditionComplete,
			Status:             metav1.ConditionTrue,
			Reason:             nonEmptyReason(string(result.Outcome)),
			Message:            result.Detail,
			ObservedGeneration: cur.Generation,
		})
		releaseHeld(&cur.Status.Conditions, cur.Generation)
		return r.Status().Update(ctx, &cur)
	})
}

// finalize cleans the child's Job/Secret before deletion (FinalizerJobs).
func (r *RemediationReconciler) finalize(ctx context.Context, rem *v1alpha1.Remediation) error {
	if rem.Status.JobRef != nil {
		if err := r.Runner.Delete(ctx, rem.Status.JobRef.Name); err != nil && !kerrors.IsNotFound(err) {
			return err
		}
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Remediation
		if err := r.Get(ctx, client.ObjectKeyFromObject(rem), &cur); err != nil {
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

// SetupWithManager wires the reconciler and its scheduler fan-in.
func (r *RemediationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	mapJob := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		if obj.GetLabels()[v1alpha1.LabelRunKind] != string(v1alpha1.RunKindRemediation) {
			return nil
		}
		owner := obj.GetLabels()[v1alpha1.LabelOwner]
		if owner == "" {
			return nil
		}
		return []ctrl.Request{
			{Namespace: r.Namespace, Name: owner},
			{Namespace: r.Namespace, Name: remSchedulerRequest},
		}
	})
	mapSelf := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		return []ctrl.Request{
			{Namespace: obj.GetNamespace(), Name: obj.GetName()},
			{Namespace: obj.GetNamespace(), Name: remSchedulerRequest},
		}
	})
	// A finding's spec.retry resumes its stalled push or pull request, and
	// a finding leaving Remediating (a human handed it off) settles a run
	// still waiting to push. Both reach the active run; every other
	// Finding update is ignored.
	mapFinding := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		fnd, ok := obj.(*v1alpha1.Finding)
		if !ok || fnd.Status.ActiveRun == nil || fnd.Status.ActiveRun.Kind != v1alpha1.RunKindRemediation {
			return nil
		}
		return []ctrl.Request{{Namespace: fnd.Namespace, Name: fnd.Status.ActiveRun.Name}}
	})
	findingChanged := predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldF, ok1 := e.ObjectOld.(*v1alpha1.Finding)
			newF, ok2 := e.ObjectNew.(*v1alpha1.Finding)
			return ok1 && ok2 && (oldF.Generation != newF.Generation || oldF.Status.Phase != newF.Status.Phase)
		},
	}
	return ctrl.NewControllerManagedBy(mgr).
		Watches(&v1alpha1.Remediation{}, mapSelf).
		Watches(&batchv1.Job{}, mapJob).
		Watches(&v1alpha1.Finding{}, mapFinding, builder.WithPredicates(findingChanged)).
		Watches(&v1alpha1.Pipeline{}, r.held.Resumed(), builder.WithPredicates(pause.Toggled)).
		Watches(&v1alpha1.Pipeline{}, pause.EnqueueOne(remSchedulerRequest), builder.WithPredicates(pause.Toggled)).
		Named("remediation-run").
		Complete(r)
}

// nonEmptyReason keeps condition reasons non-empty.
func nonEmptyReason(s string) string {
	if s == "" {
		return "Unknown"
	}
	return s
}

// timePtr wraps a time for CRD fields.
func timePtr(t time.Time) *metav1.Time {
	mt := metav1.NewTime(t)
	return &mt
}

func (r *RemediationReconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

func (r *RemediationReconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}
