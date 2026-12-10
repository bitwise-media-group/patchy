// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/kube"
)

var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func at(m int) metav1.Time { return metav1.NewTime(t0.Add(time.Duration(m) * time.Minute)) }

// wantTransition checks one Record's result.
func wantTransition(t *testing.T, got Transition, suspended, resumed bool) {
	t.Helper()
	if got.Suspended != suspended || got.Resumed != resumed {
		t.Fatalf("Record = %+v, want Suspended=%v Resumed=%v", got, suspended, resumed)
	}
}

// wantSuspendedCondition checks the Suspended condition's status.
func wantSuspendedCondition(t *testing.T, p *v1alpha1.Pipeline, want metav1.ConditionStatus) {
	t.Helper()
	if c := meta.FindStatusCondition(p.Status.Conditions, v1alpha1.ConditionSuspended); c == nil || c.Status != want {
		t.Fatalf("Suspended condition = %+v, want %s", c, want)
	}
}

func TestRecordSuspends(t *testing.T) {
	p := &v1alpha1.Pipeline{Name: v1alpha1.PipelineName, Generation: 1}

	// Running, never suspended: only the condition.
	wantTransition(t, Record(p, at(0).Time), false, false)
	wantSuspendedCondition(t, p, metav1.ConditionFalse)

	// Suspend: the start is the request time, not the observation time.
	p.Spec.Suspend = &v1alpha1.PipelineSuspension{By: "alice", At: at(10), Reason: "upgrade"}
	p.Generation = 2
	wantTransition(t, Record(p, at(12).Time), true, false)
	if got := p.Status.SuspendedSince; got == nil || !got.Equal(&metav1.Time{Time: at(10).Time}) {
		t.Fatalf("SuspendedSince = %v, want %v", got, at(10))
	}
	wantSuspendedCondition(t, p, metav1.ConditionTrue)

	// Recording again changes nothing.
	wantTransition(t, Record(p, at(20).Time), false, false)
}

func TestRecordResumes(t *testing.T) {
	since := at(10)
	p := &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Generation: 3,
		Spec: v1alpha1.PipelineSpec{Resumed: &v1alpha1.ActionRequest{By: "bob", At: at(40)}},
		Status: v1alpha1.PipelineStatus{
			SuspendedSince: &since, SuspendedBy: "alice", SuspendedReason: "upgrade",
		},
	}
	// The pause ends at the resume request, not the observation.
	wantTransition(t, Record(p, at(45).Time), false, true)
	if p.Status.SuspendedSince != nil || len(p.Status.Pauses) != 1 {
		t.Fatalf("status = %+v, want one finished pause", p.Status)
	}
	ps := p.Status.Pauses[0]
	want := v1alpha1.PipelinePause{Start: at(10), End: at(40), By: "alice", ResumedBy: "bob", Reason: "upgrade"}
	if !ps.Start.Equal(&want.Start) || !ps.End.Equal(&want.End) || ps.By != want.By ||
		ps.ResumedBy != want.ResumedBy || ps.Reason != want.Reason {
		t.Errorf("pause = %+v, want %+v", ps, want)
	}
	if got := p.Status.TotalPaused; got == nil || got.Duration != 30*time.Minute {
		t.Errorf("TotalPaused = %v, want 30m", got)
	}
	wantSuspendedCondition(t, p, metav1.ConditionFalse)
}

func TestRecordResumeAndResuspendBetweenPasses(t *testing.T) {
	since := at(0)
	p := &v1alpha1.Pipeline{
		Spec: v1alpha1.PipelineSpec{
			Suspend: &v1alpha1.PipelineSuspension{By: "carol", At: at(30)},
			Resumed: &v1alpha1.ActionRequest{By: "bob", At: at(20)},
		},
		Status: v1alpha1.PipelineStatus{SuspendedSince: &since, SuspendedBy: "alice"},
	}
	tr := Record(p, at(35).Time)
	if !tr.Resumed || !tr.Suspended {
		t.Fatalf("Record = %+v, want both a resume and a suspension", tr)
	}
	if len(p.Status.Pauses) != 1 || !p.Status.Pauses[0].End.Equal(&metav1.Time{Time: at(20).Time}) {
		t.Fatalf("Pauses = %+v, want one ending at the resume", p.Status.Pauses)
	}
	if s := p.Status.SuspendedSince; s == nil || !s.Equal(&metav1.Time{Time: at(30).Time}) ||
		p.Status.SuspendedBy != "carol" {
		t.Errorf("suspension in force = %v by %s, want 30m by carol", s, p.Status.SuspendedBy)
	}
}

func TestRecordBoundsPauses(t *testing.T) {
	p := &v1alpha1.Pipeline{}
	for i := range v1alpha1.MaxPipelinePauses + 5 {
		p.Spec.Suspend = &v1alpha1.PipelineSuspension{By: "op", At: at(i * 10)}
		p.Spec.Resumed = nil
		Record(p, at(i*10).Time)
		p.Spec.Suspend = nil
		p.Spec.Resumed = &v1alpha1.ActionRequest{By: "op", At: at(i*10 + 1)}
		Record(p, at(i*10+2).Time)
	}
	if got := len(p.Status.Pauses); got != v1alpha1.MaxPipelinePauses {
		t.Fatalf("Pauses = %d, want %d", got, v1alpha1.MaxPipelinePauses)
	}
	if got := p.Status.Pauses[0].Start; !got.Equal(&metav1.Time{Time: at(50).Time}) {
		t.Errorf("oldest kept pause starts at %v, want the sixth (50m)", got)
	}
	want := time.Duration(v1alpha1.MaxPipelinePauses+5) * time.Minute
	if got := p.Status.TotalPaused; got == nil || got.Duration != want {
		t.Errorf("TotalPaused = %v, want %v (dropped pauses still count)", got, want)
	}
}

func TestReconcileWritesStatus(t *testing.T) {
	p := &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: "patchy",
		Spec: v1alpha1.PipelineSpec{Suspend: &v1alpha1.PipelineSuspension{By: "alice", At: at(0)}},
	}
	c := fake.NewClientBuilder().WithScheme(kube.Scheme()).WithObjects(p).
		WithStatusSubresource(&v1alpha1.Pipeline{}).Build()
	r := &Reconciler{Client: c, Namespace: "patchy", Now: func() time.Time { return at(5).Time }}
	key := types.NamespacedName{Namespace: "patchy", Name: v1alpha1.PipelineName}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	var got v1alpha1.Pipeline
	if err := c.Get(t.Context(), key, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.SuspendedSince == nil {
		t.Errorf("status = %+v, want the suspension recorded", got.Status)
	}
	wantSuspendedCondition(t, &got, metav1.ConditionTrue)

	// A Pipeline under another name is not the switch.
	other := types.NamespacedName{Namespace: "patchy", Name: "other"}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: other}); err != nil {
		t.Fatalf("Reconcile other: %v", err)
	}
}
