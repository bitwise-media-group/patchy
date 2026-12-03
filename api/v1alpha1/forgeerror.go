// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

import (
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Forge error reasons: what kind of failure the forge reported, in terms
// that hold for any forge. Permanent reasons stall the operation at once;
// Unavailable is retried with backoff until the retry window closes.
const (
	// ForgeReasonUnauthorized: the forge rejected patchy's credential (a
	// revoked or expired key or token).
	ForgeReasonUnauthorized = "Unauthorized"
	// ForgeReasonForbidden: the credential is valid but lacks a permission
	// the operation needs.
	ForgeReasonForbidden = "Forbidden"
	// ForgeReasonNotInstalled: the forge App is not installed on the
	// repository (or the installation does not include it).
	ForgeReasonNotInstalled = "NotInstalled"
	// ForgeReasonNotFound: the repository, branch or object does not exist,
	// or patchy cannot see it.
	ForgeReasonNotFound = "NotFound"
	// ForgeReasonGone: the object was deleted or the feature is turned off
	// (issues disabled on the repository, say).
	ForgeReasonGone = "Gone"
	// ForgeReasonArchived: the repository is archived, so read-only.
	ForgeReasonArchived = "Archived"
	// ForgeReasonRuleViolation: a repository ruleset or branch protection
	// rejected the change.
	ForgeReasonRuleViolation = "RuleViolation"
	// ForgeReasonInvalid: the forge rejected the request itself.
	ForgeReasonInvalid = "Invalid"
	// ForgeReasonUnavailable: the forge or the network path to it failed
	// (a 5xx, a timeout, a refused connection). Temporary until the retry
	// window closes.
	ForgeReasonUnavailable = "Unavailable"
)

// ForgeError records a forge request that keeps failing: while patchy
// retries it with backoff, and after it stops. A permanent failure stops
// retries at once; a temporary one stops when its retry window closes.
// From then on the operation waits for a human retry (spec.retry on the
// Finding), made once the cause is fixed. Rate limits are not forge errors:
// they are known waits, recorded as a RateLimitHold.
type ForgeError struct {
	// Operation is what failed, as a verb phrase ("push the fix", "open the
	// tracking issue"). It keys the entry: one operation, one record.
	Operation string `json:"operation"`
	// Reason classifies the failure.
	// +kubebuilder:validation:Enum=Unauthorized;Forbidden;NotInstalled;NotFound;Gone;Archived;RuleViolation;Invalid;Unavailable
	Reason string `json:"reason"`
	// Message is the forge's own explanation, with any detail it gave (the
	// rule a ruleset violation broke, say).
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Message string `json:"message,omitempty"`
	// Hint says what an operator should change before retrying.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Hint string `json:"hint,omitempty"`
	// Permanent marks a failure that retrying cannot fix by itself.
	// +optional
	Permanent bool `json:"permanent,omitempty"`
	// Attempts counts the consecutive failures.
	// +kubebuilder:validation:Minimum=1
	Attempts int32 `json:"attempts"`
	// FirstFailedAt is the first failure in the run; the retry window
	// starts here.
	FirstFailedAt metav1.Time `json:"firstFailedAt"`
	// LastFailedAt is the latest failure.
	LastFailedAt metav1.Time `json:"lastFailedAt"`
	// RetryAt is when the controller tries again on its own. Unset once
	// the operation has stalled.
	// +optional
	RetryAt *metav1.Time `json:"retryAt,omitempty"`
	// StalledAt is when patchy stopped retrying. A spec.retry on the
	// Finding made after it resumes the operation.
	// +optional
	StalledAt *metav1.Time `json:"stalledAt,omitempty"`
}

// Stalled reports whether patchy has stopped retrying the operation.
func (e *ForgeError) Stalled() bool {
	return e != nil && e.StalledAt != nil
}

// ForgeRetryRequested reports whether the finding's spec.retry asks to
// resume e: e has stalled and the retry was made after it did. A resumed
// operation that stalls again stamps a later StalledAt, which outdates the
// same retry, so one retry can never fire twice.
func ForgeRetryRequested(f *Finding, e *ForgeError) bool {
	if f == nil || !e.Stalled() || f.Spec.Retry == nil {
		return false
	}
	return f.Spec.Retry.At.After(e.StalledAt.Time)
}

// ForgeErrorFor returns the entry for operation, or nil.
func ForgeErrorFor(list []ForgeError, operation string) *ForgeError {
	for i := range list {
		if list[i].Operation == operation {
			return &list[i]
		}
	}
	return nil
}

// SetForgeError adds e to list, replacing the entry for the same
// operation.
func SetForgeError(list *[]ForgeError, e ForgeError) {
	if cur := ForgeErrorFor(*list, e.Operation); cur != nil {
		*cur = e
		return
	}
	*list = append(*list, e)
}

// RemoveForgeError drops the entry for operation, reporting whether there
// was one.
func RemoveForgeError(list *[]ForgeError, operation string) bool {
	n := len(*list)
	*list = slices.DeleteFunc(*list, func(e ForgeError) bool { return e.Operation == operation })
	if len(*list) == 0 {
		*list = nil
	}
	return len(*list) != n
}

// StalledForgeErrors returns the finding's stalled forge operations.
func StalledForgeErrors(f *Finding) []ForgeError {
	var out []ForgeError
	for _, e := range f.Status.ForgeErrors {
		if e.Stalled() {
			out = append(out, e)
		}
	}
	return out
}

// SyncStalledCondition sets the finding's Stalled condition from its forge
// errors: True (with the first stalled operation's reason and hint) while
// any has stalled, removed otherwise. Every writer of status.forgeErrors
// calls it after changing its own entries.
func SyncStalledCondition(f *Finding) {
	stalled := StalledForgeErrors(f)
	if len(stalled) == 0 {
		meta.RemoveStatusCondition(&f.Status.Conditions, ConditionStalled)
		return
	}
	e := stalled[0]
	msg := "could not " + e.Operation
	if e.Hint != "" {
		msg += ": " + e.Hint
	}
	meta.SetStatusCondition(&f.Status.Conditions, metav1.Condition{
		Type:               ConditionStalled,
		Status:             metav1.ConditionTrue,
		Reason:             e.Reason,
		Message:            msg,
		ObservedGeneration: f.Generation,
	})
}

// RetryAvailable reports whether a human retry can do anything for f: it
// has Failed with a stage to recover to, or a forge operation has stalled.
func RetryAvailable(f *Finding) bool {
	return RetryTarget(f) != "" || len(StalledForgeErrors(f)) > 0
}

// RetryPending reports whether f's spec.retry is still waiting to be
// consumed: by a Failed recovery, or by any stalled forge operation.
func RetryPending(f *Finding) bool {
	if RetryTarget(f) != "" && RetryRequested(f) {
		return true
	}
	for _, e := range StalledForgeErrors(f) {
		if ForgeRetryRequested(f, &e) {
			return true
		}
	}
	return false
}

// Bounds on a ForgeErrorSummary list, so status stays small however large
// the estate.
const (
	// MaxForgeErrorSummaries bounds a list: one entry per (operation,
	// reason), which is a handful in practice.
	MaxForgeErrorSummaries = 32
	// MaxForgeErrorSamples bounds the object names one entry keeps.
	MaxForgeErrorSamples = 10
)

// ForgeErrorSummary tallies one forge operation's failures for one reason
// across many objects: the repositories a backfill skipped, the issues and
// alerts a demo reset left behind. Status holds summaries, never one entry
// per object, so it stays bounded at any estate size: one entry per
// (operation, reason), a count, one sample message and a few sample object
// names. Every object still gets its own log line.
type ForgeErrorSummary struct {
	// Operation is what failed, as a verb phrase ("list the alerts").
	Operation string `json:"operation"`
	// Reason classifies the failures.
	// +kubebuilder:validation:Enum=Unauthorized;Forbidden;NotInstalled;NotFound;Gone;Archived;RuleViolation;Invalid;Unavailable
	Reason string `json:"reason"`
	// Permanent marks failures that retrying cannot fix by themselves.
	// +optional
	Permanent bool `json:"permanent,omitempty"`
	// Hint says what an operator should change.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Hint string `json:"hint,omitempty"`
	// Count is how many objects failed this way.
	// +kubebuilder:validation:Minimum=1
	Count int32 `json:"count"`
	// FirstFailedAt is the first failure the entry covers.
	FirstFailedAt metav1.Time `json:"firstFailedAt"`
	// LastFailedAt is the latest.
	LastFailedAt metav1.Time `json:"lastFailedAt"`
	// Message is the forge's own explanation of the first failure.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	Message string `json:"message,omitempty"`
	// Samples names up to ten of the objects that failed ("acme/api",
	// "acme/api#12", "acme/api alert 7").
	// +optional
	// +kubebuilder:validation:MaxItems=10
	// +kubebuilder:validation:items:MaxLength=256
	Samples []string `json:"samples,omitempty"`
}

// ForgeErrorCount totals the failures a summary list covers.
func ForgeErrorCount(list []ForgeErrorSummary) int32 {
	var n int32
	for _, s := range list {
		n += s.Count
	}
	return n
}
