// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package problem

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/failure"
)

var at = metav1.NewTime(time.Date(2026, 7, 21, 8, 50, 0, 0, time.UTC))

func stalledPush() v1alpha1.ForgeError {
	return v1alpha1.ForgeError{
		Operation: v1alpha1.ForgeOpPush, Reason: v1alpha1.ForgeReasonRuleViolation, Permanent: true,
		Message: "Repository rule violations found", Hint: "Let the App bypass the ruleset.",
		Attempts: 1, FirstFailedAt: at, LastFailedAt: at, StalledAt: &at,
	}
}

func retryingIssue() v1alpha1.ForgeError {
	retry := metav1.NewTime(at.Add(time.Minute))
	return v1alpha1.ForgeError{
		Operation: v1alpha1.ForgeOpUpdateIssue, Reason: v1alpha1.ForgeReasonUnavailable,
		Attempts: 3, FirstFailedAt: at, LastFailedAt: at, RetryAt: &retry,
	}
}

func failedRemediation() *v1alpha1.Finding {
	f := &v1alpha1.Finding{ObjectMeta: metav1.ObjectMeta{Name: "f"}}
	f.Status.Phase = v1alpha1.PhaseFailed
	f.Status.PhaseTimes = []v1alpha1.PhaseTime{
		{Phase: v1alpha1.PhaseQueued}, {Phase: v1alpha1.PhaseRemediating}, {Phase: v1alpha1.PhaseFailed},
	}
	f.Status.Attempts.Remediation = 2
	f.Status.LastFailureReason = "commit_failed: commit.sh failed"
	return f
}

func TestOf(t *testing.T) {
	tests := []struct {
		name  string
		build func() *v1alpha1.Finding
		want  []Problem
	}{
		{
			name:  "nothing wrong",
			build: func() *v1alpha1.Finding { return &v1alpha1.Finding{} },
		},
		{
			name: "a stalled push",
			build: func() *v1alpha1.Finding {
				f := &v1alpha1.Finding{}
				f.Status.Phase = v1alpha1.PhaseRemediating
				f.Status.ForgeErrors = []v1alpha1.ForgeError{stalledPush()}
				return f
			},
			want: []Problem{{
				Kind: KindForge, State: StateBlocked, Stage: failure.StageRemediation, Operation: v1alpha1.ForgeOpPush,
				Title: "Couldn't push the fix: a ruleset or branch protection rejected it", Code: "RuleViolation",
				Message: "Repository rule violations found", Hint: "Let the App bypass the ruleset.",
				Attempts: 1, Since: &at, StalledAt: &at,
			}},
		},
		{
			// The failure leads, then blocked requests, then retrying ones,
			// whatever order the controllers wrote them in.
			name: "a failure, a retrying request and a blocked one",
			build: func() *v1alpha1.Finding {
				f := failedRemediation()
				f.Status.ForgeErrors = []v1alpha1.ForgeError{retryingIssue(), stalledPush()}
				return f
			},
			want: []Problem{
				{
					Kind: KindFailure, State: StateStopped, Stage: failure.StageRemediation,
					Title: "Remediation failed on attempt 2", Code: "commit_failed", Message: "commit.sh failed",
					Hint: "Fix the cause, then use Retry to queue a new remediation.", Run: "f-rem-2",
				},
				{
					Kind: KindForge, State: StateBlocked, Stage: failure.StageRemediation, Operation: v1alpha1.ForgeOpPush,
					Title: "Couldn't push the fix: a ruleset or branch protection rejected it", Code: "RuleViolation",
					Message: "Repository rule violations found", Hint: "Let the App bypass the ruleset.",
					Attempts: 1, Since: &at, StalledAt: &at,
				},
				{
					Kind: KindForge, State: StateRetrying, Stage: StageTracking, Operation: v1alpha1.ForgeOpUpdateIssue,
					Title: "Couldn't update the tracking issue: the forge is unavailable", Code: "Unavailable",
					Attempts: 3, Since: &at, RetryAt: retryingIssue().RetryAt,
				},
			},
		},
		{
			name: "no repository",
			build: func() *v1alpha1.Finding {
				f := &v1alpha1.Finding{}
				f.Status.Phase = v1alpha1.PhaseHandedOff
				f.Status.PhaseTimes = []v1alpha1.PhaseTime{{Phase: v1alpha1.PhaseEnhanced}, {Phase: v1alpha1.PhaseHandedOff}}
				f.Status.Conditions = []metav1.Condition{{
					Type: v1alpha1.ConditionForgeResolved, Status: metav1.ConditionFalse,
					Reason: v1alpha1.ReasonNoRepository, Message: "finding has no identifiable repository",
				}}
				return f
			},
			want: []Problem{{
				Kind: KindFailure, State: StateStopped, Stage: failure.StageRepository,
				Title: "No repository to work on", Code: "no_repository", Message: "finding has no identifiable repository",
				Hint: "Use Recheck to look for the finding's repository again, naming it if you know it.",
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Of(tt.build())
			if len(got) != len(tt.want) {
				t.Fatalf("Of() = %+v, want %+v", got, tt.want)
			}
			for i := range got {
				checkProblem(t, i, got[i], tt.want[i])
			}
		})
	}
}

func checkProblem(t *testing.T, i int, got, want Problem) {
	t.Helper()
	sameTime := func(a, b *metav1.Time) bool { return (a == nil) == (b == nil) && (a == nil || a.Equal(b)) }
	if !sameTime(got.Since, want.Since) || !sameTime(got.RetryAt, want.RetryAt) ||
		!sameTime(got.StalledAt, want.StalledAt) {
		t.Errorf("[%d] since %v retryAt %v stalledAt %v, want %v %v %v", i,
			got.Since, got.RetryAt, got.StalledAt, want.Since, want.RetryAt, want.StalledAt)
	}
	got.Since, got.RetryAt, got.StalledAt = nil, nil, nil
	want.Since, want.RetryAt, want.StalledAt = nil, nil, nil
	if got != want {
		t.Errorf("[%d] = %+v\nwant %+v", i, got, want)
	}
}

func TestBlocked(t *testing.T) {
	if Blocked([]Problem{{State: StateStopped}, {State: StateRetrying}}) {
		t.Error("Blocked() = true without a blocked problem")
	}
	if !Blocked([]Problem{{State: StateRetrying}, {State: StateBlocked}}) {
		t.Error("Blocked() = false with a blocked problem")
	}
}

// Every forge reason has a phrase, so no title falls back to the bare code.
func TestReasonPhrases(t *testing.T) {
	for _, r := range []string{
		v1alpha1.ForgeReasonUnauthorized, v1alpha1.ForgeReasonForbidden, v1alpha1.ForgeReasonNotInstalled,
		v1alpha1.ForgeReasonNotFound, v1alpha1.ForgeReasonGone, v1alpha1.ForgeReasonArchived,
		v1alpha1.ForgeReasonRuleViolation, v1alpha1.ForgeReasonInvalid, v1alpha1.ForgeReasonUnavailable,
	} {
		if reasonPhrase(r) == r {
			t.Errorf("reason %q has no phrase", r)
		}
	}
}

// Every forge operation belongs to a stage.
func TestOperationStages(t *testing.T) {
	for _, op := range []string{
		v1alpha1.ForgeOpFetchRepository, v1alpha1.ForgeOpResolveAlerts, v1alpha1.ForgeOpOpenIssue,
		v1alpha1.ForgeOpUpdateIssue, v1alpha1.ForgeOpPush, v1alpha1.ForgeOpPullRequest,
	} {
		if operationStage(op) == "" {
			t.Errorf("operation %q has no stage", op)
		}
	}
}
