// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package failure

import (
	"fmt"
	"regexp"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// Stage names the part of the pipeline that failed.
type Stage string

// The stages a finding can stop in.
const (
	// StageRepository: the gate could not resolve a repository to work on
	// and handed the finding to humans.
	StageRepository Stage = "repository"
	// StageInvestigation: the investigation ran out of attempts, or failed in
	// a way another attempt cannot fix.
	StageInvestigation Stage = "investigation"
	// StageRemediation: the remediation ran out of attempts, or failed in a
	// way another attempt cannot fix.
	StageRemediation Stage = "remediation"
	// StageReview: the remediation's pull request was closed without being
	// merged.
	StageReview Stage = "review"
)

// Failure is why a finding stopped.
type Failure struct {
	Stage Stage
	// Run names the Investigation or Remediation child that failed; empty for
	// the repository and review stages.
	Run string
	// Attempt is the failed run's attempt ordinal; zero when there is no run.
	Attempt int32
	// Outcome is the run's outcome code (the envelope vocabulary, such as
	// commit_failed or timeout); empty when the failure has none.
	Outcome string
	// Message is the detail, without the outcome prefix.
	Message string
}

// outcomeCode matches an outcome code at the front of lastFailureReason.
var outcomeCode = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Describe returns why f stopped, or nil when f is not Failed or HandedOff or
// the edge that ended it was not a failure: a verdict hand-off, a tracking
// issue a human closed, or a finding with no phase history.
func Describe(f *v1alpha1.Finding) *Failure {
	st := &f.Status
	if st.Phase != v1alpha1.PhaseFailed && st.Phase != v1alpha1.PhaseHandedOff {
		return nil
	}
	prior, ok := priorPhase(st)
	if !ok {
		return nil
	}
	if st.Phase == v1alpha1.PhaseHandedOff {
		return handOff(f, prior)
	}
	switch prior {
	case v1alpha1.PhaseInvestigating:
		// A failed investigation leaves status.investigation alone (it keeps
		// the last verdict, if any), so the run comes from the attempt count
		// and the gate's naming.
		n := st.Attempts.Investigation
		out := &Failure{Stage: StageInvestigation, Attempt: n}
		if n > 0 {
			out.Run = fmt.Sprintf("%s-inv-%d", f.Name, n)
		}
		out.Outcome, out.Message = split(st.LastFailureReason)
		return out
	case v1alpha1.PhaseRemediating:
		out := &Failure{Stage: StageRemediation, Attempt: st.Attempts.Remediation}
		if out.Attempt > 0 {
			out.Run = fmt.Sprintf("%s-rem-%d", f.Name, out.Attempt)
		}
		out.Outcome, out.Message = split(st.LastFailureReason)
		if rem := st.Remediation; rem != nil {
			out.Run, out.Attempt = rem.Name, rem.Attempt
			if rem.Outcome != "" {
				out.Outcome = rem.Outcome
			}
		}
		return out
	case v1alpha1.PhaseInReview:
		msg := "the pull request was closed without being merged"
		if pr := st.PullRequest; pr != nil && pr.Number > 0 {
			msg = fmt.Sprintf("pull request #%d was closed without being merged", pr.Number)
		}
		return &Failure{Stage: StageReview, Message: msg}
	}
	return nil
}

// handOff explains a hand-off when the pipeline, not a human or a verdict,
// gave up: the gate parking a finding it can never resolve a repository for.
// Its reason is the ForgeResolved condition, which the gate writes in the
// same update, so it cannot be stale.
func handOff(f *v1alpha1.Finding, prior v1alpha1.Phase) *Failure {
	if prior != v1alpha1.PhaseEnhanced {
		return nil
	}
	for _, c := range f.Status.Conditions {
		if c.Type == v1alpha1.ConditionForgeResolved && c.Status == metav1.ConditionFalse {
			return &Failure{Stage: StageRepository, Outcome: reasonCode(c.Reason), Message: c.Message}
		}
	}
	return nil
}

// priorPhase is the phase the finding left when it entered its current one:
// the entry before the last in the append-only phase log.
func priorPhase(st *v1alpha1.FindingStatus) (v1alpha1.Phase, bool) {
	pts := st.PhaseTimes
	n := len(pts)
	if n < 2 || pts[n-1].Phase != st.Phase {
		return "", false
	}
	return pts[n-2].Phase, true
}

// split separates lastFailureReason's "outcome: message" form. A reason
// without an outcome code is all message.
func split(reason string) (outcome, message string) {
	code, rest, ok := strings.Cut(reason, ": ")
	if !ok || !outcomeCode.MatchString(code) {
		return "", reason
	}
	return code, rest
}

// reasonCode turns a condition reason (NoRepository) into the snake_case
// outcome vocabulary (no_repository), so every stage's code reads alike.
func reasonCode(reason string) string {
	var b strings.Builder
	for i, r := range reason {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Summary is a one-line, message-free account of the failure for places
// that must not repeat agent output verbatim, such as a public tracking issue:
// "the remediation failed on attempt 2: commit_failed".
func (f *Failure) Summary() string {
	switch f.Stage {
	case StageInvestigation, StageRemediation:
		s := "the " + string(f.Stage) + " failed"
		if f.Attempt > 0 {
			s += fmt.Sprintf(" on attempt %d", f.Attempt)
		}
		if f.Outcome != "" {
			s += ": " + f.Outcome
		}
		return s
	case StageReview, StageRepository:
		return f.Message
	}
	return ""
}
