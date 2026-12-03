// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package forgeerr

import (
	"fmt"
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

func (p Policy) window() time.Duration {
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
	timedOut := now.Sub(e.FirstFailedAt.Time) >= p.window()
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
	if e == nil || e.RetryAt == nil {
		return 0, false
	}
	d := e.RetryAt.Sub(now)
	return d, d > 0
}

// Hint is what an operator should change before retrying operation after a
// failure of the given reason. exhausted marks a temporary failure whose
// retry window has closed.
func Hint(reason, operation string, exhausted bool) string {
	switch reason {
	case v1alpha1.ForgeReasonUnauthorized:
		return "The forge rejected patchy's credential. Check the Forge's App key or token " +
			"(it may have been revoked or have expired), then retry."
	case v1alpha1.ForgeReasonForbidden:
		return fmt.Sprintf("The forge did not allow patchy to %s. Grant the App the permission it "+
			"needs (contents: write to push, pull requests: write to open a pull request, "+
			"issues: write for tracking issues), then retry.", operation)
	case v1alpha1.ForgeReasonNotInstalled:
		return "The forge App is not installed on this repository. Install it, or add the " +
			"repository to the installation, then retry."
	case v1alpha1.ForgeReasonNotFound:
		return "The forge could not find the repository or what the request refers to. Check " +
			"that it still exists and that patchy's App can see it, then retry."
	case v1alpha1.ForgeReasonGone:
		return "The forge reports this was deleted or the feature is turned off (issues " +
			"disabled on the repository, say). Turn it back on, then retry."
	case v1alpha1.ForgeReasonArchived:
		return "The repository is archived and read-only. Unarchive it, then retry, or close " +
			"the tracking issue to hand the finding off."
	case v1alpha1.ForgeReasonRuleViolation:
		return "A repository ruleset or branch protection rejected the change. Let the patchy " +
			"App bypass it, or exempt patchy/** branches, then retry."
	case v1alpha1.ForgeReasonInvalid:
		return "The forge rejected the request. Its message says why; fix the cause, then retry."
	}
	if exhausted {
		return fmt.Sprintf("Patchy kept failing to %s for the whole retry window. Check the "+
			"forge's status and patchy's network path to it (proxy, egress), then retry.", operation)
	}
	return "The forge or the network path to it failed; patchy retries with backoff."
}

// truncate bounds s to limit bytes, marking the cut.
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const mark = "…"
	return strings.ToValidUTF8(s[:limit-len(mark)], "") + mark
}
