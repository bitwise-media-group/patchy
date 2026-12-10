// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

func suspendedPipeline() *v1alpha1.Pipeline {
	return &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: "patchy",
		Spec: v1alpha1.PipelineSpec{Suspend: &v1alpha1.PipelineSuspension{By: "op", At: metav1.NewTime(testClock)}},
	}
}

func TestProjectionHoldsWhileSuspended(t *testing.T) {
	tracker := newFakeTracker()
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened), suspendedPipeline())
	res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: "finding-aa-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(tracker.issues) != 0 {
		t.Fatalf("opened %d issues while suspended", len(tracker.issues))
	}
	if res.RequeueAfter != 0 {
		t.Errorf("held projection requeued after %v; the resume wakes it", res.RequeueAfter)
	}
	if f := get(t, c, "finding-aa-1"); f.Status.Tracking != nil {
		t.Errorf("tracking = %+v while suspended", f.Status.Tracking)
	}
	if r.held.Len() != 1 {
		t.Errorf("held = %d, want the finding remembered", r.held.Len())
	}
}

func TestAccumulationLeavesOutPausedTime(t *testing.T) {
	// Created 2h ago with a 1h window, but patchy was suspended for 90
	// minutes in between: half an hour of the window remains.
	fnd := projectable(v1alpha1.PhaseOpened)
	fnd.CreationTimestamp = metav1.NewTime(testClock.Add(-2 * time.Hour))
	until := metav1.NewTime(testClock.Add(-time.Hour))
	fnd.Status.AccumulateUntil = &until
	pl := &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: "patchy",
		Status: v1alpha1.PipelineStatus{Pauses: []v1alpha1.PipelinePause{{
			Start: metav1.NewTime(testClock.Add(-110 * time.Minute)), End: metav1.NewTime(testClock.Add(-20 * time.Minute)),
		}}},
	}
	r, c := newProjector(t, newFakeTracker(), testIntegration(), fnd, pl)
	wait, err := r.closeAccumulation(t.Context(), get(t, c, "finding-aa-1"), pl)
	if err != nil || wait != 30*time.Minute {
		t.Fatalf("closeAccumulation = %v, %v; want 30m left", wait, err)
	}
	if meta.IsStatusConditionTrue(get(t, c, "finding-aa-1").Status.Conditions, v1alpha1.ConditionAccumulationComplete) {
		t.Error("window closed early")
	}
	// Without the pause the window has long closed.
	if wait, err := r.closeAccumulation(t.Context(), get(t, c, "finding-aa-1"), nil); err != nil || wait != 0 {
		t.Fatalf("closeAccumulation without a pause = %v, %v; want closed", wait, err)
	}
}

func TestBackfillHeldWhileSuspended(t *testing.T) {
	lister := &fakeLister{complete: true}
	r, c := newBackfillReconciler(t, testIntegration(), backfillRequest(), lister, true)
	if err := c.Create(t.Context(), suspendedPipeline()); err != nil {
		t.Fatal(err)
	}
	_, bfr := reconcileBackfill(t, r)
	if lister.calls != 0 || bfr.Status.Attempts != 0 || bfr.Status.Phase != v1alpha1.BackfillPending ||
		bfr.Status.Error != msgPipelineSuspended {
		t.Errorf("status %+v, calls %d: want held Pending, no attempt spent", bfr.Status, lister.calls)
	}
	if r.held.Len() != 1 {
		t.Errorf("held = %d, want the request remembered", r.held.Len())
	}
}

// While suspended, a code-scanning delivery is not fetched from GitHub: its
// repository goes to a recovery backfill, which runs after the resume.
func TestReceiverDefersFetchWhileSuspended(t *testing.T) {
	h := newRecoveryHarness(t, func(_ int32, w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"number":42,"state":"open","rule":{"id":"js/xss","severity":"error"}}`))
	})
	if err := h.client.Create(t.Context(), suspendedPipeline()); err != nil {
		t.Fatal(err)
	}
	if err := h.deliver(t); err != nil {
		t.Fatalf("deliver() = %v, want no error (deferred, not failed)", err)
	}
	if n := h.calls.Load(); n != 0 {
		t.Fatalf("fetched the alert %d times while suspended", n)
	}
	if n := h.receiver.Recovery.Pending("gh"); n != 1 {
		t.Fatalf("pending recovery = %d, want the repository filed", n)
	}
	h.receiver.Recovery.Flush(t.Context())
	if reqs := recoveryRequests(t, h.client); len(reqs) != 1 {
		t.Fatalf("recovery requests = %d, want 1", len(reqs))
	}
}
