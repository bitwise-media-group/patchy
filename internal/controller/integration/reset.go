// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/ghas"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
)

// resetClient is the subset of ghclient.Client the demo reset needs; tests
// substitute a fake.
type resetClient interface {
	DeleteIssue(ctx context.Context, repo ghclient.Repo, number int) error
	Close(ctx context.Context, repo ghclient.Repo, number int) error
	OpenAlert(ctx context.Context, repo ghclient.Repo, number int) error
	ReopenSecretAlert(ctx context.Context, repo ghclient.Repo, number int) error
}

// resetPass is one pass of the demo reset's GitHub cleanup: what failed,
// by kind. Every object gets its own log line; status keeps summaries.
type resetPass struct {
	// temporary are failures a later pass may get past (a 5xx, a timeout).
	temporary []v1alpha1.ForgeErrorSummary
	// permanent are failures retrying cannot fix; the reset finishes
	// without those objects.
	permanent []v1alpha1.ForgeErrorSummary
	// limit is set when a rate limit stopped the pass early.
	limit *ghclient.RateLimitedError
	now   time.Time
}

// limited reports whether a rate limit has stopped the pass: every later
// request would be refused too, so the pass stops making them.
func (p *resetPass) limited() bool { return p.limit != nil }

// record files one object's outcome. A 404 is success: the reset converges
// on "no forge state left". A rate limit stops the pass. Anything else is
// classified and tallied as temporary or permanent.
func (r *IntegrationReconciler) record(
	ctx context.Context, p *resetPass, op string, repo ghclient.Repo, object string, err error,
) {
	if err == nil || r.forgeGone(ctx, repo, err) {
		return
	}
	if l, ok := ghclient.LimitOf(err, p.now); ok {
		p.limit = &l
		return
	}
	f := forge.Classify(err)
	r.log().LogAttrs(ctx, slog.LevelWarn, "reset could not clean up a forge object",
		slog.String("operation", op), slog.String("object", object), slog.String("reason", f.Reason),
		slog.Bool("permanent", f.Permanent), slog.String("error", err.Error()))
	list := &p.temporary
	if f.Permanent {
		list = &p.permanent
	}
	forgeerr.Tally(list, op, object, f, p.now)
}

// runReset performs one pass of the demo reset's GitHub cleanup:
// permanently delete every finding's tracking issue, and reopen the
// dismissed findings' own code- and secret-scanning alerts (patchy closed
// them on ignore verdicts). Only findings that still exist are covered; a
// demo reset happens within the finding TTL, so nothing older lingers.
// Every step is idempotent, and forge objects that are already gone count
// as cleaned up, so a retried pass simply runs the whole cleanup again. The
// caller decides from the pass whether to retry or to finish
// (finishReset). err is a cluster failure, not GitHub's.
func (r *IntegrationReconciler) runReset(ctx context.Context, namespace string, now time.Time) (*resetPass, error) {
	var findings v1alpha1.FindingList
	if err := r.List(ctx, &findings, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list findings: %w", err)
	}
	tracker, err := r.resetIntegration(ctx, namespace, issuesEnabled)
	if err != nil {
		return nil, err
	}
	scanners := map[string]*v1alpha1.Integration{}
	for sourceID, has := range map[string]capability{
		ghas.ID:        codeScanningEnabled,
		ghas.SecretsID: secretScanningEnabled,
	} {
		integ, err := r.resetIntegration(ctx, namespace, has)
		if err != nil {
			return nil, err
		}
		if integ != nil {
			scanners[sourceID] = integ
		}
	}
	p := &resetPass{now: now}
	for i := range findings.Items {
		if p.limited() {
			break
		}
		r.resetFinding(ctx, p, tracker, scanners, &findings.Items[i])
	}
	return p, nil
}

// finishReset deletes every pipeline resource once the GitHub cleanup is
// done with the Findings (they carry the issue numbers, repositories and
// alert numbers it needs).
func (r *IntegrationReconciler) finishReset(ctx context.Context, namespace string) error {
	for _, obj := range []client.Object{
		&v1alpha1.Finding{},
		&v1alpha1.Investigation{},
		&v1alpha1.Remediation{},
		&v1alpha1.Repository{},
		&v1alpha1.FindingRollup{},
	} {
		if err := r.DeleteAllOf(ctx, obj, client.InNamespace(namespace)); err != nil {
			return fmt.Errorf("delete all %T: %w", obj, err)
		}
	}
	return nil
}

// resetFinding runs the GitHub cleanup for one finding: delete its tracking
// issue (when a tracker Integration exists) and, for dismissed findings,
// reopen its GitHub alerts, each through the scanner Integration of the
// source that raised it (scanners, keyed by source id).
// Only admin-permission user tokens may delete issues. With any other
// credential the delete falls back to closing the issue, which keeps a
// replayed demo from duplicating open trackers at the cost of leaving
// closed ones behind.
func (r *IntegrationReconciler) resetFinding(
	ctx context.Context, p *resetPass, tracker *v1alpha1.Integration, scanners map[string]*v1alpha1.Integration,
	fnd *v1alpha1.Finding,
) {
	if fnd.Spec.Repository == nil {
		return
	}
	repo, err := parseOwnerRepo(fnd.Spec.Repository.Name)
	if err != nil {
		return
	}
	if tr := fnd.Status.Tracking; tracker != nil && tr != nil && tr.IssueNumber != 0 {
		op, err := r.resetIssue(ctx, tracker, repo, int(tr.IssueNumber))
		r.record(ctx, p, op, repo, fmt.Sprintf("%s#%d", repo, tr.IssueNumber), err)
	}
	if fnd.Status.Phase != v1alpha1.PhaseDismissed {
		return
	}
	// Grouped by source: a code-scanning and a secret-scanning alert can
	// share a number, and reopening one through the other's API would
	// touch the wrong alert. Alerts of any other source have nothing on
	// GitHub to reopen.
	for sourceID, alerts := range fnd.AlertsBySource() {
		if scanner := scanners[sourceID]; scanner != nil && !p.limited() {
			r.resetAlerts(ctx, p, scanner, sourceID, repo, alerts)
		}
	}
}

// resetIssue removes one finding's tracking issue from the forge, and says
// which operation the outcome belongs to: the delete, or the close it fell
// back to.
func (r *IntegrationReconciler) resetIssue(
	ctx context.Context, tracker *v1alpha1.Integration, repo ghclient.Repo, number int,
) (op string, err error) {
	c, err := r.resetClientFor(ctx, tracker, repo)
	if err != nil {
		return v1alpha1.ForgeOpDeleteIssue, err
	}
	return r.deleteOrCloseIssue(ctx, c, repo, number)
}

// resetAlerts reopens one source's alerts that a dismissed finding closed:
// code-scanning dismissals or secret-scanning resolutions. An id that is not
// a GitHub alert number is corrupt state with nothing to reopen.
func (r *IntegrationReconciler) resetAlerts(
	ctx context.Context, p *resetPass, scanner *v1alpha1.Integration, sourceID string, repo ghclient.Repo,
	alerts []v1alpha1.Alert,
) {
	c, err := r.resetClientFor(ctx, scanner, repo)
	if err != nil {
		// Without a client none of the repository's alerts can be reopened.
		for _, a := range alerts {
			r.record(ctx, p, v1alpha1.ForgeOpReopenAlert, repo, fmt.Sprintf("%s alert %s", repo, a.ID), err)
			if p.limited() {
				return
			}
		}
		return
	}
	for _, a := range alerts {
		num, err := strconv.Atoi(a.ID)
		if err != nil {
			continue
		}
		reopen := c.OpenAlert
		if sourceID == ghas.SecretsID {
			reopen = c.ReopenSecretAlert
		}
		r.record(ctx, p, v1alpha1.ForgeOpReopenAlert, repo, fmt.Sprintf("%s alert %d", repo, num), reopen(ctx, repo, num))
		if p.limited() {
			return
		}
	}
}

// forgeGone reports whether err is GitHub answering "no such thing": a 404
// for the repository, its installation, an issue, or an alert. The reset
// converges on "no forge state left", so anything already absent is success:
// the benchmark repositories a demo runs against get deleted and recreated
// between runs, and failing on their remains would strand the pipeline
// resources the reset exists to delete.
func (r *IntegrationReconciler) forgeGone(ctx context.Context, repo ghclient.Repo, err error) bool {
	if !ghclient.IsNotFound(err) {
		return false
	}
	r.log().LogAttrs(ctx, slog.LevelInfo, "reset skipping forge object that no longer exists",
		slog.String("repo", repo.String()), slog.String("error", err.Error()))
	return true
}

// deleteOrCloseIssue deletes a tracking issue, closing it instead when
// the credential cannot delete, and says which it did. Both are
// idempotent: a missing issue deletes as success and a closed issue closes
// as a no-op.
func (r *IntegrationReconciler) deleteOrCloseIssue(
	ctx context.Context, c resetClient, repo ghclient.Repo, number int,
) (op string, err error) {
	err = c.DeleteIssue(ctx, repo, number)
	if !errors.Is(err, ghclient.ErrDeleteUnauthorized) {
		return v1alpha1.ForgeOpDeleteIssue, err
	}
	r.log().LogAttrs(ctx, slog.LevelWarn, "issue delete unauthorized; closing instead",
		slog.String("repo", repo.String()), slog.Int("issue", number))
	return v1alpha1.ForgeOpCloseIssue, c.Close(ctx, repo, number)
}

// resetIntegration resolves the Integration providing a capability; a
// namespace without one yields nil (that side of the cleanup is skipped),
// any other failure an error.
func (r *IntegrationReconciler) resetIntegration(
	ctx context.Context, namespace string, has capability,
) (*v1alpha1.Integration, error) {
	integ, err := selectIntegration(ctx, r.Client, namespace, has)
	if errors.Is(err, ErrNoIntegration) {
		return nil, nil
	}
	return integ, err
}

// resetClientFor returns the forge client for the reset: ClientFor when
// set (tests), else Creds.Client.
func (r *IntegrationReconciler) resetClientFor(
	ctx context.Context, integ *v1alpha1.Integration, repo ghclient.Repo,
) (resetClient, error) {
	if r.ClientFor != nil {
		return r.ClientFor(ctx, integ, repo)
	}
	return r.Creds.Client(ctx, integ, repo)
}

// consumeReset advances a pending spec.reset by one pass, at most, and
// returns how long until the next is due (zero once the reset finished).
// status.reset records the attempts and what was left behind, written once
// per pass by the caller's status update:
//
//   - A pass held by a rate limit spends no attempt and waits for the
//     deadline.
//   - A temporary failure inside the forge retry window (counted from the
//     first pass, not per object) keeps the Findings and retries the whole
//     idempotent cleanup with backoff.
//   - Otherwise the reset finishes: every pipeline resource is deleted, the
//     receiver's dedup is dropped, status.resetAt echoes the request, and
//     whatever could not be cleaned up (permanent failures, and temporary
//     ones past the window) is reported as left over.
//
// A cluster failure is retried with the same backoff, never through the
// work queue's own unbounded one.
func (r *IntegrationReconciler) consumeReset(
	ctx context.Context, integ *v1alpha1.Integration, req *v1alpha1.ActionRequest,
) time.Duration {
	now := r.now()
	st := integ.Status.Reset
	if st == nil || !st.At.Equal(&req.At) {
		st = &v1alpha1.ResetStatus{At: req.At, StartedAt: metav1.NewTime(now)}
		integ.Status.Reset = st
	}
	if st.RetryAt != nil && st.RetryAt.After(now) {
		// Woken early (by this reconciler's own status write, say): the
		// pass is not due yet.
		return st.RetryAt.Sub(now)
	}

	pass, err := r.runReset(ctx, integ.Namespace, now)
	if err == nil && pass.limit != nil {
		st.RateLimit = &v1alpha1.RateLimitHold{
			Until: metav1.NewTime(pass.limit.Until), Reason: pass.limit.Reason, Operation: "reset the demo",
		}
		wait, _ := ghclient.RequeueAfter(pass.limit, now)
		at := metav1.NewTime(now.Add(wait))
		st.RetryAt = &at
		r.log().LogAttrs(ctx, slog.LevelInfo, "demo reset waiting for a rate limit",
			slog.String("integration", integ.Name), slog.Time("until", pass.limit.Until))
		return wait
	}
	st.Attempts++
	st.RateLimit, st.Error, st.Retrying = nil, "", nil
	inWindow := now.Sub(st.StartedAt.Time) < r.ForgeRetry.RetryWindow()
	if err == nil && len(pass.temporary) > 0 && inWindow {
		st.Retrying = pass.temporary
		return r.retryReset(ctx, integ, st, now, "a forge request failed")
	}
	if err == nil {
		err = r.finishReset(ctx, integ.Namespace)
	}
	if err != nil {
		st.Error = truncateError(err.Error())
		return r.retryReset(ctx, integ, st, now, st.Error)
	}

	left := slices.Concat(pass.permanent, pass.temporary)
	st.RetryAt, st.CompletedAt, st.LeftOver = nil, &metav1.Time{Time: now}, left
	r.dropDedup()
	integ.Status.ResetAt = &req.At
	r.log().LogAttrs(ctx, slog.LevelInfo, "demo reset applied",
		slog.String("integration", integ.Name), slog.String("by", req.By),
		slog.Int("attempts", int(st.Attempts)), slog.Int("left_over", int(v1alpha1.ForgeErrorCount(left))))
	if r.Events != nil {
		for _, s := range left {
			r.Events.Eventf(integ, nil, corev1.EventTypeWarning, v1alpha1.ReasonForgeError, "Reset",
				"left %d objects behind: could not %s (%s): %s %s", s.Count, s.Operation, s.Reason, s.Message, s.Hint)
		}
	}
	return 0
}

// retryReset schedules the next pass with the forge backoff.
func (r *IntegrationReconciler) retryReset(
	ctx context.Context, integ *v1alpha1.Integration, st *v1alpha1.ResetStatus, now time.Time, why string,
) time.Duration {
	wait := forgeerr.Backoff(st.Attempts)
	at := metav1.NewTime(now.Add(wait))
	st.RetryAt = &at
	r.log().LogAttrs(ctx, slog.LevelWarn, "demo reset incomplete; retrying",
		slog.String("integration", integ.Name), slog.Int("attempt", int(st.Attempts)),
		slog.Duration("retry_after", wait), slog.String("why", why))
	return wait
}

// truncateError bounds a cluster error to ResetStatus.Error's limit.
func truncateError(s string) string {
	const limit = 1024
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit-len("…")], "") + "…"
}
