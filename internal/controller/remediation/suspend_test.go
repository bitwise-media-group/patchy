// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package remediation

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

func suspendedPipeline() *v1alpha1.Pipeline {
	return &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: "patchy",
		Spec: v1alpha1.PipelineSpec{Suspend: &v1alpha1.PipelineSuspension{By: "op", At: metav1.NewTime(crdClock)}},
	}
}

func resumePipeline(t *testing.T, c client.Client) {
	t.Helper()
	var p v1alpha1.Pipeline
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: v1alpha1.PipelineName}, &p); err != nil {
		t.Fatal(err)
	}
	p.Spec.Suspend = nil
	p.Spec.Resumed = &v1alpha1.ActionRequest{By: "op", At: metav1.NewTime(crdClock)}
	if err := c.Update(t.Context(), &p); err != nil {
		t.Fatal(err)
	}
}

func TestSpawnerHoldsApprovalWhileSuspended(t *testing.T) {
	fnd := queuedFinding(v1alpha1.PhaseAwaitingApproval)
	fnd.Spec.Approval = &v1alpha1.Approval{By: "alice", At: metav1.NewTime(crdClock)}
	r, c := newSpawner(t, fnd, invChild(), suspendedPipeline())
	spawnOnce(t, r)
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseAwaitingApproval {
		t.Fatalf("phase = %q while suspended, want AwaitingApproval (the approval waits)", got)
	}
	resumePipeline(t, c)
	spawnOnce(t, r)
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseQueued {
		t.Fatalf("phase = %q after the resume, want Queued", got)
	}
}

func TestSpawnerSpawnsNothingWhileSuspended(t *testing.T) {
	r, c := newSpawner(t, queuedFinding(v1alpha1.PhaseQueued), invChild(), suspendedPipeline())
	spawnOnce(t, r)
	var rems v1alpha1.RemediationList
	if err := c.List(t.Context(), &rems); err != nil || len(rems.Items) != 0 {
		t.Fatalf("suspended spawner created %d remediations (err %v)", len(rems.Items), err)
	}
}

func TestRemediationResultHeldThenPushedOnResume(t *testing.T) {
	runner := &fakeCRRunner{done: true, events: crdRemediationEvent(true)}
	fw := &fakeForge{}
	r, c := newRemediation(t, runner, fw, append(runningRemediation(), suspendedPipeline())...)
	remOnce(t, r, "finding-aa-1-rem-1")

	if len(fw.pushed) != 0 || fw.prCalls != 0 {
		t.Fatalf("pushed %v / %d PR calls while suspended", fw.pushed, fw.prCalls)
	}
	var rem v1alpha1.Remediation
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatal(err)
	}
	if !meta.IsStatusConditionTrue(rem.Status.Conditions, v1alpha1.ConditionResultHeld) {
		t.Fatalf("conditions = %+v, want ResultHeld", rem.Status.Conditions)
	}

	// The Job's TTL takes it while patchy is suspended.
	runner.gone = true
	resumePipeline(t, c)
	remOnce(t, r, "finding-aa-1-rem-1")
	if len(fw.pushed) != 1 || fw.prCalls != 1 {
		t.Fatalf("after the resume: pushed %v, %d PR calls; want one of each", fw.pushed, fw.prCalls)
	}
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseInReview {
		t.Errorf("phase = %q, want InReview", got)
	}
}

func TestRemediationPublishWaitsWhileSuspended(t *testing.T) {
	// A run collected before the suspension (its stage recorded) still has
	// its push to make: that waits.
	runner := &fakeCRRunner{done: true, events: crdRemediationEvent(true)}
	fw := &fakeForge{prErr: ghError("POST", "/repos/acme/orders/pulls", 502, "Server Error")}
	r, c := newRemediation(t, runner, fw, runningRemediation()...)
	remOnce(t, r, "finding-aa-1-rem-1") // pushed; the PR failed and will retry
	pushes := len(fw.pushed)
	if err := c.Create(t.Context(), suspendedPipeline()); err != nil {
		t.Fatal(err)
	}
	fw.prErr = nil
	res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: "finding-aa-1-rem-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fw.pushed) != pushes || len(fw.prs) != 0 {
		t.Fatalf("forge written while suspended: pushed %v, prs %v", fw.pushed, fw.prs)
	}
	if res.RequeueAfter != 0 {
		t.Errorf("held publish requeued after %v; the resume wakes it", res.RequeueAfter)
	}
}

func TestRemediationSchedulerGrantsNothingWhileSuspended(t *testing.T) {
	objs := runningRemediation()
	rem := objs[1].(*v1alpha1.Remediation)
	rem.Status = v1alpha1.RemediationStatus{}
	r, c := newRemediation(t, &fakeCRRunner{}, &fakeForge{}, append(objs, suspendedPipeline())...)
	if _, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: remSchedulerRequest}); err != nil {
		t.Fatal(err)
	}
	var got v1alpha1.Remediation
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(rem), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase == v1alpha1.RunRunning {
		t.Fatal("a remediation was granted while suspended")
	}
}
