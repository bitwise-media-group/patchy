// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPausedBetween(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	at := func(m int) metav1.Time { return metav1.NewTime(t0.Add(time.Duration(m) * time.Minute)) }
	ptr := func(m int) *metav1.Time { v := at(m); return &v }
	suspend := func(m int) *PipelineSuspension { return &PipelineSuspension{By: "op", At: at(m)} }
	resumed := func(m int) *ActionRequest { return &ActionRequest{By: "op", At: at(m)} }

	cases := []struct {
		name     string
		p        *Pipeline
		from, to int
		want     int
	}{
		{name: "no pipeline", p: nil, from: 0, to: 60, want: 0},
		{name: "never suspended", p: &Pipeline{}, from: 0, to: 60, want: 0},
		{
			name: "recorded pause inside the span",
			p:    &Pipeline{Status: PipelineStatus{Pauses: []PipelinePause{{Start: at(10), End: at(25)}}}},
			from: 0, to: 60, want: 15,
		},
		{
			name: "recorded pause clipped by from and to",
			p:    &Pipeline{Status: PipelineStatus{Pauses: []PipelinePause{{Start: at(10), End: at(50)}}}},
			from: 20, to: 30, want: 10,
		},
		{
			name: "recorded pause before the span",
			p:    &Pipeline{Status: PipelineStatus{Pauses: []PipelinePause{{Start: at(0), End: at(5)}}}},
			from: 10, to: 60, want: 0,
		},
		{
			name: "suspension in force, not yet recorded",
			p:    &Pipeline{Spec: PipelineSpec{Suspend: suspend(40)}},
			from: 0, to: 60, want: 20,
		},
		{
			name: "suspension in force, recorded",
			p:    &Pipeline{Spec: PipelineSpec{Suspend: suspend(40)}, Status: PipelineStatus{SuspendedSince: ptr(40)}},
			from: 0, to: 60, want: 20,
		},
		{
			name: "resumed, not yet recorded",
			p: &Pipeline{
				Spec:   PipelineSpec{Resumed: resumed(30)},
				Status: PipelineStatus{SuspendedSince: ptr(10)},
			},
			from: 0, to: 60, want: 20,
		},
		{
			name: "resumed and suspended again, neither recorded",
			p: &Pipeline{
				Spec:   PipelineSpec{Suspend: suspend(50), Resumed: resumed(30)},
				Status: PipelineStatus{SuspendedSince: ptr(10)},
			},
			from: 0, to: 60, want: 30,
		},
		{
			name: "history plus the suspension in force",
			p: &Pipeline{
				Spec: PipelineSpec{Suspend: suspend(55)},
				Status: PipelineStatus{
					SuspendedSince: ptr(55),
					Pauses:         []PipelinePause{{Start: at(5), End: at(10)}, {Start: at(20), End: at(30)}},
				},
			},
			from: 0, to: 60, want: 20,
		},
		{name: "empty span", p: &Pipeline{Spec: PipelineSpec{Suspend: suspend(0)}}, from: 30, to: 30, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.p.PausedBetween(at(tc.from).Time, at(tc.to).Time)
			if want := time.Duration(tc.want) * time.Minute; got != want {
				t.Errorf("PausedBetween = %v, want %v", got, want)
			}
		})
	}
}

func TestPipelineSuspended(t *testing.T) {
	var none *Pipeline
	if none.Suspended() {
		t.Error("a nil Pipeline reports suspended")
	}
	if (&Pipeline{}).Suspended() {
		t.Error("an empty Pipeline reports suspended")
	}
	if !(&Pipeline{Spec: PipelineSpec{Suspend: &PipelineSuspension{By: "op"}}}).Suspended() {
		t.Error("a suspended Pipeline reports running")
	}
}
