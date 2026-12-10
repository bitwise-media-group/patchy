// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package pause

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/kube"
)

func pipeline(name string, suspended bool) *v1alpha1.Pipeline {
	p := &v1alpha1.Pipeline{Name: name, Namespace: "patchy"}
	if suspended {
		p.Spec.Suspend = &v1alpha1.PipelineSuspension{By: "op", At: metav1.Now()}
	}
	return p
}

func TestGet(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(kube.Scheme()).
		WithObjects(pipeline("other", true)).Build()
	// None named patchy: running.
	if s, err := Suspended(t.Context(), c, "patchy"); err != nil || s {
		t.Fatalf("Suspended with no switch = %v, %v; want false, nil", s, err)
	}
	if err := c.Create(t.Context(), pipeline(v1alpha1.PipelineName, true)); err != nil {
		t.Fatal(err)
	}
	if s, err := Suspended(t.Context(), c, "patchy"); err != nil || !s {
		t.Fatalf("Suspended = %v, %v; want true, nil", s, err)
	}
	if s, _ := Suspended(t.Context(), c, "elsewhere"); s {
		t.Error("another namespace reads as suspended")
	}
	if p, err := Get(t.Context(), nil, "patchy"); p != nil || err != nil {
		t.Errorf("Get with no reader = %v, %v; want nil, nil", p, err)
	}
}

func TestSinceAndShift(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	p := &v1alpha1.Pipeline{Status: v1alpha1.PipelineStatus{Pauses: []v1alpha1.PipelinePause{{
		Start: metav1.NewTime(t0.Add(10 * time.Minute)), End: metav1.NewTime(t0.Add(40 * time.Minute)),
	}}}}
	now := t0.Add(time.Hour)
	if got := Since(p, t0, now); got != 30*time.Minute {
		t.Errorf("Since = %v, want 30m", got)
	}
	if got := Shift(p, t0.Add(20*time.Minute), t0, now); !got.Equal(t0.Add(50 * time.Minute)) {
		t.Errorf("Shift = %v, want 50m past t0", got)
	}
	if got := Since(nil, t0, now); got != time.Hour {
		t.Errorf("Since without a pipeline = %v, want 1h", got)
	}
}

func TestToggled(t *testing.T) {
	cases := []struct {
		name string
		e    any
		want bool
	}{
		{"create suspended", event.CreateEvent{Object: pipeline(v1alpha1.PipelineName, true)}, true},
		{"create running", event.CreateEvent{Object: pipeline(v1alpha1.PipelineName, false)}, false},
		{"suspend", event.UpdateEvent{
			ObjectOld: pipeline(v1alpha1.PipelineName, false), ObjectNew: pipeline(v1alpha1.PipelineName, true)}, true},
		{"resume", event.UpdateEvent{
			ObjectOld: pipeline(v1alpha1.PipelineName, true), ObjectNew: pipeline(v1alpha1.PipelineName, false)}, true},
		{"status write", event.UpdateEvent{
			ObjectOld: pipeline(v1alpha1.PipelineName, true), ObjectNew: pipeline(v1alpha1.PipelineName, true)}, false},
		{"other name", event.UpdateEvent{ObjectOld: pipeline("x", false), ObjectNew: pipeline("x", true)}, false},
		{"delete suspended", event.DeleteEvent{Object: pipeline(v1alpha1.PipelineName, true)}, true},
		{"delete running", event.DeleteEvent{Object: pipeline(v1alpha1.PipelineName, false)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got bool
			switch e := tc.e.(type) {
			case event.CreateEvent:
				got = Toggled.Create(e)
			case event.UpdateEvent:
				got = Toggled.Update(e)
			case event.DeleteEvent:
				got = Toggled.Delete(e)
			}
			if got != tc.want {
				t.Errorf("Toggled = %v, want %v", got, tc.want)
			}
		})
	}
}

func drainQueue(q workqueue.TypedRateLimitingInterface[ctrl.Request]) []string {
	var out []string
	for q.Len() > 0 {
		req, _ := q.Get()
		out = append(out, req.Name)
		q.Done(req)
	}
	slices.Sort(out)
	return out
}

func TestHeldWakesOnResume(t *testing.T) {
	var h Held
	h.Hold(types.NamespacedName{Namespace: "patchy", Name: "a"})
	h.Hold(types.NamespacedName{Namespace: "patchy", Name: "b"})
	h.Hold(types.NamespacedName{Namespace: "patchy", Name: "a"})
	h.Hold(types.NamespacedName{Namespace: "other", Name: "c"})
	if h.Len() != 3 {
		t.Fatalf("Len = %d, want 3", h.Len())
	}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request]())
	defer q.ShutDown()
	handler := h.Resumed()

	// A suspend wakes nothing.
	handler.Update(t.Context(), event.UpdateEvent{
		ObjectOld: pipeline(v1alpha1.PipelineName, false), ObjectNew: pipeline(v1alpha1.PipelineName, true),
	}, q)
	if q.Len() != 0 {
		t.Fatalf("suspend queued %d requests", q.Len())
	}

	// The resume wakes this namespace's held objects, once.
	handler.Update(t.Context(), event.UpdateEvent{
		ObjectOld: pipeline(v1alpha1.PipelineName, true), ObjectNew: pipeline(v1alpha1.PipelineName, false),
	}, q)
	if got := drainQueue(q); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("resume queued %v, want [a b]", got)
	}
	if h.Len() != 1 {
		t.Errorf("Len after resume = %d, want 1 (the other namespace's)", h.Len())
	}

	// Deleting a suspended Pipeline is a resume too.
	h.Hold(types.NamespacedName{Namespace: "patchy", Name: "d"})
	handler.Delete(t.Context(), event.DeleteEvent{Object: pipeline(v1alpha1.PipelineName, true)}, q)
	if got := drainQueue(q); !slices.Equal(got, []string{"d"}) {
		t.Errorf("delete queued %v, want [d]", got)
	}
}
