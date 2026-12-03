// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package web

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// The configuration view carries each Integration's problems, its latest
// backfill's included; the user menu carries the newest reset's.
func TestIntegrationAndResetProblems(t *testing.T) {
	at := metav1.NewTime(testClock.Add(-time.Hour))
	older := metav1.NewTime(testClock.Add(-48 * time.Hour))
	left := []v1alpha1.ForgeErrorSummary{{
		Operation: v1alpha1.ForgeOpDeleteIssue, Reason: v1alpha1.ForgeReasonForbidden, Permanent: true,
		Count: 2, FirstFailedAt: at, LastFailedAt: at, Samples: []string{"acme/api#3", "acme/api#4"},
	}}
	gh := &v1alpha1.Integration{}
	gh.Name, gh.Namespace = "gh", "patchy"
	gh.Spec.Provider = v1alpha1.IntegrationProviderGitHub
	gh.Status.Redelivery = &v1alpha1.RedeliveryStatus{LastSweepAt: &at, Error: "401 Bad credentials"}
	gh.Status.Reset = &v1alpha1.ResetStatus{At: at, StartedAt: at, Attempts: 1, CompletedAt: &at, LeftOver: left}
	stale := &v1alpha1.Integration{}
	stale.Name, stale.Namespace = "old", "patchy"
	stale.Spec.Provider = v1alpha1.IntegrationProviderGitHub
	stale.Status.Reset = &v1alpha1.ResetStatus{At: older, StartedAt: older, CompletedAt: &older, LeftOver: left}

	bfr := &v1alpha1.BackfillRequest{}
	bfr.Name, bfr.Namespace = "backfill-1", "patchy"
	bfr.CreationTimestamp = at
	bfr.Spec.IntegrationRef.Name = "gh"
	bfr.Spec.RequestedBy = "op"
	bfr.Status = v1alpha1.BackfillRequestStatus{
		Phase: v1alpha1.BackfillComplete, Attempts: 1, CompletedAt: &at, SkippedRepositories: 1,
		Skipped: []v1alpha1.ForgeErrorSummary{{
			Operation: v1alpha1.ForgeOpListAlerts, Reason: v1alpha1.ForgeReasonNotFound, Permanent: true,
			Count: 1, FirstFailedAt: at, LastFailedAt: at, Samples: []string{"acme/gone"},
		}},
	}
	s := testServer(t, gh, stale, bfr)

	ds, err := s.buildConfigDataset(t.Context())
	if err != nil {
		t.Fatalf("buildConfigDataset() error = %v", err)
	}
	stages := make([]string, 0, len(ds.Integrations[0].Problems))
	for _, p := range ds.Integrations[0].Problems {
		stages = append(stages, p.Stage+":"+p.State)
	}
	if got, want := len(stages), 3; got != want || stages[0] != "reset:skipped" || stages[1] != "delivery:retrying" ||
		stages[2] != "backfill:skipped" {
		t.Errorf("gh problems = %v, want the reset leftover, the sweep, then the backfill's skip", stages)
	}

	got := s.resetProblems(t.Context())
	if len(got) != 1 || got[0].Count != 2 || len(got[0].Objects) != 2 || got[0].Stage != "reset" {
		t.Errorf("resetProblems() = %+v, want the newest reset's leftover only", got)
	}
}

// Patchy's own recovery walk never holds a person's backfill back.
func TestCooldownIgnoresRecovery(t *testing.T) {
	done := metav1.NewTime(testClock.Add(-time.Hour))
	walk := func(via v1alpha1.BackfillVia) v1alpha1.BackfillRequest {
		b := v1alpha1.BackfillRequest{}
		b.Spec.Via, b.Spec.Repositories = via, []string{"acme/shop"}
		b.Status.Phase, b.Status.CompletedAt = v1alpha1.BackfillComplete, &done
		return b
	}
	recovery := []v1alpha1.BackfillRequest{walk(v1alpha1.BackfillViaRecovery)}
	if got := cooldownUntil(recovery, "acme/shop", 24*time.Hour, testClock); !got.IsZero() {
		t.Errorf("cooldownUntil(recovery) = %v, want none", got)
	}
	granted := []v1alpha1.BackfillRequest{walk(v1alpha1.BackfillViaGrant)}
	if got := cooldownUntil(granted, "acme/shop", 24*time.Hour, testClock); got.IsZero() {
		t.Error("cooldownUntil(granted) = zero, want the cooldown")
	}
}
