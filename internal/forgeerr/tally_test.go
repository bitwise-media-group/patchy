// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package forgeerr

import (
	"fmt"
	"strings"
	"testing"
	"time"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// One entry per (operation, reason), however many objects fail: a
// 15K-repository estate whose every listing is refused stays one entry with
// ten samples.
func TestTallyStaysBounded(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	forbidden := Failure{Reason: v1alpha1.ForgeReasonForbidden, Permanent: true, Message: "403 Resource not accessible"}
	var list []v1alpha1.ForgeErrorSummary
	for i := range 15000 {
		at := t0.Add(time.Duration(i) * time.Second)
		Tally(&list, v1alpha1.ForgeOpListAlerts, fmt.Sprintf("acme/repo-%d", i), forbidden, at)
	}
	if len(list) != 1 {
		t.Fatalf("entries = %d, want 1", len(list))
	}
	s := list[0]
	if s.Count != 15000 || len(s.Samples) != v1alpha1.MaxForgeErrorSamples {
		t.Errorf("count %d, %d samples; want 15000 and %d", s.Count, len(s.Samples), v1alpha1.MaxForgeErrorSamples)
	}
	if !s.FirstFailedAt.Time.Equal(t0) || !s.LastFailedAt.Time.Equal(t0.Add(14999*time.Second)) {
		t.Errorf("window %v..%v, want the first and the last failure", s.FirstFailedAt, s.LastFailedAt)
	}
	if !s.Permanent || s.Samples[0] != "acme/repo-0" || s.Message != forbidden.Message {
		t.Errorf("entry = %+v, want the first failure's message and object", s)
	}
	if !strings.Contains(s.Hint, "security events: read") || !strings.Contains(s.Hint, "backfill again") {
		t.Errorf("hint = %q, want the alert permission and how to try again", s.Hint)
	}
	if got := v1alpha1.ForgeErrorCount(list); got != 15000 {
		t.Errorf("ForgeErrorCount() = %d, want 15000", got)
	}
}

// Each (operation, reason) gets its own entry, up to the list cap; a
// sample is kept once, and a long one is cut to the CRD's limit.
func TestTallyKeysAndCaps(t *testing.T) {
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	var list []v1alpha1.ForgeErrorSummary
	gone := Failure{Reason: v1alpha1.ForgeReasonGone, Permanent: true}
	Tally(&list, v1alpha1.ForgeOpReopenAlert, "acme/api alert 7", gone, now)
	Tally(&list, v1alpha1.ForgeOpReopenAlert, "acme/api alert 7", gone, now)
	Tally(&list, v1alpha1.ForgeOpDeleteIssue, "acme/api#12", Failure{}, now)
	if len(list) != 2 {
		t.Fatalf("entries = %+v, want one per operation", list)
	}
	if list[0].Count != 2 || len(list[0].Samples) != 1 {
		t.Errorf("reopen entry = %+v, want 2 failures and one sample", list[0])
	}
	if d := list[1]; d.Reason != v1alpha1.ForgeReasonUnavailable || d.Permanent ||
		!strings.Contains(d.Hint, "whole retry window") || !strings.Contains(d.Hint, "by hand") {
		t.Errorf("unclassified entry = %+v, want Unavailable with the exhausted, by-hand hint", d)
	}
	for i := range 2 * v1alpha1.MaxForgeErrorSummaries {
		Tally(&list, fmt.Sprintf("op %d", i), strings.Repeat("x", 300), Failure{Reason: v1alpha1.ForgeReasonInvalid}, now)
	}
	if len(list) != v1alpha1.MaxForgeErrorSummaries {
		t.Errorf("entries = %d, want the %d cap", len(list), v1alpha1.MaxForgeErrorSummaries)
	}
	if got := len(list[2].Samples[0]); got > maxSample {
		t.Errorf("sample is %d bytes, want at most %d", got, maxSample)
	}
}

// The hints say how to try each kind of operation again.
func TestHintFollowsTheOperation(t *testing.T) {
	for _, tt := range []struct {
		reason, op, want string
	}{
		{v1alpha1.ForgeReasonArchived, v1alpha1.ForgeOpPush, "hand the finding off"},
		{v1alpha1.ForgeReasonArchived, v1alpha1.ForgeOpListAlerts, "request the backfill again"},
		{v1alpha1.ForgeReasonForbidden, v1alpha1.ForgeOpReopenAlert, "security events: write"},
		{v1alpha1.ForgeReasonForbidden, v1alpha1.ForgeOpPush, "contents: write"},
		{v1alpha1.ForgeReasonGone, v1alpha1.ForgeOpFetchAlert, "secret scanning turned off"},
		{v1alpha1.ForgeReasonNotFound, v1alpha1.ForgeOpOpenIssue, "then retry."},
	} {
		if got := Hint(tt.reason, tt.op, false); !strings.Contains(got, tt.want) {
			t.Errorf("Hint(%s, %q) = %q, want it to say %q", tt.reason, tt.op, got, tt.want)
		}
	}
}
