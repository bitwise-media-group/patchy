// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package forgeerr

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func TestRecordBacksOffThenStallsAtWindow(t *testing.T) {
	p := Policy{Window: time.Hour}
	temp := Failure{Reason: v1alpha1.ForgeReasonUnavailable, Message: "502 Server Error"}

	e := p.Record(nil, "push the fix", temp, t0)
	if e.Attempts != 1 || e.Stalled() || e.RetryAt == nil || !e.RetryAt.Time.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("first failure = %+v, want attempt 1 retrying in 30s", e)
	}
	now := t0
	for range 5 {
		now = now.Add(time.Minute)
		e = p.Record(&e, "push the fix", temp, now)
	}
	if e.Attempts != 6 || e.Stalled() || !e.FirstFailedAt.Time.Equal(t0) {
		t.Fatalf("sixth failure = %+v, want attempt 6, still retrying from t0", e)
	}
	if got := e.RetryAt.Sub(now); got != 10*time.Minute {
		t.Errorf("sixth backoff = %v, want the 10m cap", got)
	}

	e = p.Record(&e, "push the fix", temp, t0.Add(time.Hour))
	if !e.Stalled() || e.RetryAt != nil {
		t.Fatalf("failure at the window = %+v, want stalled with no retry", e)
	}
	if !strings.Contains(e.Hint, "retry window") {
		t.Errorf("exhausted hint = %q, want it to say the window closed", e.Hint)
	}
}

func TestRecordStallsPermanentAtOnce(t *testing.T) {
	e := Policy{}.Record(nil, "push the fix", Failure{
		Reason: v1alpha1.ForgeReasonRuleViolation, Permanent: true, Message: "422 Repository rule violations found",
	}, t0)
	if !e.Stalled() || e.RetryAt != nil || !e.Permanent {
		t.Fatalf("permanent failure = %+v, want stalled at once", e)
	}
	if !strings.Contains(e.Hint, "patchy/**") {
		t.Errorf("rule violation hint = %q, want the branch exemption", e.Hint)
	}
}

func TestRecordRestartsAfterStallOrNewOperation(t *testing.T) {
	p := Policy{}
	temp := Failure{Reason: v1alpha1.ForgeReasonUnavailable}
	stalled := p.Record(nil, "push the fix", Failure{Reason: v1alpha1.ForgeReasonForbidden, Permanent: true}, t0)

	// A human retried; the next failure starts a fresh run.
	e := p.Record(&stalled, "push the fix", temp, t0.Add(2*time.Hour))
	if e.Attempts != 1 || !e.FirstFailedAt.Time.Equal(t0.Add(2*time.Hour)) {
		t.Errorf("failure after a retried stall = %+v, want a fresh run", e)
	}
	other := p.Record(&e, "open the pull request", temp, t0.Add(3*time.Hour))
	if other.Attempts != 1 {
		t.Errorf("failure of another operation = %+v, want a fresh run", other)
	}
}

func TestBackoff(t *testing.T) {
	for attempts, want := range map[int32]time.Duration{
		0: 30 * time.Second, 1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute,
		5: 8 * time.Minute, 6: 10 * time.Minute, 40: 10 * time.Minute,
	} {
		if got := Backoff(attempts); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", attempts, got, want)
		}
	}
}

func TestWait(t *testing.T) {
	e := Policy{}.Record(nil, "op", Failure{Reason: v1alpha1.ForgeReasonUnavailable}, t0)
	if d, ok := Wait(&e, t0.Add(10*time.Second)); !ok || d != 20*time.Second {
		t.Errorf("Wait() = %v %v, want 20s", d, ok)
	}
	if _, ok := Wait(&e, t0.Add(time.Minute)); ok {
		t.Error("Wait() after RetryAt reported a wait")
	}
	if _, ok := Wait(nil, t0); ok {
		t.Error("Wait(nil) reported a wait")
	}
}

func TestRecordTruncatesMessage(t *testing.T) {
	e := Policy{}.Record(nil, "op", Failure{
		Reason: v1alpha1.ForgeReasonInvalid, Permanent: true, Message: strings.Repeat("é", 2000),
	}, t0)
	if len(e.Message) > maxMessage {
		t.Errorf("message is %d bytes, want at most %d", len(e.Message), maxMessage)
	}
}

func TestRecordPausedLeavesOutSuspendedTime(t *testing.T) {
	p := Policy{Window: time.Hour}
	temp := Failure{Reason: v1alpha1.ForgeReasonUnavailable, Message: "502 Server Error"}
	first := p.Record(nil, "push the fix", temp, t0)

	// Two hours later, but patchy was suspended for 90 minutes of them: only
	// 30 minutes of the window have gone, so the failure keeps retrying.
	pl := &v1alpha1.Pipeline{Status: v1alpha1.PipelineStatus{Pauses: []v1alpha1.PipelinePause{{
		Start: metav1.NewTime(t0.Add(10 * time.Minute)), End: metav1.NewTime(t0.Add(100 * time.Minute)),
	}}}}
	now := t0.Add(2 * time.Hour)
	if e := p.RecordPaused(&first, "push the fix", temp, now, pl); e.Stalled() {
		t.Fatalf("RecordPaused = %+v, want still retrying", e)
	}
	// Without the pause it would have stalled.
	if e := p.Record(&first, "push the fix", temp, now); !e.Stalled() {
		t.Fatalf("Record = %+v, want stalled past the window", e)
	}
}

func TestWaitPausedResumesTheBackoff(t *testing.T) {
	retryAt := metav1.NewTime(t0.Add(10 * time.Minute))
	e := &v1alpha1.ForgeError{LastFailedAt: metav1.NewTime(t0), RetryAt: &retryAt}
	// Suspended from 5m to 65m: at 70m, 5m of the 10m backoff remain.
	pl := &v1alpha1.Pipeline{Status: v1alpha1.PipelineStatus{Pauses: []v1alpha1.PipelinePause{{
		Start: metav1.NewTime(t0.Add(5 * time.Minute)), End: metav1.NewTime(t0.Add(65 * time.Minute)),
	}}}}
	// 10m - 70m + 60m = 0: due exactly now.
	if wait, ok := WaitPaused(e, t0.Add(70*time.Minute), pl); ok || wait != 0 {
		t.Fatalf("WaitPaused at 70m = %v, %v; want due", wait, ok)
	}
	if wait, ok := WaitPaused(e, t0.Add(66*time.Minute), pl); !ok || wait != 4*time.Minute {
		t.Fatalf("WaitPaused at 66m = %v, %v; want 4m", wait, ok)
	}
	if _, ok := Wait(e, t0.Add(66*time.Minute)); ok {
		t.Fatal("Wait without the pause should be due")
	}
}
