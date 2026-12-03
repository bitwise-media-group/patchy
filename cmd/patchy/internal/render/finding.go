// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package render

import (
	"fmt"
	"slices"
	"strings"
	"time"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/printer"
	"github.com/bitwise-media-group/patchy/internal/action"
	"github.com/bitwise-media-group/patchy/internal/problem"
)

// FindingDetail renders everything known about one finding. spend is the
// cross-attempt total, which lives on the child runs rather than the finding.
// The caller queries it and passes it in, so this package performs no I/O.
func FindingDetail(d *printer.Doc, f *v1alpha1.Finding, now time.Time, spend string) {
	d.Section(fmt.Sprintf("Finding %s", f.Name)).
		Field("Title", f.Spec.Title).
		Field("Advisories", strings.Join(f.Spec.Advisories, ", ")).
		Field("Rule", f.Spec.RuleID).
		Field("Source", f.Spec.Source).
		Field("Severity", string(f.Spec.Severity)).
		Field("Priority", string(f.Status.Priority)).
		Field("Phase", string(f.Status.Phase)).
		Field("Age", Age(f.CreationTimestamp.Time, now))
	if r := f.Spec.Repository; r != nil {
		d.Field("Repository", r.Name).Field("Branch", r.DefaultBranch)
	}
	if f.Spec.Suspend {
		d.Field("Suspended", "yes")
	}
	problems := problem.Of(f)
	if !slices.ContainsFunc(problems, func(p problem.Problem) bool { return p.Kind == problem.KindFailure }) {
		// An attempt failed and another is due: not a problem yet.
		d.Field("Last failure", f.Status.LastFailureReason)
	}
	FindingProblems(d, f.Name, problems, now)

	d.Section("Actions available").
		Field("Now", strings.Join(action.Available(f, now), ", "))
	if a := f.Spec.Approval; a != nil {
		d.Fieldf("Approved by", "%s at %s", a.By, Timestamp(&a.At, now))
	}
	if r := f.Spec.Retry; r != nil {
		d.Fieldf("Retry requested", "%s at %s", r.By, Timestamp(&r.At, now))
	}
	if e := f.Spec.Expedite; e != nil {
		d.Fieldf("Expedited by", "%s at %s", e.By, Timestamp(&e.At, now))
	}

	d.Section("Timeline").
		Field("First observed", Timestamp(f.Status.FirstObservedAt, now)).
		Field("Accumulates until", Timestamp(f.Status.AccumulateUntil, now)).
		Field("Completed", Timestamp(f.Status.CompletedAt, now))
	for _, pt := range f.Status.PhaseTimes {
		d.Field(string(pt.Phase), Timestamp(&pt.At, now))
	}

	d.Section("Ownership").Field("Owners", strings.Join(f.Status.Owners, ", "))
	for _, e := range f.Status.Enrichments {
		d.Fieldf(e.Enhancer, "%s", attrs(e.Attributes))
	}

	FindingTracking(d, f, now)

	d.Section("Runs").
		Fieldf("Attempts", "%d investigation, %d remediation",
			f.Status.Attempts.Investigation, f.Status.Attempts.Remediation)
	if inv := f.Status.Investigation; inv != nil {
		d.Fieldf("Investigation", "%s (attempt %d) verdict %s confidence %s",
			inv.Name, inv.Attempt, Dash(string(inv.Recommendation)), Dash(inv.Confidence))
	}
	if rem := f.Status.Remediation; rem != nil {
		d.Fieldf("Remediation", "%s (attempt %d) success=%t branch %s",
			rem.Name, rem.Attempt, rem.Success, Dash(rem.Branch))
	}
	if ar := f.Status.ActiveRun; ar != nil {
		d.Fieldf("Running now", "%s %s", ar.Kind, ar.Name)
	}
	d.Field("Spend", spend)

	d.Section("Alerts")
	for _, a := range f.Spec.Alerts {
		d.Fieldf(a.ID, "%s", locations(a))
	}
	if f.Spec.OverflowAlerts > 0 {
		d.Fieldf("Not shown", "%d more alerts past the accumulation cap", f.Spec.OverflowAlerts)
	}
}

// FindingSummary renders the header `review` puts above the agent reports:
// enough to know which finding this is, and where its human artefacts live.
func FindingSummary(d *printer.Doc, f *v1alpha1.Finding) {
	d.Section(fmt.Sprintf("Finding %s", f.Name)).
		Field("Title", f.Spec.Title).
		Field("Advisories", strings.Join(f.Spec.Advisories, ", ")).
		Field("Phase", string(f.Status.Phase)).
		Field("Severity", string(f.Spec.Severity)).
		Field("Priority", string(f.Status.Priority))
	if t := f.Status.Tracking; t != nil {
		d.Field("Issue", t.URL)
	}
	if pr := f.Status.PullRequest; pr != nil {
		d.Field("Pull request", pr.URL)
	}
}

// FindingTracking renders the projected tracking item and the remediation pull
// request.
func FindingTracking(d *printer.Doc, f *v1alpha1.Finding, now time.Time) {
	d.Section("Tracking")
	if t := f.Status.Tracking; t != nil {
		d.Fieldf("Issue", "#%d %s", t.IssueNumber, t.URL).Field("State", t.State)
	}
	if pr := f.Status.PullRequest; pr != nil {
		d.Fieldf("Pull request", "#%d %s", pr.Number, pr.URL).
			Field("State", pr.State).
			Field("Merged", Timestamp(pr.MergedAt, now))
	}
}

// FindingProblems renders what is wrong with a finding (internal/problem),
// worded as the status page words it: why it stopped, then each forge
// request that waits for `patchy retry finding`, then each patchy still
// retries by itself.
func FindingProblems(d *printer.Doc, name string, problems []problem.Problem, now time.Time) {
	Problems(d, problems, now, "`patchy retry finding "+name+"`")
}

// Problems renders a list of problems (internal/problem) on any object, one
// section each. retry names the command that resumes a blocked request; a
// skipped problem lists how many objects it covers and some of their names.
func Problems(d *printer.Doc, problems []problem.Problem, now time.Time, retry string) {
	for _, p := range problems {
		d.Section("Problem: "+p.Title).
			Field("Code", p.Code).
			Field("Message", p.Message).
			Field("Fix", p.Hint).
			Field("Run", p.Run)
		switch p.State {
		case problem.StateBlocked:
			d.Fieldf("Attempts", "%d since %s", p.Attempts, Timestamp(p.Since, now)).
				Field("State", "stopped retrying: fix the cause, then "+retry)
		case problem.StateRetrying:
			if p.Attempts > 0 {
				d.Fieldf("Attempts", "%d since %s", p.Attempts, Timestamp(p.Since, now))
			}
			if p.RetryAt != nil {
				d.Field("State", "retrying "+Timestamp(p.RetryAt, now))
			} else {
				d.Field("State", "retrying")
			}
		case problem.StateSkipped:
			d.Field("Since", Timestamp(p.Since, now))
			if len(p.Objects) > 0 {
				objects := strings.Join(p.Objects, ", ")
				if more := int(p.Count) - len(p.Objects); more > 0 {
					objects += fmt.Sprintf(" and %d more", more)
				}
				d.Field("Objects", objects)
			}
		case problem.StateStopped:
		}
	}
}

// FindingURL is a finding's human destination: its tracking issue.
func FindingURL(f *v1alpha1.Finding) string {
	if t := f.Status.Tracking; t != nil {
		return t.URL
	}
	return ""
}

// locations renders an alert's source locations compactly.
func locations(a v1alpha1.Alert) string {
	if len(a.Locations) == 0 {
		return a.URL
	}
	parts := make([]string, 0, len(a.Locations))
	for _, l := range a.Locations {
		if l.StartLine > 0 {
			parts = append(parts, fmt.Sprintf("%s:%d", l.Path, l.StartLine))
			continue
		}
		parts = append(parts, l.Path)
	}
	return strings.Join(parts, ", ")
}

// attrs renders an enrichment's attribute map in sorted order, so two runs of
// `describe` agree.
func attrs(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", k, m[k]))
	}
	return strings.Join(parts, " ")
}
