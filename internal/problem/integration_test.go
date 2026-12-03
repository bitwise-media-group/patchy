// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package problem

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

var t0 = metav1.NewTime(time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC))

func TestSummaries(t *testing.T) {
	list := []v1alpha1.ForgeErrorSummary{
		{
			Operation: v1alpha1.ForgeOpListAlerts, Reason: v1alpha1.ForgeReasonForbidden, Permanent: true,
			Hint: "grant it", Count: 12, FirstFailedAt: t0, LastFailedAt: t0, Message: "403",
			Samples: []string{"acme/api", "acme/web"},
		},
		{
			Operation: v1alpha1.ForgeOpDeleteIssue, Reason: v1alpha1.ForgeReasonUnavailable,
			Count: 1, FirstFailedAt: t0, LastFailedAt: t0, Samples: []string{"acme/api#12"},
		},
	}
	got := Summaries(list, StageBackfill)
	want := []Problem{
		{
			Kind: KindForge, State: StateSkipped, Stage: StageBackfill, Operation: v1alpha1.ForgeOpListAlerts,
			Title: "Couldn't list the alerts of 12 repositories: patchy lacks the permission",
			Code:  v1alpha1.ForgeReasonForbidden, Message: "403", Hint: "grant it", Since: &t0,
			Count: 12, Objects: []string{"acme/api", "acme/web"},
		},
		{
			Kind: KindForge, State: StateSkipped, Stage: StageBackfill, Operation: v1alpha1.ForgeOpDeleteIssue,
			Title: "Couldn't delete 1 tracking issue: the forge is unavailable",
			Code:  v1alpha1.ForgeReasonUnavailable, Since: &t0, Count: 1, Objects: []string{"acme/api#12"},
		},
	}
	if len(got) != len(want) {
		t.Fatalf("Summaries() = %+v, want %d problems", got, len(want))
	}
	for i := range got {
		checkProblem(t, i, got[i], want[i])
	}
	// The problem owns its samples.
	got[0].Objects[0] = "changed"
	if list[0].Samples[0] != "acme/api" {
		t.Error("Summaries() shares the summary's samples")
	}
	if Summaries(nil, StageReset) != nil {
		t.Error("Summaries(nil) is not nil")
	}
}

func TestOfIntegration(t *testing.T) {
	integ := &v1alpha1.Integration{}
	if got := OfIntegration(integ); got != nil {
		t.Errorf("OfIntegration(healthy) = %+v, want nil", got)
	}
	integ.Status.Redelivery = &v1alpha1.RedeliveryStatus{LastSweepAt: &t0, Error: "list deliveries: 401"}
	got := OfIntegration(integ)
	if len(got) != 1 || got[0].Kind != KindError || got[0].State != StateRetrying ||
		got[0].Stage != StageDelivery || got[0].Message != "list deliveries: 401" {
		t.Errorf("OfIntegration(sweep failing) = %+v, want one retrying delivery problem", got)
	}
}

func TestOfBackfill(t *testing.T) {
	for _, tt := range []struct {
		name  string
		phase v1alpha1.BackfillRequestPhase
		tries int32
		err   string
		want  []State
		title string
	}{
		{name: "clean", phase: v1alpha1.BackfillComplete},
		{name: "denied", phase: v1alpha1.BackfillDenied, err: "not now"},
		{name: "held", phase: v1alpha1.BackfillPending, err: "integration gh is suspended",
			want: []State{StateRetrying}, title: "Backfill waiting to run"},
		{name: "retrying", phase: v1alpha1.BackfillPending, tries: 2, err: "500",
			want: []State{StateRetrying}, title: "Backfill walk failed"},
		{name: "failed", phase: v1alpha1.BackfillFailed, tries: 5, err: "401",
			want: []State{StateStopped}, title: "Backfill failed"},
		{name: "ingest", phase: v1alpha1.BackfillComplete, tries: 1, err: "conflict",
			want: []State{StateSkipped}, title: "Some listed alerts would not ingest"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := &v1alpha1.BackfillRequest{}
			b.Status.Phase, b.Status.Attempts, b.Status.Error = tt.phase, tt.tries, tt.err
			got := OfBackfill(b)
			states := make([]State, 0, len(got))
			for _, p := range got {
				states = append(states, p.State)
			}
			if len(states) != len(tt.want) || !slices.Equal(states, tt.want) {
				t.Fatalf("OfBackfill() states = %v, want %v", states, tt.want)
			}
			if len(got) > 0 && (got[0].Title != tt.title || got[0].Stage != StageBackfill || got[0].Message != tt.err) {
				t.Errorf("OfBackfill() = %+v, want %q in the backfill stage", got[0], tt.title)
			}
		})
	}
}

// A walk that skipped repositories reports them after its own error.
func TestOfBackfillSkipped(t *testing.T) {
	b := &v1alpha1.BackfillRequest{}
	b.Status.Phase, b.Status.Error = v1alpha1.BackfillFailed, "could not list the alerts of any repository"
	b.Status.Skipped = []v1alpha1.ForgeErrorSummary{{
		Operation: v1alpha1.ForgeOpListAlerts, Reason: v1alpha1.ForgeReasonNotFound, Permanent: true,
		Count: 1, FirstFailedAt: t0, LastFailedAt: t0, Samples: []string{"acme/gone"},
	}}
	got := OfBackfill(b)
	if len(got) != 2 || got[0].State != StateStopped || got[1].State != StateSkipped ||
		got[1].Title != "Couldn't list the alerts of 1 repository: the forge could not find it" ||
		got[1].Objects[0] != "acme/gone" {
		t.Errorf("OfBackfill() = %+v, want the failure, then the skipped repository", got)
	}
}
