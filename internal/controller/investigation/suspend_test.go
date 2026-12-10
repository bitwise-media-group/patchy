// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package investigation

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/heldresult"
	"github.com/bitwise-media-group/patchy/internal/jobs"
)

// suspended is the namespace's Pipeline switch, suspended since at.
func suspended(at time.Time) *v1alpha1.Pipeline {
	return &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: "patchy",
		Spec: v1alpha1.PipelineSpec{Suspend: &v1alpha1.PipelineSuspension{By: "op", At: metav1.NewTime(at)}},
	}
}

// resume lifts the suspension in the fake cluster.
func resume(t *testing.T, c client.Client) {
	t.Helper()
	var p v1alpha1.Pipeline
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: v1alpha1.PipelineName}, &p); err != nil {
		t.Fatal(err)
	}
	p.Spec.Suspend = nil
	p.Spec.Resumed = &v1alpha1.ActionRequest{By: "op", At: metav1.NewTime(clock)}
	if err := c.Update(t.Context(), &p); err != nil {
		t.Fatal(err)
	}
}

func heldInv(t *testing.T, c client.Client) *v1alpha1.Investigation {
	t.Helper()
	var inv v1alpha1.Investigation
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-inv-1"}, &inv); err != nil {
		t.Fatal(err)
	}
	return &inv
}

func TestGateHoldsWhileSuspended(t *testing.T) {
	r, c := newGate(t, enhancedFinding(), testForge(), suspended(clock.Add(-time.Minute)))
	if res := gateOnce(t, r); res.RequeueAfter != 0 {
		t.Errorf("held gate requeued after %v; the resume wakes it", res.RequeueAfter)
	}
	var repos v1alpha1.RepositoryList
	if err := c.List(t.Context(), &repos); err != nil || len(repos.Items) != 0 {
		t.Fatalf("suspended gate created %d repositories (err %v)", len(repos.Items), err)
	}
	if r.held.Len() != 1 {
		t.Errorf("held = %d, want the finding remembered for the resume", r.held.Len())
	}
	resume(t, c)
	gateOnce(t, r)
	if err := c.List(t.Context(), &repos); err != nil || len(repos.Items) != 1 {
		t.Fatalf("resumed gate created %d repositories (err %v), want 1", len(repos.Items), err)
	}
}

func TestGateMinAgeLeavesOutPausedTime(t *testing.T) {
	// Observed 3h ago with a 4h minimum age: 1h to go. Patchy was paused
	// for 2h of those 3h, so 3h remain.
	fnd := enhancedFinding()
	pl := &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: "patchy",
		Status: v1alpha1.PipelineStatus{Pauses: []v1alpha1.PipelinePause{{
			Start: metav1.NewTime(clock.Add(-150 * time.Minute)), End: metav1.NewTime(clock.Add(-30 * time.Minute)),
		}}},
	}
	r, _ := newGate(t, fnd, testForge(), pl)
	r.MinAge = 4 * time.Hour
	if res := gateOnce(t, r); res.RequeueAfter != 3*time.Hour {
		t.Errorf("RequeueAfter = %v, want 3h (the minimum age leaves out the pause)", res.RequeueAfter)
	}
}

func TestSchedulerGrantsNothingWhileSuspended(t *testing.T) {
	inv := &v1alpha1.Investigation{
		Name: "inv-a", Namespace: "patchy",
		Labels: map[string]string{v1alpha1.LabelSeverity: "critical"},
		Spec:   v1alpha1.InvestigationSpec{FindingRef: v1alpha1.ObjectReference{Name: "f"}, Attempt: 1},
	}
	r, c := newInvestigation(t, &fakeRunner{}, inv, suspended(clock))
	res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: schedulerRequest})
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter != 0 {
		t.Errorf("suspended scheduler requeued after %v; the resume wakes it", res.RequeueAfter)
	}
	var got v1alpha1.Investigation
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "inv-a"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase == v1alpha1.RunRunning {
		t.Fatal("a run was granted while suspended")
	}
}

func TestLaunchWaitsWhileSuspended(t *testing.T) {
	objs := investigationFixture()
	objs[1].(*v1alpha1.Investigation).Status.JobRef = nil
	runner := &fakeRunner{}
	r, _ := newInvestigation(t, runner, append(objs, suspended(clock))...)
	applyOnce(t, r)
	if len(runner.created) != 0 {
		t.Fatal("an agent Job was created while suspended")
	}
}

func TestResultHeldWhileSuspendedThenApplied(t *testing.T) {
	runner := &fakeRunner{done: true, events: investigationEvent("remediate", 0.9, false)}
	r, c := newInvestigation(t, runner, append(investigationFixture(), suspended(clock))...)

	// The Job finished while suspended: the result is collected and kept,
	// and the finding does not move.
	applyOnce(t, r)
	if got := getF(t, c).Status.Phase; got != v1alpha1.PhaseInvestigating {
		t.Fatalf("phase = %q while suspended, want Investigating", got)
	}
	inv := heldInv(t, c)
	if !meta.IsStatusConditionTrue(inv.Status.Conditions, v1alpha1.ConditionResultHeld) {
		t.Fatalf("conditions = %+v, want ResultHeld", inv.Status.Conditions)
	}
	if res, err := heldresult.Get(t.Context(), c, "patchy", inv.Name); err != nil || res == nil {
		t.Fatalf("held result = %v, %v", res, err)
	}

	// The Job's log is gone by the time patchy resumes: the held copy is
	// what gets applied.
	runner.events = nil
	runner.resultErr = &jobs.NeverStartedError{}
	applyOnce(t, r)
	if got := getF(t, c).Status.Phase; got != v1alpha1.PhaseInvestigating {
		t.Fatalf("phase = %q, want still Investigating until the resume", got)
	}

	resume(t, c)
	applyOnce(t, r)
	if got := getF(t, c).Status.Phase; got != v1alpha1.PhaseQueued {
		t.Fatalf("phase = %q after the resume, want Queued", got)
	}
	inv = heldInv(t, c)
	if inv.Status.Phase != v1alpha1.RunComplete {
		t.Errorf("investigation phase = %q, want Complete", inv.Status.Phase)
	}
	if c := meta.FindStatusCondition(inv.Status.Conditions, v1alpha1.ConditionResultHeld); c == nil ||
		c.Status != metav1.ConditionFalse {
		t.Errorf("ResultHeld = %+v, want False once applied", c)
	}
}

func TestVanishedJobFailureHeldWhileSuspended(t *testing.T) {
	runner := &fakeRunner{done: true, resultErr: &jobs.NeverStartedError{}}
	r, c := newInvestigation(t, runner, append(investigationFixture(), suspended(clock))...)
	applyOnce(t, r)
	if got := getF(t, c).Status.Phase; got != v1alpha1.PhaseInvestigating {
		t.Fatalf("phase = %q while suspended, want Investigating", got)
	}
	resume(t, c)
	applyOnce(t, r)
	// Attempt 1 of 2 failed: back to Enhanced for another attempt.
	if got := getF(t, c).Status.Phase; got != v1alpha1.PhaseEnhanced {
		t.Fatalf("phase = %q after the resume, want Enhanced", got)
	}
}
