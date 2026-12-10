// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package action

import (
	"errors"
	"strings"
	"testing"
	"time"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

func TestApplyPipeline(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	p := &v1alpha1.Pipeline{}

	changed, err := ApplyPipeline(p, VerbSuspend, "alice", "  upgrade  ", t0)
	if err != nil || !changed {
		t.Fatalf("suspend = %v, %v", changed, err)
	}
	if s := p.Spec.Suspend; s == nil || s.By != "alice" || !s.At.Time.Equal(t0) || s.Reason != "upgrade" {
		t.Fatalf("spec.suspend = %+v", s)
	}
	// Suspending again keeps the first suspension (and its paused time).
	if changed, _ := ApplyPipeline(p, VerbSuspend, "bob", "other", t0.Add(time.Hour)); changed {
		t.Fatal("a second suspend changed the switch")
	}
	if p.Spec.Suspend.By != "alice" {
		t.Fatal("a second suspend replaced the first")
	}

	changed, err = ApplyPipeline(p, VerbResume, "bob", "ignored", t0.Add(2*time.Hour))
	if err != nil || !changed {
		t.Fatalf("resume = %v, %v", changed, err)
	}
	if p.Spec.Suspend != nil || p.Spec.Resumed == nil || p.Spec.Resumed.By != "bob" {
		t.Fatalf("spec after resume = %+v", p.Spec)
	}
	if changed, _ := ApplyPipeline(p, VerbResume, "bob", "", t0); changed {
		t.Fatal("resuming a running pipeline changed it")
	}

	if _, err := ApplyPipeline(p, VerbApprove, "bob", "", t0); !errors.Is(err, ErrUnknownVerb) {
		t.Fatalf("approve on the pipeline = %v, want ErrUnknownVerb", err)
	}

	_, _ = ApplyPipeline(p, VerbSuspend, "alice", strings.Repeat("x", MaxPipelineReason+10), t0)
	if got := len(p.Spec.Suspend.Reason); got != MaxPipelineReason {
		t.Errorf("reason length = %d, want it cut to %d", got, MaxPipelineReason)
	}
}
