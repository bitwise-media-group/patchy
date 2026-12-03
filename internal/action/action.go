// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package action

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// Verbs the human-action surface understands. They are custom RBAC verbs:
// the per-finding ones on findings.patchy.bitwisemedia.uk, the
// integration-scoped ones on integrations.patchy.bitwisemedia.uk. The API
// server treats them as plain strings, so granting one confers exactly one
// action.
const (
	// VerbApprove releases the breaking-change hold and revives handed-off
	// findings.
	VerbApprove = "approve"
	// VerbRetry recovers a Failed finding to the state it failed from, or
	// resumes a forge operation that stalled (status.forgeErrors).
	VerbRetry = "retry"
	// VerbRecheck sends a finding handed off for want of a repository back
	// to have one looked for again, optionally naming it.
	VerbRecheck = "recheck"
	// VerbExpedite skips the waiting stages: the accumulation window, the
	// minimum age, and queue position.
	VerbExpedite = "expedite"
	// VerbSuspend pauses pipeline progress for a finding.
	VerbSuspend = "suspend"
	// VerbResume lifts a suspension.
	VerbResume = "resume"
	// VerbBackfill lists an integration's pre-existing open alerts (the ones
	// that predate webhook coverage) into findings. Integration-scoped.
	VerbBackfill = "backfill"
	// VerbReplay redelivers the webhook delivery log (integration-scoped
	// demo tooling).
	VerbReplay = "replay"
	// VerbReset deletes every pipeline resource in the namespace
	// (integration-scoped demo tooling).
	VerbReset = "reset"
)

// ActionVerbs lists the per-finding verbs in the order clients present them.
var ActionVerbs = []string{VerbApprove, VerbRetry, VerbRecheck, VerbExpedite, VerbSuspend, VerbResume}

// AdminVerbs lists the demo-tooling verbs the status page's user menu
// surfaces, resolved on integrations.
var AdminVerbs = []string{VerbReplay, VerbReset}

// IntegrationVerbs lists every integration-scoped verb, in the order
// clients present them. All are checked on
// integrations.patchy.bitwisemedia.uk, the same resource the admission
// policy's authorizer names. That keeps the CLI/status-server
// SubjectAccessReviews and the server-side enforcement in agreement.
var IntegrationVerbs = []string{VerbBackfill, VerbReplay, VerbReset}

// The maintainer verbs. Each stands in for a base verb, scoped to the
// repositories where the caller's linked GitHub identity is admin or
// maintain. Only the status server can honour them, because only it can
// present the GitHub link. A direct API write still needs the base verb, so a
// scoped grant on its own permits nothing outside the status page.
const (
	// VerbBackfillMaintained is backfill (on integrations), for maintained
	// repositories only.
	VerbBackfillMaintained = "backfill-maintained"
	// VerbApproveMaintained is approve (on findings), for findings on
	// maintained repositories only.
	VerbApproveMaintained = "approve-maintained"
	// VerbExpediteMaintained is expedite (on findings), for findings on
	// maintained repositories only.
	VerbExpediteMaintained = "expedite-maintained"
)

// Resources the custom verbs are checked on.
const (
	ResourceFindings     = "findings"
	ResourceIntegrations = "integrations"
)

// MaintainedVerb maps one scoped verb onto the base verb it stands in for.
// The state-machine checks stay with the base verb: Apply and Available run
// with Base; the scoped verb only changes who may act.
type MaintainedVerb struct {
	// Verb is the scoped RBAC verb.
	Verb string
	// Base is the verb it stands in for.
	Base string
	// Resource is where the scoped verb is granted.
	Resource string
}

// MaintainedVerbs lists the scoped verbs in the order clients present them.
var MaintainedVerbs = []MaintainedVerb{
	{Verb: VerbBackfillMaintained, Base: VerbBackfill, Resource: ResourceIntegrations},
	{Verb: VerbApproveMaintained, Base: VerbApprove, Resource: ResourceFindings},
	{Verb: VerbExpediteMaintained, Base: VerbExpedite, Resource: ResourceFindings},
}

// MaintainedFor returns the scoped verb standing in for base, if any.
func MaintainedFor(base string) (MaintainedVerb, bool) {
	for _, m := range MaintainedVerbs {
		if m.Base == base {
			return m, true
		}
	}
	return MaintainedVerb{}, false
}

// Errors Apply returns. Callers map them onto their own vocabulary: the status
// server turns ErrUnavailable into a 403 and ErrUnknownVerb into a 404; the CLI
// turns them into exit codes.
var (
	// ErrUnavailable reports that the verb is real but the finding's current
	// state has no use for it.
	ErrUnavailable = errors.New("action is not available in this phase")
	// ErrUnknownVerb reports a verb outside ActionVerbs.
	ErrUnknownVerb = errors.New("unknown action verb")
	// ErrBadRepository reports a repository a user named that is neither
	// owner/name nor a repository URL.
	ErrBadRepository = errors.New("invalid repository")
)

// Apply records verb on f as user at time now, mutating f's spec only. A
// human action never writes status and never moves a phase itself. The
// phase-owning controller observes the spec change and performs the
// transition, which keeps every phase edge single-writer.
//
// changed reports whether f was actually modified. An action whose effect is
// already recorded returns (false, nil): callers skip the write rather than
// churning resourceVersion. note is recorded on approvals and ignored by every
// other verb.
//
// Callers running under conflict retry must call Apply again after every
// re-Get, so the gating is re-evaluated against fresh state.
func Apply(f *v1alpha1.Finding, verb, user, note string, now time.Time) (changed bool, err error) {
	switch verb {
	case VerbSuspend:
		if f.Spec.Suspend {
			return false, nil
		}
		// A terminal finding has no progress left to pause.
		if v1alpha1.Terminal(f.Status.Phase) {
			return false, ErrUnavailable
		}
		f.Spec.Suspend = true

	case VerbResume:
		if !f.Spec.Suspend {
			return false, nil
		}
		f.Spec.Suspend = false

	case VerbApprove:
		return approve(f, user, note, now)

	case VerbRetry:
		// A retry recovers a Failed finding, or resumes a forge operation
		// patchy stopped retrying (status.forgeErrors) once its cause is
		// fixed.
		if !v1alpha1.RetryAvailable(f) {
			return false, ErrUnavailable // not Failed or stalled, or no recoverable history
		}
		if v1alpha1.RetryPending(f) {
			return false, nil // a fresh retry is already pending consumption
		}
		f.Spec.Retry = &v1alpha1.ActionRequest{By: user, At: metav1.NewTime(now)}

	case VerbRecheck:
		return Recheck(f, user, nil, now)

	case VerbExpedite:
		if f.Spec.Expedite != nil {
			return false, nil // expedite is standing; first request wins
		}
		if !expeditable(f.Status.Phase) {
			return false, ErrUnavailable
		}
		f.Spec.Expedite = &v1alpha1.ActionRequest{By: user, At: metav1.NewTime(now)}

	default:
		return false, ErrUnknownVerb
	}
	return true, nil
}

// approve records an approval: it releases an AwaitingApproval hold, or
// revives a hand-off into the queue.
func approve(f *v1alpha1.Finding, user, note string, now time.Time) (bool, error) {
	phase := f.Status.Phase
	if phase != v1alpha1.PhaseAwaitingApproval && phase != v1alpha1.PhaseHandedOff {
		return false, ErrUnavailable
	}
	// Reviving a hand-off re-queues its remediation, which needs a repository
	// and an investigation to work from. Without them the approval could never
	// take effect (remediation-controller's revivable gate), so it is not
	// offered; a finding handed off for want of a repository takes a recheck
	// instead.
	if phase == v1alpha1.PhaseHandedOff && (f.Spec.Repository == nil || f.Status.Investigation == nil) {
		return false, ErrUnavailable
	}
	// First approval wins, except on a HandedOff finding whose recorded
	// approval predates completion. That approval can never revive it (the
	// spawner requires approval newer than completedAt), so a fresh one
	// replaces it.
	if f.Spec.Approval != nil && !staleApproval(f) {
		return false, nil
	}
	f.Spec.Approval = &v1alpha1.Approval{By: user, At: metav1.NewTime(now), Note: note}
	return true, nil
}

// Recheck records a recheck on f as user at time now: context-controller
// re-runs the enhancer chain and returns the finding to Enhanced. A non-nil
// repo is the repository the user identified, pinned before the chain runs.
// Apply's VerbRecheck is this with no repository.
//
// Only a finding handed off because no repository was identified takes one.
// A recheck already pending is left alone unless repo names a different
// repository, which replaces it: the request is unconsumed, so the newer
// instruction is the one to act on.
func Recheck(f *v1alpha1.Finding, user string, repo *v1alpha1.FindingRepository, now time.Time) (bool, error) {
	if !v1alpha1.Recheckable(f) {
		return false, ErrUnavailable
	}
	if v1alpha1.RecheckRequested(f) && (repo == nil || sameRepository(f.Spec.Recheck.Repository, repo)) {
		return false, nil
	}
	f.Spec.Recheck = &v1alpha1.RecheckRequest{By: user, At: metav1.NewTime(now), Repository: repo}
	return true, nil
}

// sameRepository compares two repositories by URL, case-insensitively, as
// the forge does.
func sameRepository(a, b *v1alpha1.FindingRepository) bool {
	if a == nil || b == nil {
		return a == b
	}
	return strings.EqualFold(a.URL, b.URL)
}

// ParseRepository reads the repository a user names for a recheck: either
// "owner/name", meaning github.com, or the repository's https URL on any
// GitHub host ("https://github.example.com/owner/name", with or without
// ".git"). It checks the shape only. Whether patchy can reach the repository
// is decided later by the investigation gate's Forge resolution, the same as
// for a repository a scanner or enhancer names.
func ParseRepository(s string) (*v1alpha1.FindingRepository, error) {
	s = strings.TrimSpace(s)
	host, path := "github.com", s
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
			u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("%w: %q is not an https repository URL", ErrBadRepository, s)
		}
		host, path = strings.ToLower(u.Host), u.Path
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	owner, name, ok := strings.Cut(path, "/")
	if !ok || !validSegment(owner) || !validSegment(name) {
		return nil, fmt.Errorf("%w: %q is not owner/name or a repository URL", ErrBadRepository, s)
	}
	return &v1alpha1.FindingRepository{
		Type: v1alpha1.RepositoryTypeGitHub,
		URL:  "https://" + host + "/" + owner + "/" + name,
		Name: owner + "/" + name,
	}, nil
}

// repoSegment is one GitHub owner or repository name: letters, digits, and
// the punctuation GitHub allows.
var repoSegment = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// validSegment accepts one owner or name segment, never a path traversal.
func validSegment(s string) bool {
	return s != "." && s != ".." && repoSegment.MatchString(s)
}

// Available reports the verbs that would actually do something to f at time
// now, in ActionVerbs order. It probes Apply against a copy rather than
// re-stating the gates, so the two can never disagree.
//
// It answers "is there anything to do here", not "may this user do it". A
// caller still has to check its own grants.
func Available(f *v1alpha1.Finding, now time.Time) []string {
	var out []string
	for _, verb := range ActionVerbs {
		probe := f.DeepCopy()
		if changed, err := Apply(probe, verb, "", "", now); err == nil && changed {
			out = append(out, verb)
		}
	}
	return out
}

// expeditable reports the phases where an expedite still has waiting stages
// ahead of it to skip: everything up to and including Queued. A run already in
// flight (Remediating) or a PR under review gains nothing from it.
func expeditable(p v1alpha1.Phase) bool {
	switch p {
	case v1alpha1.PhaseOpened, v1alpha1.PhaseEnhanced, v1alpha1.PhaseInvestigating,
		v1alpha1.PhaseAwaitingApproval, v1alpha1.PhaseQueued:
		return true
	}
	return false
}

// staleApproval reports a HandedOff finding whose approval is too old to revive
// it: remediation-controller's revival gate requires the approval to be newer
// than status.completedAt.
func staleApproval(f *v1alpha1.Finding) bool {
	if f.Status.Phase != v1alpha1.PhaseHandedOff || f.Spec.Approval == nil {
		return false
	}
	done := f.Status.CompletedAt
	return done != nil && !f.Spec.Approval.At.After(done.Time)
}
