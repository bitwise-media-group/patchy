// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// TestProjectAnnouncesStallOnce: a stalled push (mirrored onto the finding
// by remediation-controller) is announced on the tracking issue once, with
// the hint and how to retry; a later stall of the same push is announced
// again.
func TestProjectAnnouncesStallOnce(t *testing.T) {
	tracker := newFakeTracker()
	fnd := projectable(v1alpha1.PhaseRemediating)
	r, c := newProjector(t, tracker, testIntegration(), fnd)
	reconcileFinding(t, r) // opens the issue

	stalledAt := metav1.NewTime(testClock.Add(-time.Minute))
	f := get(t, c, "finding-aa-1")
	f.Status.ForgeErrors = []v1alpha1.ForgeError{{
		Operation: "push the fix", Reason: v1alpha1.ForgeReasonRuleViolation, Permanent: true,
		Message: "422 Repository rule violations found", Hint: "Exempt patchy/** branches, then retry.",
		Attempts: 1, FirstFailedAt: stalledAt, LastFailedAt: stalledAt, StalledAt: &stalledAt,
	}}
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("Update: %v", err)
	}
	before := len(tracker.comments)
	reconcileFinding(t, r)
	reconcileFinding(t, r)
	notices := tracker.comments[before:]
	if len(notices) != 1 {
		t.Fatalf("comments = %q, want one stall notice", notices)
	}
	for _, want := range []string{"could not push the fix (RuleViolation)", "Exempt patchy/**",
		"patchy retry finding finding-aa-1"} {
		if !strings.Contains(notices[0], want) {
			t.Errorf("notice = %q, want it to contain %q", notices[0], want)
		}
	}

	// It stalls again after a retry: a new notice.
	f = get(t, c, "finding-aa-1")
	later := metav1.NewTime(testClock)
	f.Status.ForgeErrors[0].StalledAt = &later
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("Update: %v", err)
	}
	reconcileFinding(t, r)
	if got := len(tracker.comments) - before; got != 2 {
		t.Errorf("notices = %d after a second stall, want 2", got)
	}
}

// TestProjectPermanentErrorStallsUntilRetry: issues turned off on the
// repository (a 410) stalls the tracking issue at once. The forge is not
// called again until a human retries, and a retry that gets through clears
// the record.
func TestProjectPermanentErrorStallsUntilRetry(t *testing.T) {
	tracker := newFakeTracker()
	u, _ := url.Parse("https://api.github.com/repos/acme/orders/issues")
	tracker.createErr = &github.ErrorResponse{
		Response: &http.Response{StatusCode: http.StatusGone, Request: &http.Request{Method: "POST", URL: u}},
		Message:  "Issues are disabled for this repo",
	}
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))
	req := ctrl.Request{Namespace: "patchy", Name: "finding-aa-1"}

	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatalf("Reconcile() error = %v, want the failure recorded", err)
	}
	f := get(t, c, "finding-aa-1")
	e := v1alpha1.ForgeErrorFor(f.Status.ForgeErrors, opOpenIssue)
	if e == nil || !e.Stalled() || e.Reason != v1alpha1.ForgeReasonGone || e.Hint == "" {
		t.Fatalf("forgeErrors = %+v, want a stalled Gone with a hint", f.Status.ForgeErrors)
	}
	if !meta.IsStatusConditionTrue(f.Status.Conditions, v1alpha1.ConditionStalled) {
		t.Errorf("conditions = %+v, want Stalled", f.Status.Conditions)
	}
	if !v1alpha1.RetryAvailable(f) {
		t.Error("RetryAvailable() = false on a stalled projection")
	}

	// The status write requeues the finding; nothing calls the forge.
	tracker.createErr = nil
	reconcileFinding(t, r)
	if len(tracker.issues) != 0 {
		t.Fatalf("issues = %d, want none while stalled", len(tracker.issues))
	}

	f = get(t, c, "finding-aa-1")
	f.Spec.Retry = &v1alpha1.ActionRequest{By: "alice", At: metav1.NewTime(e.StalledAt.Add(time.Minute))}
	if err := c.Update(t.Context(), f); err != nil {
		t.Fatalf("Update: %v", err)
	}
	reconcileFinding(t, r)
	if len(tracker.issues) != 1 {
		t.Errorf("issues = %d after the retry, want 1", len(tracker.issues))
	}
	f = get(t, c, "finding-aa-1")
	if len(f.Status.ForgeErrors) != 0 || meta.FindStatusCondition(f.Status.Conditions, v1alpha1.ConditionStalled) != nil {
		t.Errorf("after the retry: forgeErrors %+v conditions %+v, want both clear",
			f.Status.ForgeErrors, f.Status.Conditions)
	}
}
