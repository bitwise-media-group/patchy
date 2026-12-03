// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package problem

import (
	"fmt"
	"slices"
	"strings"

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
	// KindForge: a forge request keeps failing (status.forgeErrors), or
	// failed for a set of objects (a ForgeErrorSummary).
	KindForge Kind = "forge"
	// KindError: a step failed, and all patchy kept is its message (a
	// redelivery sweep, a backfill walk).
	KindError Kind = "error"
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
	// StateStopped: the work itself stopped (a Failed or HandedOff finding,
	// a Failed backfill), and needs a person: a retry, a recheck, a new
	// request, or a decision.
	StateStopped State = "stopped"
	// StateSkipped: patchy gave up on some objects and finished the rest:
	// the repositories a backfill could not list, the issues a demo reset
	// could not remove. Count and Objects say which.
	StateSkipped State = "skipped"
)

// The stages beside the pipeline stages internal/failure names.
const (
	// StageTracking is the tracking issue and alert write-back.
	StageTracking failure.Stage = "tracking"
	// StageDelivery is receiving webhook deliveries: the redelivery sweep.
	StageDelivery failure.Stage = "delivery"
	// StageBackfill is a backfill walk.
	StageBackfill failure.Stage = "backfill"
	// StageReset is the demo reset.
	StageReset failure.Stage = "reset"
)

// Problem is one thing wrong with a finding, an Integration or a backfill.
type Problem struct {
	Kind  Kind
	State State
	// Stage is the part of the pipeline it belongs to: repository,
	// tracking, investigation, remediation or review on a finding; delivery,
	// backfill or reset on an Integration or a BackfillRequest.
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
	// Count is how many objects' requests failed, for a problem that covers
	// many (a ForgeErrorSummary); zero otherwise.
	Count int32
	// Objects names some of them ("acme/api", "acme/api#12"), at most
	// v1alpha1.MaxForgeErrorSamples.
	Objects []string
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

// Summaries turns tallies of failed objects (v1alpha1.ForgeErrorSummary)
// into problems in stage, one per entry. Patchy does not retry those
// objects by itself, so each is skipped work: the rest of the walk or the
// reset went ahead.
func Summaries(list []v1alpha1.ForgeErrorSummary, stage failure.Stage) []Problem {
	if len(list) == 0 {
		return nil
	}
	out := make([]Problem, 0, len(list))
	for i := range list {
		out = append(out, fromSummary(&list[i], stage))
	}
	return out
}

func fromSummary(s *v1alpha1.ForgeErrorSummary, stage failure.Stage) Problem {
	return Problem{
		Kind: KindForge, State: StateSkipped, Stage: stage, Operation: s.Operation,
		Title: summaryTitle(s.Operation, s.Count) + ": " + reasonPhrase(s.Reason),
		Code:  s.Reason, Message: s.Message, Hint: s.Hint,
		Since: s.FirstFailedAt.DeepCopy(), Count: s.Count, Objects: slices.Clone(s.Samples),
	}
}

// summaryTitle says what failed for how many objects: "Couldn't list the
// alerts of 12 repositories", "Couldn't delete 1 tracking issue".
func summaryTitle(op string, n int32) string {
	count := func(one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	switch op {
	case v1alpha1.ForgeOpListAlerts:
		return "Couldn't list the alerts of " + count("repository", "repositories")
	case v1alpha1.ForgeOpFetchAlert:
		return "Couldn't fetch " + count("alert", "alerts")
	case v1alpha1.ForgeOpDeleteIssue:
		return "Couldn't delete " + count("tracking issue", "tracking issues")
	case v1alpha1.ForgeOpCloseIssue:
		return "Couldn't close " + count("tracking issue", "tracking issues")
	case v1alpha1.ForgeOpReopenAlert:
		return "Couldn't reopen " + count("alert", "alerts")
	}
	return "Couldn't " + op + " for " + count("object", "objects")
}

// OfIntegration lists what is wrong with an Integration's own work: the
// redelivery sweep failing, a demo reset retrying, or what the last reset
// left behind. Nil when nothing is. Its backfills are reported per
// BackfillRequest (OfBackfill).
func OfIntegration(integ *v1alpha1.Integration) []Problem {
	out := ofReset(integ.Status.Reset)
	if red := integ.Status.Redelivery; red != nil && red.Error != "" {
		out = append(out, Problem{
			Kind: KindError, State: StateRetrying, Stage: StageDelivery,
			Title:   "Couldn't sweep for failed webhook deliveries",
			Message: red.Error,
			Hint: "Failed deliveries are not redelivered while the sweep fails. Check the Integration's " +
				"credential and the App's webhook settings; the sweep runs again on the next check.",
			Since: red.LastSweepAt.DeepCopy(),
		})
	}
	return out
}

// ofReset lists a demo reset's problems: while it retries, the last pass's
// temporary failures (and a cluster failure); once finished, what it left
// behind.
func ofReset(st *v1alpha1.ResetStatus) []Problem {
	if st == nil {
		return nil
	}
	if st.CompletedAt != nil {
		return Summaries(st.LeftOver, StageReset)
	}
	var out []Problem
	for _, p := range Summaries(st.Retrying, StageReset) {
		p.State, p.RetryAt, p.Attempts = StateRetrying, st.RetryAt.DeepCopy(), st.Attempts
		p.Title = strings.Replace(p.Title, "Couldn't", "Reset retrying: couldn't", 1)
		out = append(out, p)
	}
	if st.Error != "" {
		out = append(out, Problem{
			Kind: KindError, State: StateRetrying, Stage: StageReset,
			Title: "Reset retrying: couldn't clear the pipeline resources", Message: st.Error,
			Attempts: st.Attempts, Since: st.StartedAt.DeepCopy(), RetryAt: st.RetryAt.DeepCopy(),
		})
	}
	return out
}

// OfBackfill lists what is wrong with a backfill request: why its walk
// failed or is being retried, or the last alert that would not ingest, then
// the repositories it skipped. Nil when nothing is.
func OfBackfill(b *v1alpha1.BackfillRequest) []Problem {
	st := &b.Status
	out := backfillError(st)
	return append(out, Summaries(st.Skipped, StageBackfill)...)
}

// backfillError turns a backfill's status.error into a problem, by phase.
func backfillError(st *v1alpha1.BackfillRequestStatus) []Problem {
	if st.Error == "" {
		return nil
	}
	p := Problem{Kind: KindError, Stage: StageBackfill, Message: st.Error, Attempts: st.Attempts}
	switch st.Phase {
	case v1alpha1.BackfillFailed:
		p.State, p.Title = StateStopped, "Backfill failed"
		p.Hint = "Fix the cause, then request the backfill again."
		p.Since = st.CompletedAt.DeepCopy()
	case v1alpha1.BackfillComplete:
		p.State, p.Title = StateSkipped, "Some listed alerts would not ingest"
		p.Hint = "The walk finished; this is the last ingest failure. The controller log names each one."
		p.Since = st.CompletedAt.DeepCopy()
	case v1alpha1.BackfillDenied:
		// The operator's reason, not a failure.
		return nil
	default:
		p.State, p.Title = StateRetrying, "Backfill waiting to run"
		if st.Attempts > 0 {
			p.Title = "Backfill walk failed"
		}
		p.Since = st.LastAttemptAt.DeepCopy()
	}
	return []Problem{p}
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
	case v1alpha1.ForgeOpFetchAlert:
		return StageDelivery
	case v1alpha1.ForgeOpListAlerts:
		return StageBackfill
	case v1alpha1.ForgeOpDeleteIssue, v1alpha1.ForgeOpCloseIssue, v1alpha1.ForgeOpReopenAlert:
		return StageReset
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
