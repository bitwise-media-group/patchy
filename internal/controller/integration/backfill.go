// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/ghas"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/pause"
	"github.com/bitwise-media-group/patchy/pkg/source"
)

// Backfill request timing.
const (
	// DefaultBackfillTTL is how long a finished (or never-decided) request
	// is kept. The status page's backfill cooldown reads finished requests,
	// so the TTL must outlast the cooldown.
	DefaultBackfillTTL = 7 * 24 * time.Hour
	// maxBackfillAttempts bounds the retries of a walk that keeps failing
	// (credentials, the API) before the request fails for good.
	maxBackfillAttempts = 5
	// backfillRetryBase and backfillRetryCap pace the retries: 1m, 2m, 4m,
	// … up to 30m.
	backfillRetryBase = time.Minute
	backfillRetryCap  = 30 * time.Minute
	// backfillWaitRetry paces the re-check of a request held by its
	// Integration (suspended, or its credential not Ready).
	backfillWaitRetry = 5 * time.Minute
	// recoveryTTL bounds how long a finished recovery request is kept.
	recoveryTTL = 24 * time.Hour
)

// BackfillReconciler walks BackfillRequests: one bounded list-alerts walk
// per request, through the named Integration's credential, ingesting every
// listed alert (ingestion is idempotent: an alert a live finding already
// tracks changes nothing). It is the single writer of BackfillRequest
// status, and deletes finished requests once their TTL has passed. The
// work queue runs one reconcile at a time, so walks never overlap.
type BackfillReconciler struct {
	client.Client
	// Creds builds the GitHub listers.
	Creds *Creds
	// Ingest folds the listed alerts into Findings.
	Ingest *Ingestor
	// TTL is how long a finished request is kept; <= 0 means
	// DefaultBackfillTTL.
	TTL time.Duration
	// Log receives reconcile diagnostics; nil discards.
	Log *slog.Logger
	// Now tells time; nil means time.Now (tests override).
	Now func() time.Time
	// Events records a Warning per kind of repository the walk skipped;
	// nil records none.
	Events events.EventRecorder
	// ListerFor overrides backfill-lister construction in tests; nil means
	// the ghas lister built from the Integration's credential. ok=false
	// reports a provider with no listing capability. onRepoError is the
	// walk's skip decision for one repository's failed listing.
	ListerFor func(
		ctx context.Context, integ *v1alpha1.Integration, onRepoError ghclient.RepoErrorFunc,
	) (lister source.Lister, ok bool, err error)

	// held are the requests waiting for the pipeline to resume.
	held pause.Held
}

// SetupWithManager wires the reconciler. Integration changes wake the
// requests they hold: one filed before its Integration's first credential
// check, or while it was suspended, runs as soon as the Integration is
// Ready rather than at the next hold retry.
func (r *BackfillReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.BackfillRequest{}).
		Watches(&v1alpha1.Integration{}, handler.EnqueueRequestsFromMapFunc(r.requestsFor)).
		Watches(&v1alpha1.Pipeline{}, r.held.Resumed(), builder.WithPredicates(pause.Toggled)).
		Named("backfillrequest").
		Complete(r)
}

// requestsFor maps an Integration onto its unfinished BackfillRequests.
func (r *BackfillReconciler) requestsFor(ctx context.Context, obj client.Object) []reconcile.Request {
	var list v1alpha1.BackfillRequestList
	if err := r.List(ctx, &list, client.InNamespace(obj.GetNamespace())); err != nil {
		r.log().LogAttrs(ctx, slog.LevelWarn, "list backfill requests for integration",
			slog.String("integration", obj.GetName()), slog.Any("error", err))
		return nil
	}
	var out []reconcile.Request
	for i := range list.Items {
		b := &list.Items[i]
		if b.Spec.IntegrationRef.Name == obj.GetName() && !b.Status.Phase.Terminal() {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(b)})
		}
	}
	return out
}

func (r *BackfillReconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

func (r *BackfillReconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *BackfillReconciler) ttl() time.Duration {
	if r.TTL <= 0 {
		return DefaultBackfillTTL
	}
	return r.TTL
}

// ttlFor is how long a finished request is kept: the TTL, but at most
// recoveryTTL for a recovery request. Those are patchy's own, no cooldown
// reads them, and a repository whose alerts keep failing to fetch files one
// per recovery cooldown, so they must not pile up for a week.
func (r *BackfillReconciler) ttlFor(b *v1alpha1.BackfillRequest) time.Duration {
	if b.Spec.Via == v1alpha1.BackfillViaRecovery {
		return min(r.ttl(), recoveryTTL)
	}
	return r.ttl()
}

// Reconcile advances one BackfillRequest.
func (r *BackfillReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var bfr v1alpha1.BackfillRequest
	if err := r.Get(ctx, req.NamespacedName, &bfr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !bfr.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	now := r.now()
	st := &bfr.Status

	if st.Phase.Terminal() {
		return r.expire(ctx, &bfr, st.CompletedAt.Time, now)
	}

	// A request filed without a grant waits for an operator's decision.
	if res, err, waiting := r.awaitDecision(ctx, &bfr, now); waiting {
		return res, err
	}
	// A suspended pipeline holds the walk the same way, and the resume
	// wakes it rather than the hold's poll.
	if suspended, err := pause.Suspended(ctx, r.Client, bfr.Namespace); err != nil {
		return ctrl.Result{}, err
	} else if suspended {
		r.held.Hold(req.NamespacedName)
		return r.hold(ctx, &bfr, msgPipelineSuspended)
	}

	var integ v1alpha1.Integration
	key := types.NamespacedName{Namespace: bfr.Namespace, Name: bfr.Spec.IntegrationRef.Name}
	if err := r.Get(ctx, key, &integ); err != nil {
		if !kerrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return r.fail(ctx, &bfr, now, fmt.Sprintf("integration %s not found", key.Name))
	}
	// A suspended Integration, or one whose credential is not Ready, holds
	// the request without spending an attempt.
	if integ.Spec.Suspend {
		return r.hold(ctx, &bfr, "integration "+integ.Name+" is suspended")
	}
	if ready := meta.FindStatusCondition(integ.Status.Conditions, v1alpha1.ConditionReady); ready == nil ||
		ready.Status != metav1.ConditionTrue {
		msg := "integration " + integ.Name + " is not ready"
		if ready != nil && ready.Message != "" {
			msg += ": " + ready.Message
		}
		return r.hold(ctx, &bfr, msg)
	}

	st.Attempts++
	st.LastAttemptAt = &metav1.Time{Time: now}
	out, ran := r.runBackfill(ctx, &integ, bfr.Spec.Repositories, now)
	st.Listed, st.Ingested, st.Truncated, st.Error = out.Listed, out.Ingested, out.Truncated, out.Error
	st.Skipped, st.SkippedRepositories = out.Skipped, int32(len(out.skippedRepos)) //nolint:gosec // bounded by the estate
	st.RateLimit = nil
	r.skipEvents(&bfr, out.Skipped)
	switch {
	case out.limit != nil:
		// A rate limit is a known wait, not a failure: hold until it lifts
		// without spending an attempt. The rerun ingests idempotently.
		st.Attempts--
		st.Phase = v1alpha1.BackfillPending
		st.RateLimit = &v1alpha1.RateLimitHold{
			Until: metav1.NewTime(out.limit.Until), Reason: out.limit.Reason, Operation: v1alpha1.ForgeOpListAlerts,
		}
		wait, _ := ghclient.RequeueAfter(out.limit, now)
		r.log().LogAttrs(ctx, slog.LevelInfo, "backfill walk waiting for a rate limit",
			slog.String("request", bfr.Name), slog.String("reason", out.limit.Reason),
			slog.Time("until", out.limit.Until))
		return r.writeStatus(ctx, &bfr, ctrl.Result{RequeueAfter: wait})
	case ran && listedNothing(bfr.Spec.Repositories, out):
		st.Error = "could not list the alerts of any repository the request names"
		return r.fail(ctx, &bfr, now, st.Error)
	case ran:
		st.Phase, st.CompletedAt = v1alpha1.BackfillComplete, &metav1.Time{Time: now}
		r.log().LogAttrs(ctx, slog.LevelInfo, "backfill request walked",
			slog.String("request", bfr.Name), slog.String("integration", integ.Name),
			slog.Int("listed", int(st.Listed)), slog.Int("ingested", int(st.Ingested)),
			slog.Int("skipped", int(st.SkippedRepositories)), slog.Bool("truncated", st.Truncated))
		return r.writeStatus(ctx, &bfr, ctrl.Result{RequeueAfter: r.ttlFor(&bfr)})
	case out.Final || st.Attempts >= maxBackfillAttempts:
		return r.fail(ctx, &bfr, now, st.Error)
	}
	st.Phase = v1alpha1.BackfillPending
	r.log().LogAttrs(ctx, slog.LevelWarn, "backfill walk failed; retrying",
		slog.String("request", bfr.Name), slog.Int("attempt", int(st.Attempts)), slog.String("error", st.Error))
	return r.writeStatus(ctx, &bfr, ctrl.Result{RequeueAfter: backfillBackoff(st.Attempts)})
}

// listedNothing reports a walk that could list none of what the request
// names: every entry is an exact repository, and the walk skipped each one.
// A walk over prefixes or the whole scope that skipped some repositories
// still completes, with the skips reported.
func listedNothing(repos []string, out backfillOutcome) bool {
	if len(repos) == 0 || out.Listed > 0 || len(out.skippedRepos) == 0 {
		return false
	}
	for _, entry := range repos {
		owner, name, ok := strings.Cut(entry, "/")
		if !ok || owner == "" || name == "" {
			return false
		}
		if !out.skippedRepos[strings.ToLower(entry)] {
			return false
		}
	}
	return true
}

// skipEvents records one Warning per kind of skip (the recorder merges
// repeats), so `kubectl describe backfillrequest` says why.
func (r *BackfillReconciler) skipEvents(bfr *v1alpha1.BackfillRequest, skipped []v1alpha1.ForgeErrorSummary) {
	if r.Events == nil {
		return
	}
	for _, s := range skipped {
		r.Events.Eventf(bfr, nil, corev1.EventTypeWarning, v1alpha1.ReasonForgeError, "Backfill",
			"skipped %d repositories: could not %s (%s): %s %s", s.Count, s.Operation, s.Reason, s.Message, s.Hint)
	}
}

// awaitDecision holds a requested backfill until an operator decides it,
// and settles a denied one. waiting is false when the request may run.
func (r *BackfillReconciler) awaitDecision(
	ctx context.Context, bfr *v1alpha1.BackfillRequest, now time.Time,
) (res ctrl.Result, err error, waiting bool) { //nolint:revive // the flag reads last
	st := &bfr.Status
	if bfr.Spec.Via != v1alpha1.BackfillViaRequested {
		return ctrl.Result{}, nil, false
	}
	switch d := bfr.Spec.Decision; {
	case d == nil:
		if st.Phase != v1alpha1.BackfillAwaitingApproval {
			st.Phase = v1alpha1.BackfillAwaitingApproval
			res, err = r.writeStatus(ctx, bfr, ctrl.Result{})
			return res, err, true
		}
		// Undecided requests expire on the same TTL, from creation.
		res, err = r.expire(ctx, bfr, bfr.CreationTimestamp.Time, now)
		return res, err, true
	case d.Verdict == v1alpha1.BackfillDeniedVerdict:
		st.Phase, st.CompletedAt, st.Error = v1alpha1.BackfillDenied, &metav1.Time{Time: now}, d.Reason
		r.log().LogAttrs(ctx, slog.LevelInfo, "backfill request denied",
			slog.String("request", bfr.Name), slog.String("by", d.By))
		res, err = r.writeStatus(ctx, bfr, ctrl.Result{RequeueAfter: r.ttlFor(bfr)})
		return res, err, true
	}
	return ctrl.Result{}, nil, false
}

// backfillBackoff is the wait before retry n+1.
func backfillBackoff(attempts int32) time.Duration {
	d := backfillRetryBase
	for i := int32(1); i < attempts && d < backfillRetryCap; i++ {
		d *= 2
	}
	return min(d, backfillRetryCap)
}

// msgPipelineSuspended is a held request's status.error while the whole
// pipeline is suspended.
const msgPipelineSuspended = "patchy is suspended"

// hold parks a request its Integration cannot run yet.
func (r *BackfillReconciler) hold(ctx context.Context, bfr *v1alpha1.BackfillRequest, msg string) (ctrl.Result, error) {
	if bfr.Status.Phase == v1alpha1.BackfillPending && bfr.Status.Error == msg {
		return ctrl.Result{RequeueAfter: backfillWaitRetry}, nil
	}
	bfr.Status.Phase, bfr.Status.Error = v1alpha1.BackfillPending, msg
	return r.writeStatus(ctx, bfr, ctrl.Result{RequeueAfter: backfillWaitRetry})
}

// fail settles a request that will never run.
func (r *BackfillReconciler) fail(
	ctx context.Context, bfr *v1alpha1.BackfillRequest, now time.Time, msg string,
) (ctrl.Result, error) {
	bfr.Status.Phase, bfr.Status.CompletedAt, bfr.Status.Error = v1alpha1.BackfillFailed, &metav1.Time{Time: now}, msg
	r.log().LogAttrs(ctx, slog.LevelWarn, "backfill request failed",
		slog.String("request", bfr.Name), slog.String("error", msg))
	return r.writeStatus(ctx, bfr, ctrl.Result{RequeueAfter: r.ttlFor(bfr)})
}

// expire deletes a request whose TTL, counted from since, has passed, and
// otherwise requeues for that moment.
func (r *BackfillReconciler) expire(
	ctx context.Context, bfr *v1alpha1.BackfillRequest, since, now time.Time,
) (ctrl.Result, error) {
	if left := since.Add(r.ttlFor(bfr)).Sub(now); left > 0 {
		return ctrl.Result{RequeueAfter: left}, nil
	}
	if err := r.Delete(ctx, bfr); err != nil && !kerrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *BackfillReconciler) writeStatus(
	ctx context.Context, bfr *v1alpha1.BackfillRequest, res ctrl.Result,
) (ctrl.Result, error) {
	if err := r.Status().Update(ctx, bfr); err != nil {
		if kerrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	return res, nil
}

// backfillOutcome is one walk's result.
type backfillOutcome struct {
	Listed, Ingested int32
	Truncated        bool
	Error            string
	// Final marks a failure no retry can cure (the provider cannot list,
	// the forge refused the credential).
	Final bool
	// Skipped summarizes the repositories the walk skipped.
	Skipped []v1alpha1.ForgeErrorSummary
	// skippedRepos are their names, lower-cased.
	skippedRepos map[string]bool
	// limit is set when a rate limit ended the walk.
	limit *ghclient.RateLimitedError
}

// skip is the walk's decision for one repository whose listing failed
// (ghclient.RepoErrorFunc): a failure retrying cannot fix (the App lacks
// the permission, the repository is gone) is skipped and tallied, so one
// repository never blocks the rest; a temporary one ends the walk, which
// the reconciler retries whole. Rate limits never reach it.
func (out *backfillOutcome) skip(
	ctx context.Context, log *slog.Logger, integ string, now time.Time,
) ghclient.RepoErrorFunc {
	return func(repo ghclient.Repo, err error) bool {
		f := forge.Classify(err)
		if !f.Permanent {
			return false
		}
		name := repo.String()
		log.LogAttrs(ctx, slog.LevelWarn, "backfill skipping a repository it cannot list",
			slog.String("integration", integ), slog.String("repository", name),
			slog.String("reason", f.Reason), slog.String("error", err.Error()))
		key := strings.ToLower(name)
		if out.skippedRepos == nil {
			out.skippedRepos = map[string]bool{}
		}
		// Code and secret scanning each list a repository once; count it
		// once.
		if !out.skippedRepos[key] {
			out.skippedRepos[key] = true
			forgeerr.Tally(&out.Skipped, v1alpha1.ForgeOpListAlerts, name, f, now)
		}
		return true
	}
}

// failed records a walk that ended with err: a rate limit to wait out, or
// a failure that is final when the forge classifies it permanent.
func (out *backfillOutcome) failed(err error, now time.Time) {
	out.Error = err.Error()
	if l, limited := ghclient.LimitOf(err, now); limited {
		out.limit = &l
		return
	}
	out.Final = forge.Classify(err).Permanent
}

// runBackfill performs one bounded list-alerts walk over repos (empty means
// the credential's full scope). One stuck alert never starves the rest; the
// last ingest error is reported. A repository the forge refuses to list is
// skipped (out.Skipped) and the walk carries on. ran is false when the walk
// itself failed (credentials, a fixable filter, the API, a rate limit),
// which the caller retries or waits out.
func (r *BackfillReconciler) runBackfill(
	ctx context.Context, integ *v1alpha1.Integration, repos []string, now time.Time,
) (out backfillOutcome, ran bool) {
	lister, ok, err := r.listerFor(ctx, integ, out.skip(ctx, r.log(), integ.Name, now))
	if err != nil {
		out.failed(err, now)
		return out, false
	}
	if !ok {
		// No amount of retrying teaches a provider to list its findings.
		out.Error, out.Final = fmt.Sprintf("provider %s does not support backfill", integ.Spec.Provider), true
		return out, false
	}

	var lastErr error
	complete, err := lister.List(ctx, repos, func(f source.Finding) bool {
		out.Listed++
		if err := r.Ingest.Ingest(ctx, integ, f); err != nil {
			lastErr = err
			r.log().LogAttrs(ctx, slog.LevelWarn, "backfill ingest failed",
				slog.String("integration", integ.Name),
				slog.String("repository", f.Repo.String()),
				slog.Any("error", err))
			return true
		}
		out.Ingested++
		return true
	})
	if err != nil {
		out.failed(err, now)
		return out, false
	}
	out.Truncated = !complete
	if !complete {
		r.log().LogAttrs(ctx, slog.LevelWarn, "backfill truncated at the page budget",
			slog.String("integration", integ.Name),
			slog.Int("listed", int(out.Listed)))
	}
	if lastErr != nil {
		out.Error = lastErr.Error()
	}
	return out, true
}

// listerFor resolves the backfill lister for the Integration: the ListerFor
// hook when set (tests), else a lister over every GitHub capability the
// Integration enables (code scanning, secret scanning, or both), built from
// the credential (the App installation fan-out, or the exact-repository PAT
// walk). ok is false when the provider has no listing capability at all.
func (r *BackfillReconciler) listerFor(
	ctx context.Context, integ *v1alpha1.Integration, onRepoError ghclient.RepoErrorFunc,
) (lister source.Lister, ok bool, err error) {
	if r.ListerFor != nil {
		return r.ListerFor(ctx, integ, onRepoError)
	}
	if integ.Spec.Provider != v1alpha1.IntegrationProviderGitHub {
		return nil, false, nil
	}
	code, secrets := codeScanningEnabled(integ), secretScanningEnabled(integ)
	if !code && !secrets {
		return nil, true, errors.New("backfill needs spec.github.codeScanningAlerts or " +
			"spec.github.secretScanningAlerts enabled; there is no source to ingest into")
	}
	app, isApp, err := r.Creds.App(ctx, integ)
	if err != nil {
		return nil, true, err
	}
	var c *ghclient.Client
	if !isApp {
		// A PAT client is repository-independent; the enumerators require
		// the request to name exact repositories, since a PAT cannot
		// discover any.
		if c, err = r.Creds.Client(ctx, integ, ghclient.Repo{}); err != nil {
			return nil, true, err
		}
	}
	var listers multiLister
	if code {
		if isApp {
			listers = append(listers, ghas.NewLister(&ghclient.AppAlertEnumerator{App: app, OnRepoError: onRepoError}))
		} else {
			listers = append(listers, ghas.NewLister(&ghclient.PATAlertEnumerator{Client: c, OnRepoError: onRepoError}))
		}
	}
	if secrets {
		if isApp {
			listers = append(listers, ghas.NewSecretsLister(
				&ghclient.AppSecretAlertEnumerator{App: app, OnRepoError: onRepoError}))
		} else {
			listers = append(listers, ghas.NewSecretsLister(
				&ghclient.PATSecretAlertEnumerator{Client: c, OnRepoError: onRepoError}))
		}
	}
	return listers, true, nil
}

// multiLister walks several sources' listings in turn as one backfill. It
// is complete only when every listing is; a stopped yield ends the whole
// walk, as it would a single listing.
type multiLister []source.Lister

// List implements source.Lister.
func (m multiLister) List(
	ctx context.Context, repos []string, yield func(source.Finding) bool,
) (complete bool, err error) {
	complete = true
	for _, l := range m {
		stopped := false
		c, err := l.List(ctx, repos, func(f source.Finding) bool {
			if !yield(f) {
				stopped = true
				return false
			}
			return true
		})
		if err != nil {
			return false, err
		}
		if stopped {
			return false, nil
		}
		complete = complete && c
	}
	return complete, nil
}
