// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package forgeerr

import (
	"fmt"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// Failure is one classified forge error.
type Failure struct {
	// Reason is a v1alpha1.ForgeReason* constant.
	Reason string
	// Permanent marks a failure retrying cannot fix by itself.
	Permanent bool
	// Message is the forge's explanation, with its detail.
	Message string
}

// Retry policy defaults.
const (
	// DefaultWindow is how long a temporary failure is retried before the
	// operation stalls for a human retry.
	DefaultWindow = time.Hour
	// minBackoff is the wait after the first failure; each further failure
	// doubles it, up to maxBackoff.
	minBackoff = 30 * time.Second
	maxBackoff = 10 * time.Minute
)

// WindowFlag and WindowUsage define the --forge-retry-window flag every
// controller that calls the forge registers.
const (
	WindowFlag  = "forge-retry-window"
	WindowUsage = "how long a forge request failing for a temporary reason (a 5xx, a timeout) " +
		"is retried with backoff before it waits for a human retry; permanent failures " +
		"(a ruleset, a missing permission, an archived repository) wait at once"
)

// maxMessage and maxHint bound the recorded text to the CRD's limits.
const (
	maxMessage = 2048
	maxHint    = 1024
)

// Policy decides when a failing forge operation is tried again, and when
// it stops.
type Policy struct {
	// Window bounds how long a temporary failure is retried, from its first
	// failure. Zero means DefaultWindow.
	Window time.Duration
}

// RetryWindow is how long a temporary failure is retried: Window, or
// DefaultWindow when it is unset.
func (p Policy) RetryWindow() time.Duration {
	if p.Window <= 0 {
		return DefaultWindow
	}
	return p.Window
}

// Record folds one more failure of operation into prev (the operation's
// current record, or nil) and returns the record to write. A failure of a
// different operation, or one after a stall a human has since cleared,
// starts a new run of attempts. The result has RetryAt set while the
// controller should try again by itself, and StalledAt set once it should
// not.
func (p Policy) Record(prev *v1alpha1.ForgeError, operation string, f Failure, now time.Time) v1alpha1.ForgeError {
	return p.RecordPaused(prev, operation, f, now, nil)
}

// RecordPaused is Record for a namespace whose Pipeline may have been
// suspended: the retry window leaves out the time patchy spent suspended
// since the first failure, so a long pause does not stall an operation
// that was still being retried when it began. A nil pipeline was never
// suspended.
func (p Policy) RecordPaused(
	prev *v1alpha1.ForgeError, operation string, f Failure, now time.Time, pipeline *v1alpha1.Pipeline,
) v1alpha1.ForgeError {
	t := metav1.NewTime(now)
	e := v1alpha1.ForgeError{
		Operation:     operation,
		Reason:        f.Reason,
		Message:       truncate(f.Message, maxMessage),
		Permanent:     f.Permanent,
		Attempts:      1,
		FirstFailedAt: t,
		LastFailedAt:  t,
	}
	if e.Reason == "" {
		e.Reason = v1alpha1.ForgeReasonUnavailable
	}
	if prev != nil && prev.Operation == operation && !prev.Stalled() {
		e.Attempts = prev.Attempts + 1
		e.FirstFailedAt = prev.FirstFailedAt
	}
	elapsed := now.Sub(e.FirstFailedAt.Time) - pipeline.PausedBetween(e.FirstFailedAt.Time, now)
	timedOut := elapsed >= p.RetryWindow()
	if f.Permanent || timedOut {
		e.StalledAt = &t
	} else {
		at := metav1.NewTime(now.Add(Backoff(e.Attempts)))
		e.RetryAt = &at
	}
	e.Hint = truncate(Hint(e.Reason, operation, timedOut && !f.Permanent), maxHint)
	return e
}

// Backoff is the wait after the given number of consecutive failures:
// 30s, doubling, at most 10m.
func Backoff(attempts int32) time.Duration {
	d := minBackoff
	for i := int32(1); i < attempts && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

// Wait reports how long until e's next automatic attempt is due. ok is
// false when there is nothing to wait for: no record, or one already due.
// A stalled record never comes due by itself; callers check Stalled first.
func Wait(e *v1alpha1.ForgeError, now time.Time) (time.Duration, bool) {
	return WaitPaused(e, now, nil)
}

// WaitPaused is Wait for a namespace whose Pipeline may have been
// suspended: the backoff resumes where it stood rather than counting the
// suspended time, so the operations that were backing off when patchy was
// suspended do not all come due together on the resume.
func WaitPaused(e *v1alpha1.ForgeError, now time.Time, pipeline *v1alpha1.Pipeline) (time.Duration, bool) {
	if e == nil || e.RetryAt == nil {
		return 0, false
	}
	d := e.RetryAt.Sub(now) + pipeline.PausedBetween(e.LastFailedAt.Time, now)
	return d, d > 0
}

// Hint is what an operator should change before retrying operation after a
// failure of the given reason. exhausted marks a temporary failure whose
// retry window has closed. The wording follows the operation: what
// permission it needs, and how a person tries it again (a Retry on the
// finding, a new backfill, or cleaning up by hand after a demo reset).
func Hint(reason, operation string, exhausted bool) string {
	then := retryClause(operation)
	switch reason {
	case v1alpha1.ForgeReasonUnauthorized:
		return "The forge rejected patchy's credential. Check the Forge's App key or token " +
			"(it may have been revoked or have expired), " + then
	case v1alpha1.ForgeReasonForbidden:
		return fmt.Sprintf("The forge did not allow patchy to %s. Grant the App %s, %s",
			operation, permissionFor(operation), then)
	case v1alpha1.ForgeReasonNotInstalled:
		return "The forge App is not installed on this repository. Install it, or add the " +
			"repository to the installation, " + then
	case v1alpha1.ForgeReasonNotFound:
		return "The forge could not find the repository or what the request refers to. Check " +
			"that it still exists and that patchy's App can see it, " + then
	case v1alpha1.ForgeReasonGone:
		example := "issues disabled on the repository"
		if alertOperation(operation) {
			example = "code or secret scanning turned off on the repository"
		}
		return "The forge reports this was deleted or the feature is turned off (" + example +
			", say). Turn it back on, " + then
	case v1alpha1.ForgeReasonArchived:
		if findingOperation(operation) {
			return "The repository is archived and read-only. Unarchive it, then retry, or close " +
				"the tracking issue to hand the finding off."
		}
		return "The repository is archived and read-only. Unarchive it, " + then
	case v1alpha1.ForgeReasonRuleViolation:
		return "A repository ruleset or branch protection rejected the change. Let the patchy " +
			"App bypass it, or exempt patchy/** branches, " + then
	case v1alpha1.ForgeReasonInvalid:
		return "The forge rejected the request. Its message says why; fix the cause, " + then
	}
	if exhausted {
		return fmt.Sprintf("Patchy kept failing to %s for the whole retry window. Check the "+
			"forge's status and patchy's network path to it (proxy, egress), %s", operation, then)
	}
	return "The forge or the network path to it failed; patchy retries with backoff."
}

// findingOperation reports whether operation is one a Finding records,
// which a Retry on the finding resumes.
func findingOperation(operation string) bool {
	switch operation {
	case v1alpha1.ForgeOpFetchAlert, v1alpha1.ForgeOpListAlerts,
		v1alpha1.ForgeOpDeleteIssue, v1alpha1.ForgeOpCloseIssue, v1alpha1.ForgeOpReopenAlert:
		return false
	}
	return true
}

// alertOperation reports whether operation reads or writes scanner alerts.
func alertOperation(operation string) bool {
	switch operation {
	case v1alpha1.ForgeOpFetchAlert, v1alpha1.ForgeOpListAlerts, v1alpha1.ForgeOpReopenAlert,
		v1alpha1.ForgeOpResolveAlerts:
		return true
	}
	return false
}

// retryClause says how a person tries operation again once the cause is
// fixed, as the end of a sentence.
func retryClause(operation string) string {
	switch operation {
	case v1alpha1.ForgeOpListAlerts:
		return "then request the backfill again."
	case v1alpha1.ForgeOpFetchAlert:
		return "then backfill the repository to pick the alert up."
	case v1alpha1.ForgeOpDeleteIssue, v1alpha1.ForgeOpCloseIssue, v1alpha1.ForgeOpReopenAlert:
		return "then finish the cleanup by hand: the reset already removed patchy's own records, " +
			"so another reset cannot find it."
	}
	return "then retry."
}

// permissionFor names the App permission operation needs.
func permissionFor(operation string) string {
	switch operation {
	case v1alpha1.ForgeOpFetchAlert, v1alpha1.ForgeOpListAlerts:
		return "read access to the alerts (security events: read for code scanning, secret " +
			"scanning alerts: read for secret scanning)"
	case v1alpha1.ForgeOpReopenAlert, v1alpha1.ForgeOpResolveAlerts:
		return "write access to the alerts (security events: write for code scanning, secret " +
			"scanning alerts: write for secret scanning)"
	case v1alpha1.ForgeOpDeleteIssue:
		return "issues: write (only an admin's user token may delete an issue; patchy closes it " +
			"otherwise)"
	case v1alpha1.ForgeOpCloseIssue, v1alpha1.ForgeOpOpenIssue, v1alpha1.ForgeOpUpdateIssue:
		return "issues: write"
	}
	return "the permission it needs (contents: write to push, pull requests: write to open a " +
		"pull request, issues: write for tracking issues)"
}

// Summary bounds, matching the CRD's limits on ForgeErrorSummary.
const (
	maxSummaryMessage = 512
	maxSample         = 256
)

// Tally folds one more failed object into list, the summary of an
// operation's failures by reason (v1alpha1.ForgeErrorSummary): it adds to
// the entry for (operation, reason), or starts one. The list stays bounded
// however many objects fail: an entry keeps a count, the first message and
// at most MaxForgeErrorSamples distinct object names, and a list holds at
// most MaxForgeErrorSummaries entries (a failure of a new kind past that is
// left out; the caller's log line still names it). A tallied failure is one
// patchy will not retry, so a temporary one gets the exhausted hint.
func Tally(list *[]v1alpha1.ForgeErrorSummary, operation, object string, f Failure, now time.Time) {
	reason := f.Reason
	if reason == "" {
		reason = v1alpha1.ForgeReasonUnavailable
	}
	t := metav1.NewTime(now)
	object = truncate(object, maxSample)
	for i := range *list {
		s := &(*list)[i]
		if s.Operation != operation || s.Reason != reason {
			continue
		}
		s.Count++
		s.LastFailedAt = t
		if len(s.Samples) < v1alpha1.MaxForgeErrorSamples && object != "" && !slices.Contains(s.Samples, object) {
			s.Samples = append(s.Samples, object)
		}
		return
	}
	if len(*list) >= v1alpha1.MaxForgeErrorSummaries {
		return
	}
	s := v1alpha1.ForgeErrorSummary{
		Operation: operation, Reason: reason, Permanent: f.Permanent,
		Hint:  truncate(Hint(reason, operation, !f.Permanent), maxHint),
		Count: 1, FirstFailedAt: t, LastFailedAt: t,
		Message: truncate(f.Message, maxSummaryMessage),
	}
	if object != "" {
		s.Samples = []string{object}
	}
	*list = append(*list, s)
}

// truncate bounds s to limit bytes, marking the cut.
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const mark = "…"
	return strings.ToValidUTF8(s[:limit-len(mark)], "") + mark
}
