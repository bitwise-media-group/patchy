// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package remediation

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
)

// ghError is the error go-github returns for a response.
func ghError(method, path string, status int, message string) error {
	u, _ := url.Parse("https://api.github.com" + path)
	return &github.ErrorResponse{
		Response: &http.Response{StatusCode: status, Request: &http.Request{Method: method, URL: u}},
		Message:  message,
	}
}

// rulesetRejection is #756's failure: the commit exists, and a ruleset
// forbids creating the patchy/* branch that would point at it.
func rulesetRejection() error {
	return &ghclient.PushError{Commit: "c0ffee", Err: fmt.Errorf("ghclient: point patchy/finding-aa-1: %w",
		ghError("POST", "/repos/acme/orders/git/refs", 422,
			"Repository rule violations found\n\nCannot create ref due to creations being restricted."))}
}

func remNow(t *testing.T, c client.Client) *v1alpha1.Remediation {
	t.Helper()
	var rem v1alpha1.Remediation
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}, &rem); err != nil {
		t.Fatalf("Get remediation: %v", err)
	}
	return &rem
}

// TestRemediationRulesetStallsAndRetryOnlyPushes pins #756 end to end. A
// ruleset rejection stalls the run at once, with the real reason on the
// Remediation and the Finding, without holding a scheduler slot or waiting
// for the Job's TTL. The Job going away changes nothing. A human retry then
// pushes again, reusing the commit, without running the agent.
func TestRemediationRulesetStallsAndRetryOnlyPushes(t *testing.T) {
	runner := &fakeCRRunner{done: true, events: crdRemediationEvent(true)}
	fw := &fakeForge{pushErr: rulesetRejection()}
	r, c := newRemediation(t, runner, fw, runningRemediation()...)
	req := ctrl.Request{Namespace: "patchy", Name: "finding-aa-1-rem-1"}

	res, err := r.Reconcile(t.Context(), req)
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("Reconcile() = %+v, %v; want a stall with no error and no requeue", res, err)
	}
	fe := checkStalledPush(t, c)

	// The Job's TTL deletes it. The run neither fails nor pushes again.
	runner.gone = true
	remOnce(t, r, "finding-aa-1-rem-1")
	if len(fw.pushed) != 1 {
		t.Errorf("pushes = %d, want 1: a stalled push waits for a human", len(fw.pushed))
	}
	if rem := remNow(t, c); rem.Status.Phase != v1alpha1.RunRunning {
		t.Errorf("phase after the Job went = %q, want still Running", rem.Status.Phase)
	}

	// A human fixes the ruleset and retries.
	f := findingNow(t, c)
	f.Spec.Retry = &v1alpha1.ActionRequest{By: "alice", At: metav1.NewTime(fe.StalledAt.Add(time.Minute))}
	if err := c.Update(t.Context(), f); err != nil {
		t.Fatalf("Update finding: %v", err)
	}
	fw.pushErr = nil
	remOnce(t, r, "finding-aa-1-rem-1")

	if len(runner.created) != 0 {
		t.Errorf("agent jobs created = %d, want none: a retry only pushes", len(runner.created))
	}
	if len(fw.commits) != 2 || fw.commits[1] != "c0ffee" {
		t.Errorf("reused commits = %v, want the retry to reuse c0ffee", fw.commits)
	}
	checkPushedAfterRetry(t, c)
}

// checkStalledPush asserts the run and its finding after a ruleset
// rejection, returning the run's forge error.
func checkStalledPush(t *testing.T, c client.Client) *v1alpha1.ForgeError {
	t.Helper()
	rem := remNow(t, c)
	fe := rem.Status.ForgeError
	if fe == nil || !fe.Stalled() || fe.Reason != v1alpha1.ForgeReasonRuleViolation || fe.Operation != opPush {
		t.Fatalf("forgeError = %+v, want a stalled RuleViolation on the push", fe)
	}
	if rem.Status.Phase != v1alpha1.RunRunning || rem.Status.Commit != "c0ffee" {
		t.Errorf("phase %q commit %q, want still Running with the commit kept", rem.Status.Phase, rem.Status.Commit)
	}
	f := findingNow(t, c)
	if f.Status.Phase != v1alpha1.PhaseRemediating {
		t.Errorf("finding phase = %q, want it to stay Remediating", f.Status.Phase)
	}
	if got := v1alpha1.ForgeErrorFor(f.Status.ForgeErrors, opPush); got == nil || !got.Stalled() {
		t.Errorf("finding forgeErrors = %+v, want the stalled push mirrored", f.Status.ForgeErrors)
	}
	stalled := meta.FindStatusCondition(f.Status.Conditions, v1alpha1.ConditionStalled)
	if stalled == nil || stalled.Status != metav1.ConditionTrue || stalled.Reason != v1alpha1.ForgeReasonRuleViolation {
		t.Errorf("Stalled condition = %+v, want True/RuleViolation", stalled)
	}
	if !v1alpha1.RetryAvailable(f) {
		t.Error("RetryAvailable() = false on a stalled finding")
	}
	var cm corev1.ConfigMap
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: stashName(rem.Name)}, &cm); err != nil {
		t.Errorf("stash: %v, want the change kept for the retry", err)
	}
	return fe
}

// checkPushedAfterRetry asserts the run and its finding once a retried
// push got through.
func checkPushedAfterRetry(t *testing.T, c client.Client) {
	t.Helper()
	rem := remNow(t, c)
	if rem.Status.Phase != v1alpha1.RunComplete || rem.Status.ForgeError != nil || rem.Status.PullRequest == nil {
		t.Errorf("after the retry: phase %q forgeError %+v PR %+v; want Complete with a PR",
			rem.Status.Phase, rem.Status.ForgeError, rem.Status.PullRequest)
	}
	if rem.Status.Stage == nil || rem.Status.Stage.Usage.CostUSD != "3.500000" {
		t.Errorf("stage = %+v, want the agent's accounting kept", rem.Status.Stage)
	}
	f := findingNow(t, c)
	if f.Status.Phase != v1alpha1.PhaseInReview || len(f.Status.ForgeErrors) != 0 ||
		meta.FindStatusCondition(f.Status.Conditions, v1alpha1.ConditionStalled) != nil {
		t.Errorf("finding after the retry: phase %q forgeErrors %+v conditions %+v; want InReview and clean",
			f.Status.Phase, f.Status.ForgeErrors, f.Status.Conditions)
	}
	var cm corev1.ConfigMap
	err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: stashName(rem.Name)}, &cm)
	if !kerrors.IsNotFound(err) {
		t.Errorf("stash after the push: %v, want deleted", err)
	}
}

// TestRemediationTransientPushBacksOffThenStalls: a 5xx is retried with
// backoff (without calling the forge before it is due), and stalls once the
// retry window closes.
func TestRemediationTransientPushBacksOffThenStalls(t *testing.T) {
	runner := &fakeCRRunner{done: true, events: crdRemediationEvent(true)}
	fw := &fakeForge{pushErr: ghError("POST", "/repos/acme/orders/git/blobs", 502, "Server Error")}
	r, c := newRemediation(t, runner, fw, runningRemediation()...)
	now := crdClock
	r.Now = func() time.Time { return now }
	req := ctrl.Request{Namespace: "patchy", Name: "finding-aa-1-rem-1"}

	res, err := r.Reconcile(t.Context(), req)
	if err != nil || res.RequeueAfter != 30*time.Second {
		t.Fatalf("Reconcile() = %+v, %v; want a 30s backoff", res, err)
	}
	if fe := remNow(t, c).Status.ForgeError; fe == nil || fe.Stalled() || fe.Reason != v1alpha1.ForgeReasonUnavailable {
		t.Fatalf("forgeError = %+v, want a retrying Unavailable", fe)
	}
	// The status write requeues the run at once; it must wait, not push.
	now = now.Add(10 * time.Second)
	res, err = r.Reconcile(t.Context(), req)
	if err != nil || res.RequeueAfter != 20*time.Second || len(fw.pushed) != 1 {
		t.Fatalf("early pass = %+v, %v, %d pushes; want a 20s wait and no push", res, err, len(fw.pushed))
	}
	if f := findingNow(t, c); meta.FindStatusCondition(f.Status.Conditions, v1alpha1.ConditionStalled) != nil {
		t.Error("a retrying push marked the finding Stalled")
	}

	now = crdClock.Add(2 * time.Hour)
	res, err = r.Reconcile(t.Context(), req)
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("pass past the window = %+v, %v; want a stall", res, err)
	}
	if fe := remNow(t, c).Status.ForgeError; !fe.Stalled() || fe.Attempts != 2 {
		t.Errorf("forgeError = %+v, want stalled after 2 attempts", fe)
	}
}

// TestRemediationCollectedRunFreesSlot: a run waiting only on its forge
// writes does not hold one of maxConcurrentRemediations.
func TestRemediationCollectedRunFreesSlot(t *testing.T) {
	objs := runningRemediation()
	rem := objs[1].(*v1alpha1.Remediation)
	rem.Status.Stage = &v1alpha1.StageResult{Outcome: "ok"}
	pending := &v1alpha1.Remediation{
		Name: "finding-bb-1-rem-1", Namespace: "patchy",
		Spec: v1alpha1.RemediationSpec{
			FindingRef: v1alpha1.ObjectReference{Name: "finding-bb-1"}, Attempt: 1, Priority: 50,
		},
		Status: v1alpha1.RemediationStatus{Phase: v1alpha1.RunPending},
	}
	r, c := newRemediation(t, &fakeCRRunner{}, &fakeForge{}, append(objs, pending)...)
	remOnce(t, r, remSchedulerRequest)

	var got v1alpha1.Remediation
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(pending), &got); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status.Phase != v1alpha1.RunRunning {
		t.Errorf("pending run phase = %q, want granted the slot the collected run freed", got.Status.Phase)
	}
}

// TestRemediationHandOffAbandonsStalledRun: a human closing the tracking
// issue while the push waits settles the run and clears its forge errors.
func TestRemediationHandOffAbandonsStalledRun(t *testing.T) {
	runner := &fakeCRRunner{done: true, events: crdRemediationEvent(true)}
	fw := &fakeForge{pushErr: rulesetRejection()}
	r, c := newRemediation(t, runner, fw, runningRemediation()...)
	remOnce(t, r, "finding-aa-1-rem-1")

	f := findingNow(t, c)
	if err := v1alpha1.SetPhase(f, v1alpha1.PhaseHandedOff, crdClock); err != nil {
		t.Fatal(err)
	}
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("hand off: %v", err)
	}
	remOnce(t, r, "finding-aa-1-rem-1")

	rem := remNow(t, c)
	if rem.Status.Phase != v1alpha1.RunFailed || rem.Status.ForgeError != nil {
		t.Errorf("run = %q, forgeError %+v; want Failed and cleared", rem.Status.Phase, rem.Status.ForgeError)
	}
	f = findingNow(t, c)
	if f.Status.Phase != v1alpha1.PhaseHandedOff || len(f.Status.ForgeErrors) != 0 {
		t.Errorf("finding = %q with %+v, want HandedOff and no forge errors", f.Status.Phase, f.Status.ForgeErrors)
	}
	if len(fw.pushed) != 1 {
		t.Errorf("pushes = %d, want no push after the hand-off", len(fw.pushed))
	}
}
