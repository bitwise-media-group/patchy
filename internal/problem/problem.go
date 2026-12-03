// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package problem

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/failure"
)

// Kind says where a problem comes from.
type Kind string

// The kinds of problem.
const (
	// KindFailure: the finding stopped (internal/failure).
	KindFailure Kind = "failure"
	// KindForge: a forge request keeps failing (status.forgeErrors).
	KindForge Kind = "forge"
)

// State says what happens next.
type State string

// The states a problem can be in.
const (
	// StateRetrying: patchy retries by itself, with backoff.
	StateRetrying State = "retrying"
	// StateBlocked: patchy stopped retrying a step; the finding keeps its
	// phase until someone fixes the cause and uses Retry.
	StateBlocked State = "blocked"
	// StateStopped: the finding itself stopped (Failed or HandedOff), and
	// needs a person: a retry, a recheck, or a decision.
	StateStopped State = "stopped"
)

// StageTracking is the stage of the tracking issue and alert write-back,
// beside the pipeline stages internal/failure names.
const StageTracking failure.Stage = "tracking"

// Problem is one thing wrong with a finding.
type Problem struct {
	Kind  Kind
	State State
	// Stage is the part of the pipeline it belongs to: repository,
	// tracking, investigation, remediation or review.
	Stage failure.Stage
	// Operation is the forge operation that fails (v1alpha1.ForgeOp*);
	// empty for a failure.
	Operation string
	// Title says what went wrong in one line: "Couldn't push the fix: a
	// ruleset or branch protection rejected it", "Remediation failed on
	// attempt 2".
	Title string
	// Code is the machine reason: a forge reason (RuleViolation) or a run
	// outcome code (commit_failed, no_repository).
	Code string
	// Message is the detail in the forge's or the run's own words.
	Message string
	// Hint says what a person can do about it.
	Hint string
	// Run names the failed Investigation or Remediation child, if any.
	Run string
	// Attempts is how many times a forge request has failed in a row.
	Attempts int32
	// Since is when a forge request first failed.
	Since *metav1.Time
	// RetryAt is when patchy retries a forge request by itself.
	RetryAt *metav1.Time
	// StalledAt is when patchy stopped retrying a blocked forge request; a
	// retry requested after it resumes the request.
	StalledAt *metav1.Time
}

// Of lists what is wrong with f: why it stopped, then each forge request
// that is blocked, then each that patchy is still retrying. Nil when nothing
// is.
func Of(f *v1alpha1.Finding) []Problem {
	var out []Problem
	if d := failure.Describe(f); d != nil {
		out = append(out, fromFailure(d))
	}
	for _, blocked := range []bool{true, false} {
		for i := range f.Status.ForgeErrors {
			if e := &f.Status.ForgeErrors[i]; e.Stalled() == blocked {
				out = append(out, fromForgeError(e))
			}
		}
	}
	return out
}

// Blocked reports whether any of ps waits for a human retry.
func Blocked(ps []Problem) bool {
	for _, p := range ps {
		if p.State == StateBlocked {
			return true
		}
	}
	return false
}

func fromFailure(d *failure.Failure) Problem {
	return Problem{
		Kind: KindFailure, State: StateStopped, Stage: d.Stage,
		Title: failureTitle(d), Code: d.Outcome, Message: d.Message, Hint: failureHint(d), Run: d.Run,
	}
}

func failureTitle(d *failure.Failure) string {
	switch d.Stage {
	case failure.StageRepository:
		if d.Outcome == "artifact_stalled" {
			return "Couldn't fetch the repository"
		}
		return "No repository to work on"
	case failure.StageReview:
		return "Pull request closed without merging"
	case failure.StageInvestigation, failure.StageRemediation:
		s := "Investigation failed"
		if d.Stage == failure.StageRemediation {
			s = "Remediation failed"
		}
		if d.Attempt > 0 {
			s += fmt.Sprintf(" on attempt %d", d.Attempt)
		}
		return s
	}
	return "Failed"
}

// failureHint says what a person can do about a stopped finding. The
// gate's hand-offs depend on why it found no repository to work on.
func failureHint(d *failure.Failure) string {
	switch d.Stage {
	case failure.StageRepository:
		switch d.Outcome {
		case "no_repository":
			return "Use Recheck to look for the finding's repository again, naming it if you know it."
		case "no_forge_match":
			return "No Forge covers this repository: add one, or widen a Forge's filters to match it."
		case "ambiguous":
			return "More than one Forge matches this repository equally: make one Forge's filters more specific."
		}
		return ""
	case failure.StageInvestigation:
		return "Fix the cause, then use Retry to start a new investigation."
	case failure.StageRemediation:
		return "Fix the cause, then use Retry to queue a new remediation."
	case failure.StageReview:
		return "Use Retry to queue a new remediation, or close the tracking issue if the fix is not wanted."
	}
	return ""
}

func fromForgeError(e *v1alpha1.ForgeError) Problem {
	p := Problem{
		Kind: KindForge, State: StateRetrying, Stage: operationStage(e.Operation), Operation: e.Operation,
		Title: "Couldn't " + e.Operation + ": " + reasonPhrase(e.Reason), Code: e.Reason,
		Message: e.Message, Hint: e.Hint, Attempts: e.Attempts, Since: e.FirstFailedAt.DeepCopy(),
	}
	if e.Stalled() {
		p.State, p.StalledAt = StateBlocked, e.StalledAt.DeepCopy()
	} else {
		p.RetryAt = e.RetryAt.DeepCopy()
	}
	return p
}

// operationStage places a forge operation in the pipeline.
func operationStage(op string) failure.Stage {
	switch op {
	case v1alpha1.ForgeOpFetchRepository:
		return failure.StageRepository
	case v1alpha1.ForgeOpResolveAlerts, v1alpha1.ForgeOpOpenIssue, v1alpha1.ForgeOpUpdateIssue:
		return StageTracking
	case v1alpha1.ForgeOpPush, v1alpha1.ForgeOpPullRequest:
		return failure.StageRemediation
	}
	return ""
}

// reasonPhrase says, in a phrase, why a forge request failed.
func reasonPhrase(reason string) string {
	switch reason {
	case v1alpha1.ForgeReasonUnauthorized:
		return "the forge rejected patchy's credential"
	case v1alpha1.ForgeReasonForbidden:
		return "patchy lacks the permission"
	case v1alpha1.ForgeReasonNotInstalled:
		return "the App is not installed on the repository"
	case v1alpha1.ForgeReasonNotFound:
		return "the forge could not find it"
	case v1alpha1.ForgeReasonGone:
		return "it was deleted or turned off"
	case v1alpha1.ForgeReasonArchived:
		return "the repository is archived"
	case v1alpha1.ForgeReasonRuleViolation:
		return "a ruleset or branch protection rejected it"
	case v1alpha1.ForgeReasonInvalid:
		return "the forge rejected the request"
	case v1alpha1.ForgeReasonUnavailable:
		return "the forge is unavailable"
	}
	return reason
}
