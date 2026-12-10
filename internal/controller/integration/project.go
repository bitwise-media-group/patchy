// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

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
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/failure"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/generic"
	"github.com/bitwise-media-group/patchy/internal/ghas"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/labels"
	"github.com/bitwise-media-group/patchy/internal/pause"
	"github.com/bitwise-media-group/patchy/internal/report"
	"github.com/bitwise-media-group/patchy/internal/templates"
	"github.com/bitwise-media-group/patchy/internal/wiz"
	"github.com/bitwise-media-group/patchy/internal/wizapi"
	"github.com/bitwise-media-group/patchy/pkg/source"
)

// Projection-state annotations on the Finding: what has already been pushed
// to the tracking item, so re-reconciles stay idempotent without re-reading
// comments. All are integration-controller-owned.
const (
	// AnnotationProjectedBody is the hash of the last rendered body+labels.
	AnnotationProjectedBody = "patchy.bitwisemedia.uk/projected-body"
	// AnnotationProjectedEnrichments is the hash of the last projected
	// enrichment sticky comments.
	AnnotationProjectedEnrichments = "patchy.bitwisemedia.uk/projected-enrichments"
	// AnnotationProjectedInvestigation names the Investigation whose report
	// comment was posted.
	AnnotationProjectedInvestigation = "patchy.bitwisemedia.uk/projected-investigation"
	// AnnotationProjectedRemediation names the Remediation whose report
	// comment was posted.
	AnnotationProjectedRemediation = "patchy.bitwisemedia.uk/projected-remediation"
	// AnnotationProjectedNotice records the phase whose human notice
	// (hold/hand-off/failure) was posted.
	AnnotationProjectedNotice = "patchy.bitwisemedia.uk/projected-notice"
	// AnnotationResolvedSource records the phase whose verdict was written
	// back to the originating source. It is separate from the notice
	// annotation because telling the scanner and telling the humans are
	// independent, so a failure of either must not suppress the other.
	AnnotationResolvedSource = "patchy.bitwisemedia.uk/resolved-source"
	// AnnotationProjectedStall records the stalled forge operation (its
	// operation and stall time) whose notice was posted, so each stall is
	// announced once and a later stall of the same operation again.
	AnnotationProjectedStall = "patchy.bitwisemedia.uk/projected-stall"
)

// trackerClient is the subset of ghclient.Client the projection needs; tests
// substitute a fake.
type trackerClient interface {
	Create(ctx context.Context, repo ghclient.Repo, req ghclient.IssueRequest) (*ghclient.Issue, error)
	GetIssue(ctx context.Context, repo ghclient.Repo, number int) (*ghclient.Issue, error)
	EditBody(ctx context.Context, repo ghclient.Repo, number int, body string) error
	AddLabels(ctx context.Context, repo ghclient.Repo, number int, add []string) error
	RemoveLabel(ctx context.Context, repo ghclient.Repo, number int, name string) error
	Comment(ctx context.Context, repo ghclient.Repo, number int, body string) error
	ListComments(ctx context.Context, repo ghclient.Repo, number int) ([]*ghclient.Comment, error)
	EditComment(ctx context.Context, repo ghclient.Repo, commentID int64, body string) error
	Assign(ctx context.Context, repo ghclient.Repo, number int, logins []string) error
	Close(ctx context.Context, repo ghclient.Repo, number int) error
	DismissAlert(ctx context.Context, repo ghclient.Repo, number int, reason, comment string) error
	ResolveSecretAlert(ctx context.Context, repo ghclient.Repo, number int, resolution, comment string) error
}

// FindingReconciler projects each Finding (and its children's results) onto
// its tracking issue, and owns the accumulation-window condition.
type FindingReconciler struct {
	client.Client
	// APIReader reads past the informer cache (the manager's
	// GetAPIReader); nil falls back to the cached Client (tests). The
	// projection's side effects on the forge are not idempotent, so every
	// "already done?" check before one, and every conflict retry recording
	// one, must read the server: the cache can lag this reconciler's own
	// writes, so a reconcile queued behind the one that posted a comment
	// can start from a Finding without the annotation recording it.
	APIReader client.Reader
	// Creds builds Integration API clients.
	Creds *Creds
	// Namespace the Findings live in.
	Namespace string
	// Concurrency is the number of findings projected in parallel; <=1 means
	// serial. The default is conservative: every projection may spend GitHub
	// API requests, and parallelism multiplies burst pressure on the
	// installation's rate limit.
	Concurrency int
	// Now tells time; nil means time.Now.
	Now func() time.Time
	// ClientFor overrides the tracker-client construction in tests.
	ClientFor func(ctx context.Context, integ *v1alpha1.Integration, repo ghclient.Repo) (trackerClient, error)
	// WizAPI overrides the Wiz write-back client construction in tests.
	WizAPI func(ctx context.Context, integ *v1alpha1.Integration) (wiz.IssueRejecter, error)
	// GenericResolver overrides the generic write-back construction in tests.
	GenericResolver func(ctx context.Context, integ *v1alpha1.Integration) (source.Resolver, error)
	// Events records a RateLimited event on a finding whose projection is
	// waiting for a GitHub rate limit to lift, and a ForgeError event on
	// one whose projection fails; nil records none.
	Events events.EventRecorder
	// ForgeRetry decides how long a failing projection step is retried
	// before it waits for a human retry.
	ForgeRetry forgeerr.Policy
	// Log receives diagnostics; nil discards.
	Log *slog.Logger

	// held are the findings set aside while the pipeline is suspended.
	held pause.Held
}

// Reconcile implements the projection control loop.
func (r *FindingReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var fnd v1alpha1.Finding
	if err := r.Get(ctx, req.NamespacedName, &fnd); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !fnd.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	pl, err := pause.Get(ctx, r.Client, fnd.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pl.Suspended() {
		// The whole pipeline is suspended: no forge calls, and the
		// accumulation window stands still. The resume wakes it.
		r.held.Hold(req.NamespacedName)
		return ctrl.Result{}, nil
	}

	requeue, err := r.closeAccumulation(ctx, &fnd, pl)
	if err != nil {
		return ctrl.Result{}, err
	}

	// The verdict write-back is independent of the tracking projection. A
	// finding with no tracking issue (repo-less, or with tracking disabled
	// entirely) must still have its alerts resolved in the tool they came
	// from, or they sit open there after patchy has closed them here. Each
	// step fails, backs off and stalls on its own.
	result := ctrl.Result{RequeueAfter: requeue}
	resolved, res, err := r.step(ctx, &fnd, opResolveAlerts, []string{opResolveAlerts}, r.resolveSource, requeue)
	if err != nil {
		return ctrl.Result{}, err
	}
	result = soonest(result, res)

	op := opUpdateIssue
	if fnd.Status.Tracking == nil {
		op = opOpenIssue
	}
	projected, res, err := r.step(ctx, &fnd, op, []string{opOpenIssue, opUpdateIssue}, r.project, requeue)
	if err != nil {
		return ctrl.Result{}, err
	}
	result = soonest(result, res)
	if resolved && projected && fnd.Status.RateLimit != nil {
		r.setRateLimit(ctx, &fnd, nil)
	}
	return result, nil
}

// soonest merges two requeue decisions, keeping the earlier wait.
func soonest(a, b ctrl.Result) ctrl.Result {
	if b.RequeueAfter > 0 && (a.RequeueAfter == 0 || b.RequeueAfter < a.RequeueAfter) {
		a.RequeueAfter = b.RequeueAfter
	}
	return a
}

// step runs one forge-writing step of the projection under the forge
// error policy. ops are the status.forgeErrors entries the step owns, and
// op is the one a failure now records. A step whose last failure is still
// backing off, or has stalled with no human retry since, is skipped
// without calling the forge. ok reports a clean pass.
//
// A rate limit requeues at its deadline (see rateLimited) and spends
// nothing. A Kubernetes API error is returned for the work queue's
// backoff. Any other error is the forge's: it is classified and recorded
// on the finding, and retried with backoff until it stalls (at once for a
// permanent failure). A clean pass clears the step's record.
func (r *FindingReconciler) step(
	ctx context.Context, fnd *v1alpha1.Finding, op string, ops []string,
	run func(context.Context, *v1alpha1.Finding) error, requeue time.Duration,
) (ok bool, res ctrl.Result, err error) {
	if held, wait := r.forgeHeld(ctx, fnd, ops); held {
		return false, ctrl.Result{RequeueAfter: wait}, nil
	}
	runErr := run(ctx, fnd)
	if runErr == nil {
		return true, ctrl.Result{}, r.forgeRecovered(ctx, fnd, ops)
	}
	if _, limited := ghclient.LimitOf(runErr, time.Now()); limited {
		res, err := r.rateLimited(ctx, fnd, runErr, op, requeue)
		return false, res, err
	}
	var status kerrors.APIStatus
	if errors.As(runErr, &status) {
		return false, ctrl.Result{}, runErr
	}
	res, err = r.forgeFailed(ctx, fnd, op, ops, runErr)
	return false, res, err
}

// forgeHeld reports whether a step must not call the forge yet: one of its
// operations is backing off (wait is how long), or has stalled and no
// human retry has come since (wait is zero: the retry requeues it).
func (r *FindingReconciler) forgeHeld(ctx context.Context, fnd *v1alpha1.Finding, ops []string) (bool, time.Duration) {
	pl, _ := pause.Get(ctx, r.Client, fnd.Namespace) // a failed read waits on the unshifted backoff
	for _, op := range ops {
		e := v1alpha1.ForgeErrorFor(fnd.Status.ForgeErrors, op)
		switch {
		case e == nil:
		case e.Stalled():
			if !v1alpha1.ForgeRetryRequested(fnd, e) {
				return true, 0
			}
		default:
			if wait, ok := forgeerr.WaitPaused(e, r.now(), pl); ok {
				return true, wait
			}
		}
	}
	return false, 0
}

// forgeFailed records a failed projection step on the finding
// (status.forgeErrors, Stalled, an event) and returns when to try again:
// after the backoff, or never by itself once it has stalled.
func (r *FindingReconciler) forgeFailed(
	ctx context.Context, fnd *v1alpha1.Finding, op string, ops []string, cause error,
) (ctrl.Result, error) {
	now := r.now()
	var prev *v1alpha1.ForgeError
	for _, o := range ops {
		if e := v1alpha1.ForgeErrorFor(fnd.Status.ForgeErrors, o); e != nil {
			prev = e
		}
	}
	pl, _ := pause.Get(ctx, r.Client, fnd.Namespace) // a failed read counts the window unshifted
	next := r.ForgeRetry.RecordPaused(prev, op, forge.Classify(cause), now, pl)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		for _, o := range ops {
			v1alpha1.RemoveForgeError(&cur.Status.ForgeErrors, o)
		}
		v1alpha1.SetForgeError(&cur.Status.ForgeErrors, next)
		v1alpha1.SyncStalledCondition(&cur)
		if err := r.Status().Update(ctx, &cur); err != nil {
			return err
		}
		fnd.Status.ForgeErrors, fnd.Status.Conditions = cur.Status.ForgeErrors, cur.Status.Conditions
		return nil
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	attrs := make([]slog.Attr, 0, 6)
	attrs = append(attrs,
		slog.String("finding", fnd.Name), slog.String("operation", op), slog.String("reason", next.Reason),
		slog.Int("attempts", int(next.Attempts)), slog.String("error", cause.Error()))
	if next.Stalled() {
		r.log().LogAttrs(ctx, slog.LevelWarn, "finding projection stalled; waiting for a retry", attrs...)
		if r.Events != nil {
			r.Events.Eventf(fnd, nil, corev1.EventTypeWarning, v1alpha1.ReasonForgeError, "Project",
				"could not %s (%s), waiting for a retry: %s %s", op, next.Reason, next.Message, next.Hint)
		}
		return ctrl.Result{}, nil
	}
	after := next.RetryAt.Sub(now)
	r.log().LogAttrs(ctx, slog.LevelInfo, "finding projection failed; will retry",
		append(attrs, slog.Duration("retry_after", after))...)
	if r.Events != nil {
		r.Events.Eventf(fnd, nil, corev1.EventTypeWarning, v1alpha1.ReasonForgeError, "Project",
			"could not %s (%s), retrying at %s: %s", op, next.Reason,
			next.RetryAt.UTC().Format(time.RFC3339), next.Message)
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// forgeRecovered clears a step's forge errors after a clean pass.
func (r *FindingReconciler) forgeRecovered(ctx context.Context, fnd *v1alpha1.Finding, ops []string) error {
	owned := func(f *v1alpha1.Finding) bool {
		for _, op := range ops {
			if v1alpha1.ForgeErrorFor(f.Status.ForgeErrors, op) != nil {
				return true
			}
		}
		return false
	}
	if !owned(fnd) {
		return nil
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !owned(&cur) {
			return nil
		}
		for _, op := range ops {
			v1alpha1.RemoveForgeError(&cur.Status.ForgeErrors, op)
		}
		v1alpha1.SyncStalledCondition(&cur)
		if err := r.Status().Update(ctx, &cur); err != nil {
			return err
		}
		fnd.Status.ForgeErrors, fnd.Status.Conditions = cur.Status.ForgeErrors, cur.Status.Conditions
		return nil
	})
}

// The GitHub writes a projection can wait on, as RateLimitHold operations.
const (
	opResolveAlerts = v1alpha1.ForgeOpResolveAlerts
	opOpenIssue     = v1alpha1.ForgeOpOpenIssue
	opUpdateIssue   = v1alpha1.ForgeOpUpdateIssue
)

// rateLimited handles a reconcile error. A GitHub rate limit requeues the
// finding for when it lifts, plus jitter, instead of returning the error:
// the work queue's backoff would retry the finding every few seconds while
// the limit holds, then leave it idle for up to about 16 minutes after it
// lifts, and the findings that happen to be due at that moment would all
// fire together and trip the limit again. Any other error is returned
// as it is.
//
// The wait is recorded on the finding as status.rateLimit (for the status
// page) and as an event.
func (r *FindingReconciler) rateLimited(
	ctx context.Context, fnd *v1alpha1.Finding, err error, op string, requeue time.Duration,
) (ctrl.Result, error) {
	limit, limited := ghclient.LimitOf(err, time.Now())
	if !limited {
		return ctrl.Result{}, err
	}
	after, _ := ghclient.RequeueAfter(err, time.Now())
	if requeue > 0 && requeue < after {
		after = requeue
	}
	at := time.Now().Add(after).UTC().Format(time.RFC3339)
	if r.Log != nil {
		r.Log.LogAttrs(ctx, slog.LevelInfo, "finding projection rate limited",
			slog.String("finding", fnd.Name), slog.String("operation", op),
			slog.Duration("retry_after", after), slog.String("error", err.Error()))
	}
	if r.Events != nil {
		r.Events.Eventf(fnd, nil, corev1.EventTypeNormal, v1alpha1.ReasonRateLimited, "Project",
			"GitHub %s rate limit; will %s at %s: %v", limit.Reason, op, at, err)
	}
	r.setRateLimit(ctx, fnd, &v1alpha1.RateLimitHold{
		Until: metav1.NewTime(limit.Until), Reason: limit.Reason, Operation: op,
	})
	return ctrl.Result{RequeueAfter: after}, nil
}

// setRateLimit records (or, with nil, clears) the finding's rate-limit hold,
// best-effort. Every status write requeues the finding, and the deadline
// drifts slightly from pass to pass, so an unchanged wait is not rewritten:
// rewriting it would turn the wait into a loop.
func (r *FindingReconciler) setRateLimit(ctx context.Context, fnd *v1alpha1.Finding, hold *v1alpha1.RateLimitHold) {
	if v1alpha1.SameRateLimitHold(fnd.Status.RateLimit, hold) {
		return
	}
	_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if v1alpha1.SameRateLimitHold(cur.Status.RateLimit, hold) {
			return nil
		}
		cur.Status.RateLimit = hold
		return r.Status().Update(ctx, &cur)
	})
}

// resolveSource writes the pipeline's verdict back to the originating
// sources, once per phase entry.
func (r *FindingReconciler) resolveSource(ctx context.Context, fnd *v1alpha1.Finding) error {
	phase := fnd.Status.Phase
	if phase != v1alpha1.PhaseDismissed {
		return nil // only an ignore verdict has anything to say
	}
	if fnd.GetAnnotations()[AnnotationResolvedSource] == string(phase) {
		return nil
	}
	if owed, err := r.owed(ctx, fnd, AnnotationResolvedSource, string(phase)); err != nil || !owed {
		return err
	}
	if err := r.resolveAlerts(ctx, fnd); err != nil {
		return err
	}
	return r.markProjected(ctx, fnd, map[string]string{AnnotationResolvedSource: string(phase)})
}

// closeAccumulation flips AccumulationComplete once the window elapses,
// returning the remaining wait when it has not. Time the pipeline spent
// suspended since the finding was created extends the window, so a finding
// still gathering alerts when patchy was suspended gathers for its full
// window.
func (r *FindingReconciler) closeAccumulation(
	ctx context.Context, fnd *v1alpha1.Finding, pl *v1alpha1.Pipeline,
) (time.Duration, error) {
	if meta.IsStatusConditionTrue(fnd.Status.Conditions, v1alpha1.ConditionAccumulationComplete) {
		return 0, nil
	}
	until := fnd.Status.AccumulateUntil
	if until == nil {
		return 0, nil // ingest still initializing status; its update re-queues us
	}
	now := r.now()
	if wait := pause.Shift(pl, until.Time, fnd.CreationTimestamp.Time, now).Sub(now); wait > 0 {
		return wait, nil
	}
	meta.SetStatusCondition(&fnd.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionAccumulationComplete,
		Status:             metav1.ConditionTrue,
		Reason:             "WindowElapsed",
		ObservedGeneration: fnd.Generation,
	})
	if err := r.Status().Update(ctx, fnd); err != nil {
		if kerrors.IsConflict(err) {
			return time.Second, nil // re-Get on the requeue
		}
		return 0, err
	}
	return 0, nil
}

// project pushes the Finding's current state to its tracking issue.
//
// The guard lives here, not in Reconcile: closeAccumulation runs first and is
// the only writer of the AccumulationComplete condition the investigation
// gate blocks on. Skipping this function is safe. Skipping the reconcile is
// not: it would silently strand every deferred finding at Enhanced.
func (r *FindingReconciler) project(ctx context.Context, fnd *v1alpha1.Finding) error {
	if fnd.Spec.TrackingRef == nil {
		return nil // no tracker configured
	}
	// A cloud finding's repository is resolved by the enhancer chain, which
	// runs at Opened. Projecting before then would open the issue on the
	// fallback repository and strand it there. An issue cannot move once
	// created, so waiting one phase avoids a permanent misfile.
	if fnd.Spec.CloudResource != nil && fnd.Spec.Repository == nil &&
		fnd.Status.Phase == v1alpha1.PhaseOpened {
		return nil
	}
	var integ v1alpha1.Integration
	key := types.NamespacedName{Namespace: fnd.Namespace, Name: fnd.Spec.TrackingRef.Name}
	if err := r.Get(ctx, key, &integ); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !issuesEnabled(&integ) {
		return nil
	}
	repo, err := trackingRepo(fnd, &integ)
	if err != nil {
		return nil // nowhere sane to project
	}
	tracker, err := r.clientFor(ctx, &integ, repo)
	if err != nil {
		return fmt.Errorf("tracker client: %w", err)
	}
	if fnd.Status.Tracking == nil {
		return r.createIssue(ctx, fnd, &integ, tracker, repo)
	}
	if err := r.rerender(ctx, fnd, tracker, repo); err != nil {
		return r.unlinkIfGone(ctx, fnd, err)
	}
	number := int(fnd.Status.Tracking.IssueNumber)
	if err := r.projectComments(ctx, fnd, tracker, repo, number); err != nil {
		return r.unlinkIfGone(ctx, fnd, err)
	}
	if err := r.projectPhase(ctx, fnd, tracker, repo, number); err != nil {
		return r.unlinkIfGone(ctx, fnd, err)
	}
	return nil
}

// trackingRepo picks where the finding's issue lives: its own repository, or
// the tracking Integration's fallback when it has none.
//
// The fallback is what makes a repo-less cloud finding visible to the humans
// who triage it. Without one such a finding exists only in kubectl and the
// status page. It can still be handed off, but to nobody who will see it.
func trackingRepo(fnd *v1alpha1.Finding, integ *v1alpha1.Integration) (ghclient.Repo, error) {
	if fnd.Spec.Repository != nil {
		return parseOwnerRepo(fnd.Spec.Repository.Name)
	}
	if integ.Spec.GitHub != nil && integ.Spec.GitHub.Issues != nil {
		if fallback := integ.Spec.GitHub.Issues.FallbackRepository; fallback != "" {
			return parseOwnerRepo(fallback)
		}
	}
	return ghclient.Repo{}, errNoTrackingRepo
}

// errNoTrackingRepo: the finding has no repository and the tracking
// Integration configures no fallback, so there is nowhere to open an issue.
var errNoTrackingRepo = errors.New("no repository and no fallback repository")

// unlinkIfGone handles a projection error: a 404 means the tracking issue
// no longer exists on the forge (deleted there, or an ephemeral tracker was
// reset), so the dead link is dropped from status and the next reconcile
// projects a fresh issue. Any other error is returned unchanged.
func (r *FindingReconciler) unlinkIfGone(ctx context.Context, fnd *v1alpha1.Finding, cause error) error {
	if !ghclient.IsNotFound(cause) {
		return cause
	}
	if r.Log != nil {
		r.Log.LogAttrs(ctx, slog.LevelWarn, "tracking issue gone; reprojecting",
			slog.String("finding", fnd.Name),
			slog.Int64("issue", fnd.Status.Tracking.IssueNumber))
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		cur.Status.Tracking = nil
		if err := r.Status().Update(ctx, &cur); err != nil {
			return err
		}
		fnd.Status.Tracking = nil
		return nil
	})
	if err != nil {
		return fmt.Errorf("unlink dead tracking issue: %w", err)
	}
	return nil
}

// createIssue opens the tracking issue and links it into status.tracking.
func (r *FindingReconciler) createIssue(
	ctx context.Context, fnd *v1alpha1.Finding, integ *v1alpha1.Integration,
	tracker trackerClient, repo ghclient.Repo,
) error {
	// The cached Finding may predate the link a previous reconcile wrote;
	// creating on its word would open a second issue.
	var cur v1alpha1.Finding
	if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
		return client.IgnoreNotFound(err)
	}
	if cur.Status.Tracking != nil {
		fnd.Status.Tracking = cur.Status.Tracking
		return nil // the next reconcile projects onto the linked issue
	}
	body, err := templates.RenderFindingIssue(fnd)
	if err != nil {
		return err
	}
	desired := projectedLabels(fnd)
	issue, err := tracker.Create(ctx, repo, ghclient.IssueRequest{
		Title:  templates.FindingIssueTitle(fnd),
		Body:   body,
		Labels: desired.Render(),
	})
	if err != nil {
		return fmt.Errorf("create tracking issue: %w", err)
	}
	// The issue exists, so the link write must survive status contention. A
	// dropped link would make the next reconcile duplicate the issue, so
	// re-Get and retry conflicts here rather than surfacing them.
	tracking := &v1alpha1.TrackingStatus{
		Integration: integ.Name,
		IssueNumber: int64(issue.Number),
		URL:         issueURL(integ, repo, issue.Number),
		State:       "open",
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Tracking == nil {
			cur.Status.Tracking = tracking
		}
		if err := r.Status().Update(ctx, &cur); err != nil {
			return err
		}
		fnd.Status.Tracking = cur.Status.Tracking
		return nil
	})
	if err != nil {
		return fmt.Errorf("link tracking issue: %w", err)
	}
	return r.markProjected(ctx, fnd, map[string]string{
		AnnotationProjectedBody: hashOf(body + strings.Join(desired.Render(), "|")),
	})
}

// rerender pushes body and label changes when the projected hash moved.
func (r *FindingReconciler) rerender(
	ctx context.Context, fnd *v1alpha1.Finding, tracker trackerClient, repo ghclient.Repo,
) error {
	body, err := templates.RenderFindingIssue(fnd)
	if err != nil {
		return err
	}
	desired := projectedLabels(fnd)
	number := int(fnd.Status.Tracking.IssueNumber)
	rendered := hashOf(body + strings.Join(desired.Render(), "|"))
	if fnd.GetAnnotations()[AnnotationProjectedBody] == rendered {
		return nil
	}
	issue, err := tracker.GetIssue(ctx, repo, number)
	if err != nil {
		return fmt.Errorf("get tracking issue: %w", err)
	}
	if issue.Body != body {
		if err := tracker.EditBody(ctx, repo, number, body); err != nil {
			return err
		}
	}
	add, remove := labels.Diff(labels.Parse(issue.Labels), desired)
	if len(add) > 0 {
		if err := tracker.AddLabels(ctx, repo, number, add); err != nil {
			return err
		}
	}
	for _, l := range remove {
		if err := tracker.RemoveLabel(ctx, repo, number, l); err != nil {
			return err
		}
	}
	return r.markProjected(ctx, fnd, map[string]string{AnnotationProjectedBody: rendered})
}

// projectComments keeps the enrichment sticky comments current and posts
// report comments not yet projected.
func (r *FindingReconciler) projectComments(
	ctx context.Context, fnd *v1alpha1.Finding, tracker trackerClient, repo ghclient.Repo, number int,
) error {
	ann := fnd.GetAnnotations()

	if err := r.projectEnrichments(ctx, fnd, tracker, repo, number); err != nil {
		return err
	}

	if inv := fnd.Status.Investigation; inv != nil && ann[AnnotationProjectedInvestigation] != inv.Name {
		var child v1alpha1.Investigation
		if err := r.projectReport(ctx, fnd, tracker, repo, number, "Investigation", inv.Name, inv.Attempt,
			AnnotationProjectedInvestigation, &child, func() string { return child.Status.Report }); err != nil {
			return err
		}
	}
	if rem := fnd.Status.Remediation; rem != nil && ann[AnnotationProjectedRemediation] != rem.Name {
		var child v1alpha1.Remediation
		if err := r.projectReport(ctx, fnd, tracker, repo, number, "Remediation", rem.Name, rem.Attempt,
			AnnotationProjectedRemediation, &child, func() string { return child.Status.Report }); err != nil {
			return err
		}
	}
	return r.projectStall(ctx, fnd, tracker, repo, number)
}

// projectStall tells the issue's humans, once per stall, that a forge
// operation elsewhere in the pipeline (fetching the repository, pushing the
// fix, opening its pull request) has stopped and what to fix before
// retrying. Stalls of the projection's own operations are not announced:
// the issue they would be posted on is what is failing.
func (r *FindingReconciler) projectStall(
	ctx context.Context, fnd *v1alpha1.Finding, tracker trackerClient, repo ghclient.Repo, number int,
) error {
	stalled := slices.DeleteFunc(v1alpha1.StalledForgeErrors(fnd), func(e v1alpha1.ForgeError) bool {
		return e.Operation == opResolveAlerts || e.Operation == opOpenIssue || e.Operation == opUpdateIssue
	})
	if len(stalled) == 0 {
		return nil
	}
	stall := &stalled[0]
	key := stall.Operation + "@" + stall.StalledAt.UTC().Format(time.RFC3339)
	if fnd.GetAnnotations()[AnnotationProjectedStall] == key {
		return nil
	}
	if owed, err := r.owed(ctx, fnd, AnnotationProjectedStall, key); err != nil || !owed {
		return err
	}
	if err := r.notify(ctx, tracker, repo, number, fnd.Status.Owners, stallNotice(fnd, stall)); err != nil {
		return err
	}
	return r.markProjected(ctx, fnd, map[string]string{AnnotationProjectedStall: key})
}

// stallNotice is the comment announcing a stalled forge operation.
func stallNotice(fnd *v1alpha1.Finding, e *v1alpha1.ForgeError) string {
	var b strings.Builder
	fmt.Fprintf(&b, "patchy could not %s (%s) and has stopped retrying.", e.Operation, e.Reason)
	if e.Hint != "" {
		b.WriteString("\n\n" + e.Hint)
	}
	if e.Message != "" {
		b.WriteString("\n\nThe forge said: `" + strings.ReplaceAll(e.Message, "`", "'") + "`")
	}
	fmt.Fprintf(&b, "\n\nOnce that is fixed, retry the finding from the status page or with "+
		"`patchy retry finding %s`.", fnd.Name)
	return b.String()
}

// projectReport posts one stage child's report comment, once: annotation
// names the child whose report was posted. Both the owed check and the
// child read go to the server. The child's report lands just before the
// Finding's summary names it, so a cached read can still see it empty and
// would mark the report projected without ever posting it.
func (r *FindingReconciler) projectReport(
	ctx context.Context, fnd *v1alpha1.Finding, tracker trackerClient, repo ghclient.Repo, number int,
	stage, name string, attempt int32, annotation string, child client.Object, reportOf func() string,
) error {
	owed, err := r.owed(ctx, fnd, annotation, name)
	if err != nil || !owed {
		return err
	}
	key := types.NamespacedName{Namespace: fnd.Namespace, Name: name}
	if err := r.live().Get(ctx, key, child); err == nil && reportOf() != "" {
		// Status.Report carries the machine frontmatter; comments are
		// presentation, so render the markdown body only.
		comment := templates.RenderStageReportComment(stage, attempt, report.StripFrontmatter(reportOf()))
		if err := tracker.Comment(ctx, repo, number, comment); err != nil {
			return err
		}
	}
	return r.markProjected(ctx, fnd, map[string]string{annotation: name})
}

// projectEnrichments keeps one sticky comment per enhancer up to date: an
// enrichment's markdown lands in a marker-headed comment that is edited in
// place when the content moves, never re-posted. Attributes carry no
// comment; they project as labels via projectedLabels.
func (r *FindingReconciler) projectEnrichments(
	ctx context.Context, fnd *v1alpha1.Finding, tracker trackerClient, repo ghclient.Repo, number int,
) error {
	var desired []string
	for _, e := range fnd.Status.Enrichments {
		if e.Markdown != "" {
			desired = append(desired, templates.RenderEnrichmentProjection(e))
		}
	}
	var state string
	if len(desired) > 0 {
		state = hashOf(strings.Join(desired, "\x00"))
	}
	if fnd.GetAnnotations()[AnnotationProjectedEnrichments] == state {
		return nil
	}
	var existing []*ghclient.Comment
	if len(desired) > 0 {
		var err error
		if existing, err = tracker.ListComments(ctx, repo, number); err != nil {
			return err
		}
	}
	for _, body := range desired {
		marker, _, _ := strings.Cut(body, "\n")
		sticky := findSticky(existing, marker)
		switch {
		case sticky == nil:
			if err := tracker.Comment(ctx, repo, number, body); err != nil {
				return err
			}
		case sticky.Body != body:
			if err := tracker.EditComment(ctx, repo, sticky.ID, body); err != nil {
				return err
			}
		}
	}
	return r.markProjected(ctx, fnd, map[string]string{AnnotationProjectedEnrichments: state})
}

// findSticky returns the first comment headed by marker, or nil.
func findSticky(comments []*ghclient.Comment, marker string) *ghclient.Comment {
	for _, c := range comments {
		if c.Body == marker || strings.HasPrefix(c.Body, marker+"\n") {
			return c
		}
	}
	return nil
}

// projectPhase performs the phase-driven tracking actions: notices and
// assignment for human-owned phases, alert dismissal and closure for
// Dismissed, closure for Remediated.
func (r *FindingReconciler) projectPhase(
	ctx context.Context, fnd *v1alpha1.Finding, tracker trackerClient, repo ghclient.Repo, number int,
) error {
	ann := fnd.GetAnnotations()
	phase := fnd.Status.Phase
	if ann[AnnotationProjectedNotice] == string(phase) {
		return nil
	}
	switch phase {
	case v1alpha1.PhaseAwaitingApproval, v1alpha1.PhaseHandedOff, v1alpha1.PhaseFailed,
		v1alpha1.PhaseDismissed, v1alpha1.PhaseRemediated:
		if owed, err := r.owed(ctx, fnd, AnnotationProjectedNotice, string(phase)); err != nil || !owed {
			return err
		}
	default:
		return nil // no notice for this phase; skip the server read
	}

	switch phase {
	case v1alpha1.PhaseAwaitingApproval:
		notice := "patchy is holding this remediation for human approval. " +
			"Comment `" + r.approveCommand(ctx, fnd) + "` to let it proceed."
		if fnd.IsSecret() {
			notice = "patchy is holding this leaked secret's cleanup for human approval. " +
				"Rotate or revoke the credential with its issuer first: the pull request only removes it " +
				"from the code, which does not invalidate it. Then comment `" + r.approveCommand(ctx, fnd) +
				"` to open the cleanup pull request."
		}
		if err := r.notify(ctx, tracker, repo, number, fnd.Status.Owners, notice); err != nil {
			return err
		}
	case v1alpha1.PhaseHandedOff:
		notice := "patchy has handed this finding to its human owners" + noticeReason(fnd) + "."
		if err := r.notify(ctx, tracker, repo, number, fnd.Status.Owners, notice); err != nil {
			return err
		}
	case v1alpha1.PhaseFailed:
		notice := "patchy could not remediate this finding automatically" + failedNoticeReason(fnd) +
			"; it needs human attention."
		if err := r.notify(ctx, tracker, repo, number, fnd.Status.Owners, notice); err != nil {
			return err
		}
	case v1alpha1.PhaseDismissed:
		// The alert write-back happens in resolveSource, before projection:
		// it is owed whether or not this finding has a tracking issue.
		if err := tracker.Comment(ctx, repo, number, dismissedNotice(fnd)); err != nil {
			return err
		}
		if err := tracker.Close(ctx, repo, number); err != nil {
			return err
		}
		r.setTrackingState(ctx, fnd, "closed")
	case v1alpha1.PhaseRemediated:
		if err := tracker.Close(ctx, repo, number); err != nil {
			return err
		}
		r.setTrackingState(ctx, fnd, "closed")
	default:
		return nil
	}
	return r.markProjected(ctx, fnd, map[string]string{AnnotationProjectedNotice: string(phase)})
}

// notify posts a notice comment and assigns owners.
func (r *FindingReconciler) notify(
	ctx context.Context, tracker trackerClient, repo ghclient.Repo, number int, owners []string, notice string,
) error {
	if err := tracker.Comment(ctx, repo, number, notice); err != nil {
		return err
	}
	if len(owners) > 0 {
		// Best-effort: the notice is posted, and an owner GitHub will not
		// assign (not a collaborator, say) must neither stall the
		// projection nor, by failing the pass, post the notice twice.
		if err := tracker.Assign(ctx, repo, number, owners); err != nil {
			if _, limited := ghclient.LimitOf(err, time.Now()); limited {
				return err
			}
			r.log().LogAttrs(ctx, slog.LevelWarn, "assign tracking issue owners",
				slog.Int("issue", number), slog.Any("owners", owners), slog.String("error", err.Error()))
		}
	}
	return nil
}

// resolveAlerts tells each source what the pipeline decided about its own
// alerts: GHAS dismisses them, a cloud source would mute them.
//
// Alerts are grouped by the source that produced them and handed to that
// source's resolver, so provenance is a recorded fact rather than something
// inferred from the shape of an id. A source that implements no write-back is
// skipped: reading alone is a complete source.
func (r *FindingReconciler) resolveAlerts(ctx context.Context, fnd *v1alpha1.Finding) error {
	verdict := source.Verdict{
		Kind:    source.VerdictIgnore,
		Reason:  verdictReason(fnd),
		Comment: "Dismissed by patchy: investigation recommended ignore.",
	}
	var errs []error
	for sourceID, alerts := range fnd.AlertsBySource() {
		resolver, err := r.resolverFor(ctx, fnd, sourceID)
		if err != nil {
			if errors.Is(err, ErrNoIntegration) {
				continue // the source's integration is gone; nothing to tell
			}
			errs = append(errs, err)
			continue
		}
		if resolver == nil {
			continue // this source has no write-back
		}
		if err := resolver.Resolve(ctx, toAlertRefs(alerts), verdict); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// resolverFor builds the write-back for one source, or nil when that source
// has none. It dispatches on the source id recorded at ingest rather than on
// a capability predicate, so a second source is a new case here and nothing
// more.
func (r *FindingReconciler) resolverFor(
	ctx context.Context, fnd *v1alpha1.Finding, sourceID string,
) (source.Resolver, error) {
	switch sourceID {
	case ghas.ID:
		integ, err := selectIntegration(ctx, r.Client, fnd.Namespace, codeScanningEnabled)
		if err != nil {
			return nil, err
		}
		// A repo-less finding has nothing on GitHub to dismiss; the resolver
		// handles the zero repo, so this need not special-case it.
		var repo ghclient.Repo
		if fnd.Spec.Repository != nil {
			repo, _ = parseOwnerRepo(fnd.Spec.Repository.Name)
		}
		gh, err := r.clientFor(ctx, integ, repo)
		if err != nil {
			return nil, err
		}
		return ghas.NewResolver(gh, repo), nil
	case ghas.SecretsID:
		integ, err := selectIntegration(ctx, r.Client, fnd.Namespace, secretScanningEnabled)
		if err != nil {
			return nil, err
		}
		var repo ghclient.Repo
		if fnd.Spec.Repository != nil {
			repo, _ = parseOwnerRepo(fnd.Spec.Repository.Name)
		}
		gh, err := r.clientFor(ctx, integ, repo)
		if err != nil {
			return nil, err
		}
		return ghas.NewSecretsResolver(gh, repo), nil
	case wiz.IssuesID:
		integ, err := selectIntegration(ctx, r.Client, fnd.Namespace, wizIssuesEnabled)
		if err != nil {
			return nil, err
		}
		if integ.Spec.Wiz.API == nil {
			return nil, nil // write-back not configured; ingestion stays one-way
		}
		api, err := r.wizClientFor(ctx, integ)
		if err != nil {
			return nil, err
		}
		return wiz.NewResolver(api), nil
	default:
		// Security Command Center findings would be muted here once
		// integration-controller holds a Google Cloud write credential; the
		// hook is in place and internal/scc implements source.Handler only.
		// Wiz Defend threats have no write-back: a runtime detection is a
		// record, not a state to dismiss.
		//
		// Any other source id is a generic integration's name, which is
		// what makes generic write-back a lookup rather than a new case.
		return r.genericResolverFor(ctx, fnd, sourceID)
	}
}

// genericResolverFor builds the write-back for a generic source, or nil when
// the named Integration is gone, is not generic, or has the resolver off.
// This matches the typed providers, where reading alone is a complete source.
func (r *FindingReconciler) genericResolverFor(
	ctx context.Context, fnd *v1alpha1.Finding, sourceID string,
) (source.Resolver, error) {
	var integ v1alpha1.Integration
	key := types.NamespacedName{Namespace: fnd.Namespace, Name: sourceID}
	if err := r.Get(ctx, key, &integ); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, nil // an unknown source id has no write-back
		}
		return nil, fmt.Errorf("get generic integration %s: %w", key, err)
	}
	if !genericResolverEnabled(&integ) {
		return nil, nil
	}
	if r.GenericResolver != nil {
		return r.GenericResolver(ctx, &integ)
	}
	secret, err := r.Creds.WebhookSecret(ctx, &integ)
	if err != nil {
		return nil, err
	}
	res := integ.Spec.Generic.Source.Resolver
	c, err := generic.NewClient(generic.ClientOptions{
		URL:     res.URL,
		Secret:  secret,
		Timeout: res.Timeout.Duration,
	})
	if err != nil {
		return nil, err
	}
	return generic.NewResolver(c, integ.Name), nil
}

// wizClientFor builds the Wiz write-back client, honouring the WizAPI test
// override.
func (r *FindingReconciler) wizClientFor(
	ctx context.Context, integ *v1alpha1.Integration,
) (wiz.IssueRejecter, error) {
	if r.WizAPI != nil {
		return r.WizAPI(ctx, integ)
	}
	id, secret, err := r.Creds.WizAPICreds(ctx, integ)
	if err != nil {
		return nil, err
	}
	return wizapi.New(wizapi.Options{
		Endpoint:     integ.Spec.Wiz.API.Endpoint,
		TokenURL:     integ.Spec.Wiz.API.TokenURL,
		ClientID:     id,
		ClientSecret: secret,
	})
}

// toAlertRefs adapts the CR's alerts to the pkg/source shape.
func toAlertRefs(alerts []v1alpha1.Alert) []source.AlertRef {
	out := make([]source.AlertRef, 0, len(alerts))
	for _, a := range alerts {
		out = append(out, source.AlertRef{ID: a.ID, Source: a.Source, URL: a.URL})
	}
	return out
}

// setTrackingState updates status.tracking.state under conflict retry,
// best-effort (the issue webhook also maintains it).
func (r *FindingReconciler) setTrackingState(ctx context.Context, fnd *v1alpha1.Finding, state string) {
	_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Tracking == nil || cur.Status.Tracking.State == state {
			return nil
		}
		cur.Status.Tracking.State = state
		return r.Status().Update(ctx, &cur)
	})
}

// live is the uncached reader (see APIReader).
func (r *FindingReconciler) live() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// owed re-reads the Finding from the server and reports whether the
// one-shot side effect recorded as annotation key=value is still owed.
// The caller's cached copy has already said it is; this is the check that
// counts. When it is not owed, fnd adopts the server's annotations.
func (r *FindingReconciler) owed(ctx context.Context, fnd *v1alpha1.Finding, key, value string) (bool, error) {
	var cur v1alpha1.Finding
	if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if cur.GetAnnotations()[key] == value {
		fnd.SetAnnotations(cur.GetAnnotations())
		return false, nil
	}
	return true, nil
}

// markProjected merges projection-state annotations onto the Finding under
// conflict retry. It re-reads from the server: a cached re-read can return
// the same stale resourceVersion on every attempt and exhaust the retry,
// failing the reconcile after the side effect it records already happened.
func (r *FindingReconciler) markProjected(ctx context.Context, fnd *v1alpha1.Finding, set map[string]string) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		ann := cur.GetAnnotations()
		if ann == nil {
			ann = map[string]string{}
		}
		changed := false
		for k, v := range set {
			if ann[k] != v {
				ann[k] = v
				changed = true
			}
		}
		if !changed {
			return nil
		}
		cur.SetAnnotations(ann)
		if err := r.Update(ctx, &cur); err != nil {
			return err
		}
		fnd.SetAnnotations(ann)
		return nil
	})
	return err
}

// projectedLabels is the trimmed human-facing label vocabulary rendered from
// the Finding.
func projectedLabels(fnd *v1alpha1.Finding) labels.Set {
	s := labels.Set{
		Source:     fnd.Spec.Source,
		Advisories: fnd.Spec.Advisories,
		Finding:    labels.State(phaseLabel(fnd.Status.Phase)),
		Severity:   labels.Level(fnd.Spec.Severity),
		Priority:   labels.Level(fnd.Status.Priority),
	}
	if inv := fnd.Status.Investigation; inv != nil {
		s.Recommendation = labels.Recommendation(inv.Recommendation)
	}
	// Enrichment attributes, first enhancer wins on a key collision (the
	// chain runs most-authoritative first, matching owner precedence).
	for _, e := range fnd.Status.Enrichments {
		for k, v := range e.Attributes {
			if _, ok := s.Context[k]; ok {
				continue
			}
			if s.Context == nil {
				s.Context = map[string]string{}
			}
			s.Context[k] = v
		}
	}
	return s
}

// phaseLabel is the kebab-case label value of a phase.
func phaseLabel(p v1alpha1.Phase) string {
	var b strings.Builder
	for i, r := range string(p) {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r - 'A' + 'a')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// approveCommand is the integration's configured approve comment.
func (r *FindingReconciler) approveCommand(ctx context.Context, fnd *v1alpha1.Finding) string {
	var integ v1alpha1.Integration
	if fnd.Spec.TrackingRef != nil {
		key := types.NamespacedName{Namespace: fnd.Namespace, Name: fnd.Spec.TrackingRef.Name}
		if err := r.Get(ctx, key, &integ); err == nil &&
			integ.Spec.GitHub != nil && integ.Spec.GitHub.Issues != nil &&
			integ.Spec.GitHub.Issues.ApproveComment != "" {
			return integ.Spec.GitHub.Issues.ApproveComment
		}
	}
	return "/approve"
}

// noticeReason explains a hand-off from the finding's state.
func noticeReason(fnd *v1alpha1.Finding) string {
	inv := fnd.Status.Investigation
	if fnd.IsSecret() {
		return secretNoticeReason(inv)
	}
	if inv != nil && inv.Recommendation == v1alpha1.RecommendationManual {
		return " (investigation recommended a manual fix)"
	}
	if fnd.Spec.Repository == nil {
		return " (no repository could be identified)"
	}
	return ""
}

// failedNoticeReason says which stage failed and with what outcome code, for
// example " (the remediation failed on attempt 2: commit_failed)". It leaves
// out the failure's message: that is agent or commit output, which the status
// page shows to those allowed to read the finding, but which the tracking
// issue, often public, should not repeat.
func failedNoticeReason(fnd *v1alpha1.Finding) string {
	f := failure.Describe(fnd)
	if f == nil {
		return ""
	}
	if s := f.Summary(); s != "" {
		return " (" + s + ")"
	}
	return ""
}

// secretNoticeReason explains a leaked secret's hand-off. Whatever the
// verdict, the first thing owed is rotation, so the notice leads with it.
func secretNoticeReason(inv *v1alpha1.InvestigationSummary) string {
	why := ""
	if inv != nil {
		switch inv.Recommendation {
		case v1alpha1.RecommendationIgnore:
			why = "the investigation judged it not a live credential, but with too little confidence to " +
				"resolve the alert on its own word. "
		case v1alpha1.RecommendationManual:
			why = "the investigation recommended a manual fix. "
		}
	}
	return ": it is a leaked secret. " + why +
		"Rotate or revoke the credential with its issuer first; removing it from the code does not " +
		"invalidate it. Then resolve the alert, or comment `/approve` for a cleanup pull request"
}

// verdictReason is the canonical write-back reason for a dismissed
// finding: the investigation's own reason, defaulting to false positive.
func verdictReason(fnd *v1alpha1.Finding) string {
	if inv := fnd.Status.Investigation; inv != nil {
		switch inv.DismissReason {
		case v1alpha1.DismissUsedInTests:
			return source.ReasonUsedInTests
		case v1alpha1.DismissWontFix:
			return source.ReasonWontFix
		}
	}
	return source.ReasonFalsePositive
}

// dismissedNotice is the tracking comment for a dismissed finding, naming
// the reason the alerts were closed with.
func dismissedNotice(fnd *v1alpha1.Finding) string {
	what := "a false positive / not exploitable"
	switch verdictReason(fnd) {
	case source.ReasonUsedInTests:
		what = "used only in tests"
	case source.ReasonWontFix:
		what = "an accepted risk (won't fix)"
	}
	alerts := "dismissed the alert(s)"
	if fnd.IsSecret() {
		what = "not a live credential: " + what
		alerts = "resolved the secret-scanning alert(s)"
	}
	return "patchy assessed this finding as " + what + " and " + alerts + "."
}

// issueURL derives the tracking item's html URL.
func issueURL(integ *v1alpha1.Integration, repo ghclient.Repo, number int) string {
	return fmt.Sprintf("https://%s/%s/%s/issues/%d", githubHost(integ), repo.Owner, repo.Name, number)
}

// parseOwnerRepo splits "owner/name".
func parseOwnerRepo(full string) (ghclient.Repo, error) {
	owner, name, ok := strings.Cut(full, "/")
	if !ok || owner == "" || name == "" {
		return ghclient.Repo{}, fmt.Errorf("malformed repository name %q", full)
	}
	return ghclient.Repo{Owner: owner, Name: name}, nil
}

// clientFor builds the tracker client: ClientFor when set (tests), else
// Creds.Client.
func (r *FindingReconciler) clientFor(
	ctx context.Context, integ *v1alpha1.Integration, repo ghclient.Repo,
) (trackerClient, error) {
	if r.ClientFor != nil {
		return r.ClientFor(ctx, integ, repo)
	}
	return r.Creds.Client(ctx, integ, repo)
}

// SetupWithManager wires the reconciler: Findings plus child watches mapped
// to the owning Finding, and the tracking-URL field index the Signals
// handler queries.
func (r *FindingReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.Finding{}, TrackingURLIndex,
		func(obj client.Object) []string {
			f := obj.(*v1alpha1.Finding)
			if f.Status.Tracking == nil || f.Status.Tracking.URL == "" {
				return nil
			}
			return []string{f.Status.Tracking.URL}
		}); err != nil {
		return fmt.Errorf("index %s: %w", TrackingURLIndex, err)
	}
	mapChild := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		name := obj.GetLabels()[v1alpha1.LabelFinding]
		if name == "" {
			return nil
		}
		return []ctrl.Request{{Namespace: obj.GetNamespace(), Name: name}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Finding{}).
		Watches(&v1alpha1.Investigation{}, mapChild).
		Watches(&v1alpha1.Remediation{}, mapChild).
		Watches(&v1alpha1.Pipeline{}, r.held.Resumed(), builder.WithPredicates(pause.Toggled)).
		WithOptions(controller.Options{MaxConcurrentReconciles: max(1, r.Concurrency)}).
		Named("finding-projection").
		Complete(r)
}

func (r *FindingReconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

func (r *FindingReconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}
