// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package agentresult converts agent envelope payloads into the CRD status
// shapes. It is the one place the float-bearing wire format meets the
// no-float structural schemas. Both job controllers (investigation,
// remediation) use it so cost/confidence formatting and size caps never drift
// apart.
package agentresult

import (
	"strconv"
	"unicode/utf8"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/envelope"
	"github.com/bitwise-media-group/patchy/internal/model"
)

// OutcomePrepareFailed is the run outcome when the agent could not be given
// its workspace: the Job's pod ended before the agent container ran (the
// prepare init container could not fetch the repository artifact, or the pod
// was evicted or hit its deadline), or the Repository stalled before the Job
// could be created. The run fails within its attempt budget like any other.
const OutcomePrepareFailed = "prepare_failed"

// Size caps (bytes) for CRD string fields.
const (
	maxReport = 65536
	maxDetail = 4096
)

// FailedStage builds the stage to record for a run the controller is failing.
//
// When the agent reported a stage, that stage is kept and only the verdict is
// overwritten. A failed run still burned turns, tokens and money; dropping
// its accounting would blank the child's usage and leave the harness/model
// rollup scopes with nothing to key on. reported is nil only when no event
// arrived at all (a vanished or unparseable Job), and then the verdict is all
// there is to record.
func FailedStage(reported *envelope.Stage, outcome, detail string) envelope.Stage {
	st := envelope.Stage{}
	if reported != nil {
		st = *reported
	}
	st.Outcome = envelope.Outcome(outcome)
	st.Detail = detail
	return st
}

// FromStage maps an envelope stage onto the CRD stage result.
func FromStage(st *envelope.Stage) *v1alpha1.StageResult {
	return &v1alpha1.StageResult{
		Outcome:   string(st.Outcome),
		Harness:   st.Harness,
		Model:     st.Model,
		SessionID: st.SessionID,
		NumTurns:  int32(st.NumTurns),
		Usage: v1alpha1.UsageSummary{
			InputTokens:         int64(st.Usage.InputTokens),
			OutputTokens:        int64(st.Usage.OutputTokens),
			CacheReadTokens:     int64(st.Usage.CacheReadTokens),
			CacheCreationTokens: int64(st.Usage.CacheCreationTokens),
			CostUSD:             FormatCost(stageCost(st)),
		},
		ElapsedMilliseconds: int64(st.ElapsedSeconds * 1000),
		Detail:              TruncateDetail(st.Detail),
	}
}

// stageCost is the harness-reported cost, or a fallback priced from the token
// counts at the model's published rates when the harness reports none (codex
// reports tokens but not cost). Zero when neither is available.
func stageCost(st *envelope.Stage) float64 {
	if st.Usage.CostUSD > 0 {
		return st.Usage.CostUSD
	}
	// A pattern-tier (synthesized) model carries no pricing and prices to
	// zero below; it only ever runs on claude, which reports its own cost.
	m, ok := model.Lookup(st.Model)
	if !ok {
		return 0
	}
	priced := model.UsageCostUSD(m,
		st.Usage.InputTokens, st.Usage.CacheReadTokens, st.Usage.CacheCreationTokens, st.Usage.OutputTokens)
	if priced == nil {
		return 0
	}
	return *priced
}

// Analysis maps one envelope analysis dimension; nil when unassessed.
func Analysis(a envelope.AnalysisResult) *v1alpha1.Analysis {
	if a.Rating == "" {
		return nil
	}
	return &v1alpha1.Analysis{Rating: v1alpha1.Rating(a.Rating), Summary: TruncateDetail(a.Summary)}
}

// FormatCost renders a float cost as the CRD's decimal string (6 fractional
// digits, micro-USD precision); empty when unreported.
func FormatCost(f float64) string {
	if f <= 0 {
		return ""
	}
	return strconv.FormatFloat(f, 'f', 6, 64)
}

// FormatConfidence renders confidence as the CRD's decimal string; empty
// when out of range.
func FormatConfidence(f float64) string {
	if f < 0 || f > 1 {
		return ""
	}
	return strconv.FormatFloat(f, 'f', 4, 64)
}

// TruncateReport caps a report markdown for a CRD field.
func TruncateReport(s string) string { return truncate(s, maxReport) }

// TruncateDetail caps a short detail/summary for a CRD field.
func TruncateDetail(s string) string { return truncate(s, maxDetail) }

// truncate caps s at limit bytes on a rune boundary (the API server rejects
// invalid UTF-8).
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := s[:limit]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}
