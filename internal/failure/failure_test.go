// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package failure

import (
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// finding builds a Finding whose phase log walks phases, ending in the last.
func finding(phases ...v1alpha1.Phase) *v1alpha1.Finding {
	f := &v1alpha1.Finding{ObjectMeta: metav1.ObjectMeta{Name: "fnd"}}
	for _, p := range phases {
		f.Status.PhaseTimes = append(f.Status.PhaseTimes, v1alpha1.PhaseTime{Phase: p})
	}
	if len(phases) > 0 {
		f.Status.Phase = phases[len(phases)-1]
	}
	return f
}

func TestDescribe(t *testing.T) {
	const (
		enh = v1alpha1.PhaseEnhanced
		inv = v1alpha1.PhaseInvestigating
		que = v1alpha1.PhaseQueued
		rem = v1alpha1.PhaseRemediating
		rev = v1alpha1.PhaseInReview
		fld = v1alpha1.PhaseFailed
		hnd = v1alpha1.PhaseHandedOff
	)
	noRepo := metav1.Condition{
		Type: v1alpha1.ConditionForgeResolved, Status: metav1.ConditionFalse,
		Reason: v1alpha1.ReasonNoRepository, Message: "finding has no identifiable repository",
	}
	tests := []struct {
		name    string
		finding func() *v1alpha1.Finding
		want    *Failure
	}{
		{"in progress is not a failure", func() *v1alpha1.Finding {
			f := finding(enh, inv, enh)
			f.Status.LastFailureReason = "timeout: stage timed out after 30m0s"
			return f
		}, nil},
		{"investigation exhausted", func() *v1alpha1.Finding {
			f := finding(enh, inv, enh, inv, fld)
			f.Status.Attempts.Investigation = 2
			f.Status.LastFailureReason = "timeout: stage timed out after 30m0s"
			return f
		}, &Failure{Stage: StageInvestigation, Run: "fnd-inv-2", Attempt: 2,
			Outcome: "timeout", Message: "stage timed out after 30m0s"}},
		{"remediation exhausted, from the run summary", func() *v1alpha1.Finding {
			f := finding(enh, inv, que, rem, que, rem, fld)
			f.Status.Attempts = v1alpha1.AttemptCounts{Investigation: 1, Remediation: 2}
			f.Status.Remediation = &v1alpha1.RemediationSummary{
				Name: "fnd-rem-2", Attempt: 2, Outcome: "commit_failed",
			}
			f.Status.LastFailureReason = "commit_failed: commit.sh failed: exit status 1: ignored"
			return f
		}, &Failure{Stage: StageRemediation, Run: "fnd-rem-2", Attempt: 2,
			Outcome: "commit_failed", Message: "commit.sh failed: exit status 1: ignored"}},
		{"remediation without a summary falls back to the attempt count", func() *v1alpha1.Finding {
			f := finding(que, rem, fld)
			f.Status.Attempts.Remediation = 1
			f.Status.LastFailureReason = "archive_failed: bucket unreachable"
			return f
		}, &Failure{Stage: StageRemediation, Run: "fnd-rem-1", Attempt: 1,
			Outcome: "archive_failed", Message: "bucket unreachable"}},
		{"pull request closed unmerged ignores an earlier attempt's reason", func() *v1alpha1.Finding {
			f := finding(rem, que, rem, rev, fld)
			f.Status.PullRequest = &v1alpha1.PullRequestStatus{Number: 42, State: "closed"}
			f.Status.LastFailureReason = "timeout: attempt 1"
			return f
		}, &Failure{Stage: StageReview, Message: "pull request #42 was closed without being merged"}},
		{"gate hand-off for no repository", func() *v1alpha1.Finding {
			f := finding(v1alpha1.PhaseOpened, enh, hnd)
			f.Status.Conditions = []metav1.Condition{noRepo}
			return f
		}, &Failure{Stage: StageRepository, Outcome: "no_repository",
			Message: "finding has no identifiable repository"}},
		{"verdict hand-off is not a failure, whatever the stale reason", func() *v1alpha1.Finding {
			f := finding(enh, inv, enh, inv, hnd)
			f.Status.LastFailureReason = "timeout: attempt 1"
			return f
		}, nil},
		{"a human closing the issue is not a failure", func() *v1alpha1.Finding {
			f := finding(que, rem, hnd)
			f.Status.LastFailureReason = "timeout: attempt 1"
			return f
		}, nil},
		{"a hand-off from Enhanced without the gate's condition is a human's", func() *v1alpha1.Finding {
			return finding(v1alpha1.PhaseOpened, enh, hnd)
		}, nil},
		{"a reason without an outcome code is all message", func() *v1alpha1.Finding {
			f := finding(inv, fld)
			f.Status.LastFailureReason = "Agent said: no"
			return f
		}, &Failure{Stage: StageInvestigation, Message: "Agent said: no"}},
		{"no phase history", func() *v1alpha1.Finding {
			f := finding()
			f.Status.Phase = fld
			return f
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Describe(tt.finding()); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Describe() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSummary(t *testing.T) {
	tests := []struct {
		f    Failure
		want string
	}{
		{Failure{Stage: StageRemediation, Attempt: 2, Outcome: "commit_failed", Message: "secret"},
			"the remediation failed on attempt 2: commit_failed"},
		{Failure{Stage: StageInvestigation, Message: "secret"}, "the investigation failed"},
		{Failure{Stage: StageReview, Message: "pull request #4 was closed without being merged"},
			"pull request #4 was closed without being merged"},
	}
	for _, tt := range tests {
		if got := tt.f.Summary(); got != tt.want {
			t.Errorf("Summary() = %q, want %q", got, tt.want)
		}
	}
}
