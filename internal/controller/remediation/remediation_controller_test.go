// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package remediation

import (
	"context"
	"fmt"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/envelope"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/jobs"
	"github.com/bitwise-media-group/patchy/internal/kube"
	"github.com/bitwise-media-group/patchy/internal/transcript"
)

var crdClock = time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)

// queuedFinding is investigated and queued for remediation.
func queuedFinding(phase v1alpha1.Phase) *v1alpha1.Finding {
	return &v1alpha1.Finding{
		Name: "finding-aa-1", Namespace: "patchy", UID: "uid-1",
		Spec: v1alpha1.FindingSpec{
			IntegrationRef: v1alpha1.LocalObjectReference{Name: "gh"},
			Source:         "ghas",
			Advisories:     []string{"CVE-2026-0001"},
			Severity:       v1alpha1.LevelHigh,
			Repository: &v1alpha1.FindingRepository{
				Type: "github", URL: "https://github.com/acme/orders", Name: "acme/orders",
			},
		},
		Status: v1alpha1.FindingStatus{
			Phase: phase,
			Attempts: v1alpha1.AttemptCounts{
				Investigation: 1,
			},
			Investigation: &v1alpha1.InvestigationSummary{
				Name: "finding-aa-1-inv-1", Attempt: 1, Outcome: "ok",
				Recommendation: v1alpha1.RecommendationRemediate,
				Exploitability: v1alpha1.RatingHigh,
				Likelihood:     v1alpha1.RatingMedium,
				Impact:         v1alpha1.RatingCritical,
			},
			Tracking: &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7},
		},
	}
}

func invChild() *v1alpha1.Investigation {
	return &v1alpha1.Investigation{
		Name: "finding-aa-1-inv-1", Namespace: "patchy",
		Spec: v1alpha1.InvestigationSpec{
			FindingRef: v1alpha1.ObjectReference{Name: "finding-aa-1", UID: "uid-1"}, Attempt: 1,
		},
		Status: v1alpha1.InvestigationStatus{
			Phase:  v1alpha1.RunComplete,
			Report: "---\ninvestigation frontmatter\n---\nanalysis",
			RemediationParameters: &v1alpha1.AgentParameters{
				Model:    "anthropic/claude-sonnet-5",
				Estimate: &v1alpha1.AgentEstimate{MaxTurns: 40, TokenBudget: 200000},
			},
		},
	}
}

// TestSpawnerGrantsApprovedEstimate covers the one path where the estimate
// changes what a run may spend: over the automated budget, and approved by a
// human. That budget is an authorization line, so approving grants the
// estimate itself, bounded by the manual budget.
func TestSpawnerGrantsApprovedEstimate(t *testing.T) {
	tests := []struct {
		name       string
		estimate   *v1alpha1.AgentEstimate
		approved   bool
		wantTurns  int32
		wantBudget int64
	}{
		{"unapproved over-automated estimate does not raise the grant",
			&v1alpha1.AgentEstimate{MaxTurns: 140, TokenBudget: 700000}, false, 80, 400000},
		{"approved over-automated estimate is granted",
			&v1alpha1.AgentEstimate{MaxTurns: 140, TokenBudget: 700000}, true, 140, 700000},
		{"approval cannot exceed the manual budget",
			&v1alpha1.AgentEstimate{MaxTurns: 9000, TokenBudget: 90000000}, true, 240, 1200000},
		{"approval does not lower an under-automated estimate",
			&v1alpha1.AgentEstimate{MaxTurns: 5, TokenBudget: 100}, true, 80, 400000},
		{"no estimate at all still gets the automated budget", nil, true, 80, 400000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fnd := queuedFinding(v1alpha1.PhaseQueued)
			if tt.approved {
				fnd.Spec.Approval = &v1alpha1.Approval{By: "someone", At: metav1.Now()}
			}
			inv := invChild()
			inv.Status.RemediationParameters.Estimate = tt.estimate

			r, c := newSpawner(t, fnd, inv)
			spawnOnce(t, r)

			var rem v1alpha1.Remediation
			key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
			if err := c.Get(t.Context(), key, &rem); err != nil {
				t.Fatalf("Remediation not created: %v", err)
			}
			if rem.Spec.Parameters.MaxTurns != tt.wantTurns ||
				rem.Spec.Parameters.TokenBudget != tt.wantBudget {
				t.Errorf("grant = %d/%d, want %d/%d",
					rem.Spec.Parameters.MaxTurns, rem.Spec.Parameters.TokenBudget,
					tt.wantTurns, tt.wantBudget)
			}
		})
	}
}

func newSpawner(t *testing.T, objs ...client.Object) (*SpawnerReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(kube.Scheme()).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.Finding{}, &v1alpha1.Remediation{}).
		Build()
	return &SpawnerReconciler{
		Client:       c,
		Namespace:    "patchy",
		Enabled:      []string{"claude", "codex"},
		Allowlist:    []string{"anthropic/claude-sonnet-5", "anthropic/claude-opus-5", "openai/gpt-5.3-codex"},
		DefaultModel: "anthropic/claude-sonnet-5",

		AutoMaxTurns:      80,
		AutoTokenBudget:   400000,
		ManualMaxTurns:    240,
		ManualTokenBudget: 1200000,

		Now: func() time.Time { return crdClock },
	}, c
}

func spawnOnce(t *testing.T, r *SpawnerReconciler) {
	t.Helper()
	if _, err := r.Reconcile(t.Context(), ctrl.Request{
		Namespace: "patchy", Name: "finding-aa-1",
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

func findingNow(t *testing.T, c client.Client) *v1alpha1.Finding {
	t.Helper()
	var f v1alpha1.Finding
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1"}, &f); err != nil {
		t.Fatalf("Get finding: %v", err)
	}
	return &f
}

func TestSpawnerCreatesRemediation(t *testing.T) {
	r, c := newSpawner(t, queuedFinding(v1alpha1.PhaseQueued), invChild())
	spawnOnce(t, r)

	var rem v1alpha1.Remediation
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("Remediation not created: %v", err)
	}
	// severity high (0.3*2) + expl high (0.3*2.25) + like medium (0.2*1.5) +
	// impact critical (0.2*3) = 2.175 / 3 * 100 = 72.5 → 73
	if rem.Spec.Priority != 73 {
		t.Errorf("priority = %d, want 73", rem.Spec.Priority)
	}
	// The estimate is recorded but does not bind: an unapproved run is granted
	// the automated budget, never the (lower) prediction.
	if rem.Spec.Parameters.MaxTurns != 80 || rem.Spec.Parameters.TokenBudget != 400000 {
		t.Errorf("grant = %d/%d, want the automated budget 80/400000",
			rem.Spec.Parameters.MaxTurns, rem.Spec.Parameters.TokenBudget)
	}
	if est := rem.Spec.Parameters.Estimate; est == nil || est.MaxTurns != 40 || est.TokenBudget != 200000 {
		t.Errorf("estimate = %+v, want the investigation's 40/200000 recorded alongside the grant", est)
	}
	// The suggested model is allowlisted; its harness (claude) is resolved and
	// stamped so the launch knows which runner image/credential to use.
	if rem.Spec.Parameters.Model != "anthropic/claude-sonnet-5" || rem.Spec.Parameters.Harness != "claude" {
		t.Errorf("resolved params = %q/%q, want anthropic/claude-sonnet-5 on claude",
			rem.Spec.Parameters.Model, rem.Spec.Parameters.Harness)
	}
	if rem.Spec.InvestigationRef.Name != "finding-aa-1-inv-1" {
		t.Errorf("investigationRef = %+v", rem.Spec.InvestigationRef)
	}
	if got := findingNow(t, c).Status.Attempts.Remediation; got != 1 {
		t.Errorf("attempts.remediation = %d, want 1", got)
	}

	// Second pass is a no-op (attempt exists).
	spawnOnce(t, r)
	var list v1alpha1.RemediationList
	if err := c.List(t.Context(), &list, client.InNamespace("patchy")); err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Items) != 1 {
		t.Errorf("remediations = %d after re-reconcile, want 1", len(list.Items))
	}
}

// TestSpawnerResolvesCrossProviderHarness: an OpenAI model chosen by the
// investigation resolves to the codex harness, so the Remediation runs the
// codex runner image and credential.
func TestSpawnerResolvesCrossProviderHarness(t *testing.T) {
	inv := invChild()
	inv.Status.RemediationParameters.Model = "openai/gpt-5.3-codex"
	r, c := newSpawner(t, queuedFinding(v1alpha1.PhaseQueued), inv)
	spawnOnce(t, r)

	var rem v1alpha1.Remediation
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("Remediation not created: %v", err)
	}
	if rem.Spec.Parameters.Model != "openai/gpt-5.3-codex" || rem.Spec.Parameters.Harness != "codex" {
		t.Errorf("resolved params = %q/%q, want openai/gpt-5.3-codex on codex",
			rem.Spec.Parameters.Model, rem.Spec.Parameters.Harness)
	}
}

// TestSpawnerResolvesAliasSuggestion: the allowlist arrives concrete (aliases
// resolved at controller startup), so a report that suggests a family alias
// must be resolved before the allowlist check, and the Remediation records
// the concrete id, never the alias.
func TestSpawnerResolvesAliasSuggestion(t *testing.T) {
	inv := invChild()
	inv.Status.RemediationParameters.Model = "anthropic/claude-opus"
	r, c := newSpawner(t, queuedFinding(v1alpha1.PhaseQueued), inv)
	r.Allowlist = []string{"anthropic/claude-sonnet-5-5", "anthropic/claude-opus-5-5"}
	r.DefaultModel = "anthropic/claude-sonnet-5-5"
	spawnOnce(t, r)

	var rem v1alpha1.Remediation
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("Remediation not created: %v", err)
	}
	if rem.Spec.Parameters.Model != "anthropic/claude-opus-5-5" || rem.Spec.Parameters.Harness != "claude" {
		t.Errorf("resolved params = %q/%q, want anthropic/claude-opus-5-5 on claude",
			rem.Spec.Parameters.Model, rem.Spec.Parameters.Harness)
	}
}

// TestSpawnerFallsBackWhenModelNotAllowlisted: a suggestion off the allowlist
// is replaced by the controller default and its harness.
func TestSpawnerFallsBackWhenModelNotAllowlisted(t *testing.T) {
	inv := invChild()
	inv.Status.RemediationParameters.Model = "openai/gpt-5.6-sol" // not in the test allowlist
	r, c := newSpawner(t, queuedFinding(v1alpha1.PhaseQueued), inv)
	spawnOnce(t, r)

	var rem v1alpha1.Remediation
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("Remediation not created: %v", err)
	}
	if rem.Spec.Parameters.Model != "anthropic/claude-sonnet-5" || rem.Spec.Parameters.Harness != "claude" {
		t.Errorf("resolved params = %q/%q, want the default anthropic/claude-sonnet-5 on claude",
			rem.Spec.Parameters.Model, rem.Spec.Parameters.Harness)
	}
}

func TestSpawnerAdmitsApproval(t *testing.T) {
	fnd := queuedFinding(v1alpha1.PhaseAwaitingApproval)
	fnd.Spec.Approval = &v1alpha1.Approval{By: "alice", At: metav1.NewTime(crdClock)}
	r, c := newSpawner(t, fnd, invChild())
	spawnOnce(t, r)
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseQueued {
		t.Errorf("phase = %q, want Queued (edge 10)", got)
	}
}

func TestSpawnerRevivesHandedOff(t *testing.T) {
	fnd := queuedFinding(v1alpha1.PhaseHandedOff)
	done := metav1.NewTime(crdClock.Add(-time.Hour))
	fnd.Status.CompletedAt = &done
	fnd.Spec.Approval = &v1alpha1.Approval{By: "alice", At: metav1.NewTime(crdClock)}
	r, c := newSpawner(t, fnd, invChild())
	spawnOnce(t, r)
	f := findingNow(t, c)
	if f.Status.Phase != v1alpha1.PhaseQueued {
		t.Errorf("phase = %q, want Queued (edge 18)", f.Status.Phase)
	}
	if f.Status.CompletedAt != nil {
		t.Error("completedAt not cleared on revival — TTL would still fire")
	}
}

func TestSpawnerIgnoresStaleApprovalOnHandedOff(t *testing.T) {
	fnd := queuedFinding(v1alpha1.PhaseHandedOff)
	done := metav1.NewTime(crdClock)
	fnd.Status.CompletedAt = &done
	fnd.Spec.Approval = &v1alpha1.Approval{By: "alice", At: metav1.NewTime(crdClock.Add(-2 * time.Hour))}
	r, c := newSpawner(t, fnd, invChild())
	spawnOnce(t, r)
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseHandedOff {
		t.Errorf("phase = %q, want HandedOff (stale approval predates hand-off)", got)
	}
}

// failedRemediationFinding failed out of Remediating with a retry request.
func failedRemediationFinding(retryAt time.Time) *v1alpha1.Finding {
	fnd := queuedFinding(v1alpha1.PhaseFailed)
	failedAt := metav1.NewTime(crdClock.Add(-time.Hour))
	fnd.Status.CompletedAt = &failedAt
	fnd.Status.Attempts.Remediation = 1
	fnd.Status.PhaseTimes = []v1alpha1.PhaseTime{
		{Phase: v1alpha1.PhaseQueued, At: failedAt},
		{Phase: v1alpha1.PhaseRemediating, At: failedAt},
		{Phase: v1alpha1.PhaseFailed, At: failedAt},
	}
	fnd.Spec.Retry = &v1alpha1.ActionRequest{By: "dev", At: metav1.NewTime(retryAt)}
	return fnd
}

func TestSpawnerRecoversFailedRemediationOnRetry(t *testing.T) {
	failedChild := &v1alpha1.Remediation{
		Name: "finding-aa-1-rem-1", Namespace: "patchy",
		Spec: v1alpha1.RemediationSpec{
			FindingRef: v1alpha1.ObjectReference{Name: "finding-aa-1", UID: "uid-1"}, Attempt: 1,
		},
		Status: v1alpha1.RemediationStatus{Phase: v1alpha1.RunFailed},
	}
	r, c := newSpawner(t, failedRemediationFinding(crdClock.Add(-time.Minute)), invChild(), failedChild)
	spawnOnce(t, r)
	f := findingNow(t, c)
	if f.Status.Phase != v1alpha1.PhaseQueued {
		t.Fatalf("phase = %q, want Queued after retry", f.Status.Phase)
	}
	if f.Status.CompletedAt != nil {
		t.Error("completedAt not cleared on retry — TTL would still fire")
	}

	// The Queued reconcile then spawns the next attempt.
	spawnOnce(t, r)
	var rem v1alpha1.Remediation
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-2"}
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("attempt 2 not spawned after retry: %v", err)
	}
}

func TestSpawnerIgnoresStaleRetry(t *testing.T) {
	r, c := newSpawner(t, failedRemediationFinding(crdClock.Add(-2*time.Hour)), invChild())
	spawnOnce(t, r)
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseFailed {
		t.Errorf("phase = %q, want Failed (stale retry predates failure)", got)
	}
}

func TestSpawnerIgnoresRetryForInvestigationFailure(t *testing.T) {
	// Failed out of Investigating → recovery to Enhanced belongs to the
	// investigation gate, not this spawner.
	fnd := failedRemediationFinding(crdClock.Add(-time.Minute))
	failedAt := *fnd.Status.CompletedAt
	fnd.Status.PhaseTimes = []v1alpha1.PhaseTime{
		{Phase: v1alpha1.PhaseEnhanced, At: failedAt},
		{Phase: v1alpha1.PhaseInvestigating, At: failedAt},
		{Phase: v1alpha1.PhaseFailed, At: failedAt},
	}
	r, c := newSpawner(t, fnd, invChild())
	spawnOnce(t, r)
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseFailed {
		t.Errorf("phase = %q, want Failed (not the spawner's edge)", got)
	}
}

func TestSpawnerRespawnsAfterSettledCompleteChild(t *testing.T) {
	// A revived/retried finding whose last attempt Completed (e.g. its PR
	// was closed unmerged) must get a fresh attempt: Complete is settled,
	// not in-flight.
	fnd := queuedFinding(v1alpha1.PhaseQueued)
	fnd.Status.Attempts.Remediation = 1
	completeChild := &v1alpha1.Remediation{
		Name: "finding-aa-1-rem-1", Namespace: "patchy",
		Spec: v1alpha1.RemediationSpec{
			FindingRef: v1alpha1.ObjectReference{Name: "finding-aa-1", UID: "uid-1"}, Attempt: 1,
		},
		Status: v1alpha1.RemediationStatus{Phase: v1alpha1.RunComplete, Success: true},
	}
	r, c := newSpawner(t, fnd, invChild(), completeChild)
	spawnOnce(t, r)
	var rem v1alpha1.Remediation
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-2"}
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("attempt 2 not spawned after settled Complete child: %v", err)
	}
}

// fakeCRRunner fakes the CRRunner interface (the jobs client).
type fakeCRRunner struct {
	gone       bool // the Job's TTL has deleted it
	created    []jobs.Spec
	done       bool
	finishedAt time.Time
	events     []envelope.Event
	turns      []transcript.Turn
	resultErr  error // returned by Result while set
}

func (f *fakeCRRunner) Create(_ context.Context, spec jobs.Spec) (string, error) {
	f.created = append(f.created, spec)
	return "job-rem-1", nil
}

func (f *fakeCRRunner) Result(context.Context, string) (jobs.RunOutput, error) {
	if f.resultErr != nil {
		return jobs.RunOutput{}, f.resultErr
	}
	return jobs.RunOutput{Events: f.events, Turns: f.turns}, nil
}

func (f *fakeCRRunner) Status(context.Context, string) (jobs.Status, error) {
	if f.gone {
		return jobs.Status{}, kerrors.NewNotFound(batchv1.Resource("jobs"), "job-rem-1")
	}
	st := jobs.Status{Done: f.done, FinishedAt: f.finishedAt}
	if f.done {
		st.Succeeded = 1
	}
	return st, nil
}

func (f *fakeCRRunner) Delete(context.Context, string) error { return nil }

// fakeForge records pushes and PRs.
type fakeForge struct {
	pushed  []string // branches
	commits []string // the commit each push was asked to reuse
	pushErr error    // returned by Push while set
	prs     []string // branches
	prCalls int
	prErr   error    // returned by EnsurePR while set
	bodies  []string // each pull request's body
}

func (f *fakeForge) Push(
	_ context.Context, _, _, branch string, cs *envelope.Changeset, commit string,
) (string, error) {
	if cs == nil {
		panic("push without changeset")
	}
	f.pushed = append(f.pushed, branch)
	f.commits = append(f.commits, commit)
	if f.pushErr != nil {
		return "", f.pushErr
	}
	return "c0ffee", nil
}

func (f *fakeForge) EnsurePR(_ context.Context, _, _, branch, _, body string) (int64, string, error) {
	f.prCalls++
	f.bodies = append(f.bodies, body)
	if f.prErr != nil {
		return 0, "", f.prErr
	}
	f.prs = append(f.prs, branch)
	return 11, "https://github.com/acme/orders/pull/11", nil
}

// runningRemediation is a granted Remediation with its finding + artifacts.
func runningRemediation() []client.Object {
	fnd := queuedFinding(v1alpha1.PhaseRemediating)
	fnd.Status.Attempts.Remediation = 1
	rem := &v1alpha1.Remediation{
		Name: "finding-aa-1-rem-1", Namespace: "patchy",
		Labels: map[string]string{v1alpha1.LabelFinding: "finding-aa-1"},
		Spec: v1alpha1.RemediationSpec{
			FindingRef:       v1alpha1.ObjectReference{Name: "finding-aa-1", UID: "uid-1"},
			InvestigationRef: v1alpha1.ObjectReference{Name: "finding-aa-1-inv-1"},
			RepositoryRef:    v1alpha1.LocalObjectReference{Name: "finding-aa-1-src"},
			Attempt:          1,
			Priority:         83,
			Parameters:       v1alpha1.AgentParameters{Model: "anthropic/claude-sonnet-5", Harness: "claude"},
		},
		Status: v1alpha1.RemediationStatus{
			Phase:  v1alpha1.RunRunning,
			JobRef: &v1alpha1.JobReference{Name: "job-rem-1"},
		},
	}
	repo := &v1alpha1.Repository{
		Name: "finding-aa-1-src", Namespace: "patchy",
		Spec: v1alpha1.RepositorySpec{URL: "https://github.com/acme/orders"},
		Status: v1alpha1.RepositoryStatus{
			ResolvedSHA: "abc123",
			Artifact:    &v1alpha1.Artifact{URL: "http://arts/x.tar.gz", Digest: "d"},
			Conditions: []metav1.Condition{{
				Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "ArtifactReady",
			}},
		},
	}
	return []client.Object{fnd, rem, invChild(), repo}
}

func newRemediation(
	t *testing.T, runner *fakeCRRunner, fw *fakeForge, objs ...client.Object,
) (*RemediationReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(kube.Scheme()).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.Finding{}, &v1alpha1.Remediation{}).
		Build()
	return &RemediationReconciler{
		Client:        c,
		Runner:        runner,
		Forge:         fw,
		Namespace:     "patchy",
		MaxConcurrent: 1,
		MaxAttempts:   2,
		Enabled:       []string{"claude", "codex"},
		Now:           func() time.Time { return crdClock },
	}, c
}

func remOnce(t *testing.T, r *RemediationReconciler, name string) {
	t.Helper()
	if _, err := r.Reconcile(t.Context(), ctrl.Request{
		Namespace: "patchy", Name: name,
	}); err != nil {
		t.Fatalf("Reconcile(%s): %v", name, err)
	}
}

func crdRemediationEvent(success bool) []envelope.Event {
	return []envelope.Event{{
		V: envelope.Version, Type: envelope.TypeRemediation, Finding: "finding-aa-1",
		Remediation: &envelope.Remediation{
			Outcome: envelope.OutcomeOK, Harness: "claude",
			Model: "anthropic/claude-sonnet-5", Usage: envelope.Usage{CostUSD: 3.5},
			ReportMarkdown: "fix report",
			Success:        success,
			Confidence:     0.9,
			Branch:         "patchy/finding-aa-1",
			Changeset: &envelope.Changeset{
				BaseSHA:       "abc123",
				CommitMessage: "fix",
				Upserts:       []envelope.FileChange{{Path: "a.go", Mode: "100644", ContentB64: "eA=="}},
			},
		},
	}}
}

func TestRemediationSuccessPushesAndOpensPR(t *testing.T) {
	runner := &fakeCRRunner{done: true, events: crdRemediationEvent(true)}
	fw := &fakeForge{}
	r, c := newRemediation(t, runner, fw, runningRemediation()...)
	remOnce(t, r, "finding-aa-1-rem-1")

	if len(fw.pushed) != 1 || fw.pushed[0] != "patchy/finding-aa-1" {
		t.Errorf("pushed = %v, want patchy/finding-aa-1", fw.pushed)
	}
	if fw.prCalls != 1 {
		t.Errorf("prCalls = %d, want 1", fw.prCalls)
	}
	f := findingNow(t, c)
	if f.Status.Phase != v1alpha1.PhaseInReview {
		t.Errorf("phase = %q, want InReview (edge 13)", f.Status.Phase)
	}
	if f.Status.PullRequest == nil || f.Status.PullRequest.Number != 11 || f.Status.PullRequest.State != "open" {
		t.Errorf("pullRequest = %+v", f.Status.PullRequest)
	}
	var rem v1alpha1.Remediation
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("Get remediation: %v", err)
	}
	if !rem.Status.Success || rem.Status.Branch != "patchy/finding-aa-1" || rem.Status.PullRequest == nil {
		t.Errorf("remediation status = %+v", rem.Status)
	}
	if rem.Status.Stage == nil || rem.Status.Stage.Usage.CostUSD != "3.500000" {
		t.Errorf("stage = %+v, want cost 3.500000", rem.Status.Stage)
	}
}

// TestRemediationRateLimitedPRRequeuesAtDeadline covers a pull request held
// by a GitHub rate limit: the run's result is recorded before the forge
// writes, the reconcile requeues at the deadline instead of erroring onto the
// work queue's backoff, status.rateLimit says what waits and until when, and
// the hold clears when the retry opens the PR.
func TestRemediationRateLimitedPRRequeuesAtDeadline(t *testing.T) {
	runner := &fakeCRRunner{done: true, events: crdRemediationEvent(true)}
	fw := &fakeForge{prErr: fmt.Errorf("wrapped: %w",
		&ghclient.RateLimitedError{Until: time.Now().Add(50 * time.Minute), Reason: ghclient.ReasonSecondary})}
	r, c := newRemediation(t, runner, fw, runningRemediation()...)
	req := ctrl.Request{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
	key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}

	res, err := r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want the rate limit absorbed into a requeue", err)
	}
	if res.RequeueAfter < 49*time.Minute || res.RequeueAfter > 51*time.Minute {
		t.Errorf("RequeueAfter = %v, want about 50m (the deadline plus jitter)", res.RequeueAfter)
	}
	var rem v1alpha1.Remediation
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("Get remediation: %v", err)
	}
	hold := rem.Status.RateLimit
	if hold == nil || hold.Reason != ghclient.ReasonSecondary || hold.Operation != opPullRequest ||
		hold.Until.Before(&metav1.Time{Time: time.Now().Add(49 * time.Minute)}) {
		t.Fatalf("rateLimit = %+v, want a secondary hold on opening the pull request, about 50m out", hold)
	}
	if rem.Status.Phase != v1alpha1.RunRunning {
		t.Errorf("phase = %q, want still Running", rem.Status.Phase)
	}
	// The result is on the run already, so the status page can show it.
	if rem.Status.Stage == nil || rem.Status.Stage.Usage.CostUSD != "3.500000" || rem.Status.Report == "" {
		t.Errorf("stage = %+v, report %q; want the run's result recorded before the PR", rem.Status.Stage,
			rem.Status.Report)
	}
	// The requeue the status write causes must not write again, or the
	// wait would become a loop of status updates.
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatalf("second Reconcile() error = %v", err)
	}
	var again v1alpha1.Remediation
	if err := c.Get(t.Context(), key, &again); err != nil {
		t.Fatalf("Get remediation: %v", err)
	}
	if again.ResourceVersion != rem.ResourceVersion {
		t.Errorf("resourceVersion %s -> %s, want no second status write while still limited",
			rem.ResourceVersion, again.ResourceVersion)
	}

	fw.prErr = nil
	remOnce(t, r, "finding-aa-1-rem-1")
	if err := c.Get(t.Context(), key, &rem); err != nil {
		t.Fatalf("Get remediation: %v", err)
	}
	if rem.Status.Phase != v1alpha1.RunComplete || rem.Status.PullRequest == nil {
		t.Errorf("after the limit lifts: phase %q, PR %+v; want Complete with a PR",
			rem.Status.Phase, rem.Status.PullRequest)
	}
	if rem.Status.RateLimit != nil {
		t.Errorf("rateLimit = %+v, want cleared once the outcome is recorded", rem.Status.RateLimit)
	}
}

func TestRemediationUnfixableHandsOff(t *testing.T) {
	events := crdRemediationEvent(false)
	events[0].Remediation.Changeset = nil
	runner := &fakeCRRunner{done: true, events: events}
	fw := &fakeForge{}
	r, c := newRemediation(t, runner, fw, runningRemediation()...)
	remOnce(t, r, "finding-aa-1-rem-1")

	if len(fw.pushed) != 0 {
		t.Errorf("pushed = %v, want none for unfixable", fw.pushed)
	}
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseHandedOff {
		t.Errorf("phase = %q, want HandedOff (edge 14)", got)
	}
}

func TestRemediationFailureRequeuesThenExhausts(t *testing.T) {
	failEvents := []envelope.Event{{
		V: envelope.Version, Type: envelope.TypeRemediation,
		Remediation: &envelope.Remediation{
			Outcome: envelope.OutcomeTimeout, Detail: "wall clock"},
	}}
	runner := &fakeCRRunner{done: true, events: failEvents}
	r, c := newRemediation(t, runner, &fakeForge{}, runningRemediation()...)
	remOnce(t, r, "finding-aa-1-rem-1")
	if got := findingNow(t, c).Status.Phase; got != v1alpha1.PhaseQueued {
		t.Fatalf("phase = %q after attempt 1, want Queued (edge 12)", got)
	}

	objs := runningRemediation()
	rem := objs[1].(*v1alpha1.Remediation)
	rem.Name = "finding-aa-1-rem-2"
	rem.Spec = v1alpha1.RemediationSpec{
		FindingRef:       v1alpha1.ObjectReference{Name: "finding-aa-1", UID: "uid-1"},
		InvestigationRef: v1alpha1.ObjectReference{Name: "finding-aa-1-inv-1"},
		RepositoryRef:    v1alpha1.LocalObjectReference{Name: "finding-aa-1-src"},
		Attempt:          2, Priority: 83,
	}
	r2, c2 := newRemediation(t, runner, &fakeForge{}, objs...)
	remOnce(t, r2, "finding-aa-1-rem-2")
	var f v1alpha1.Finding
	if err := c2.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1"}, &f); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if f.Status.Phase != v1alpha1.PhaseFailed {
		t.Errorf("phase = %q after exhausted attempts, want Failed (edge 15)", f.Status.Phase)
	}
}

func TestRemediationSchedulerPriorityOrder(t *testing.T) {
	mk := func(name string, prio int32) *v1alpha1.Remediation {
		return &v1alpha1.Remediation{
			Name: name, Namespace: "patchy",
			CreationTimestamp: metav1.NewTime(crdClock),
			Spec: v1alpha1.RemediationSpec{
				FindingRef:       v1alpha1.ObjectReference{Name: "f-" + name},
				InvestigationRef: v1alpha1.ObjectReference{Name: "i"},
				RepositoryRef:    v1alpha1.LocalObjectReference{Name: "s"},
				Attempt:          1, Priority: prio,
			},
		}
	}
	runner := &fakeCRRunner{}
	r, c := newRemediation(t, runner, &fakeForge{}, mk("rem-low", 10), mk("rem-high", 90))
	if _, err := r.Reconcile(t.Context(), ctrl.Request{
		Namespace: "patchy", Name: remSchedulerRequest,
	}); err != nil {
		t.Fatalf("schedule: %v", err)
	}

	var high, low v1alpha1.Remediation
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "rem-high"}, &high); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "rem-low"}, &low); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if high.Status.Phase != v1alpha1.RunRunning {
		t.Errorf("high-priority phase = %q, want Running", high.Status.Phase)
	}
	if low.Status.Phase == v1alpha1.RunRunning {
		t.Error("low-priority granted despite MaxConcurrent=1")
	}
}

func TestRemediationSchedulerExpeditedJumpsQueue(t *testing.T) {
	mk := func(name, finding string, prio int32) *v1alpha1.Remediation {
		return &v1alpha1.Remediation{
			Name: name, Namespace: "patchy",
			CreationTimestamp: metav1.NewTime(crdClock),
			Spec: v1alpha1.RemediationSpec{
				FindingRef:       v1alpha1.ObjectReference{Name: finding},
				InvestigationRef: v1alpha1.ObjectReference{Name: "i"},
				RepositoryRef:    v1alpha1.LocalObjectReference{Name: "s"},
				Attempt:          1, Priority: prio,
			},
		}
	}
	expedited := queuedFinding(v1alpha1.PhaseQueued)
	expedited.Name = "finding-exp"
	expedited.Spec.Expedite = &v1alpha1.ActionRequest{By: "dev", At: metav1.NewTime(crdClock)}
	runner := &fakeCRRunner{}
	r, c := newRemediation(t, runner, &fakeForge{},
		expedited, mk("rem-low", "finding-exp", 10), mk("rem-high", "other", 90))
	if _, err := r.Reconcile(t.Context(), ctrl.Request{
		Namespace: "patchy", Name: remSchedulerRequest,
	}); err != nil {
		t.Fatalf("schedule: %v", err)
	}

	var low v1alpha1.Remediation
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "rem-low"}, &low); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if low.Status.Phase != v1alpha1.RunRunning {
		t.Errorf("expedited low-priority phase = %q, want Running (jumps the queue)", low.Status.Phase)
	}
}

func TestRemediationLaunchCarriesInvestigationReport(t *testing.T) {
	objs := runningRemediation()
	rem := objs[1].(*v1alpha1.Remediation)
	rem.Status.JobRef = nil // granted, not launched
	runner := &fakeCRRunner{}
	r, _ := newRemediation(t, runner, &fakeForge{}, objs...)
	remOnce(t, r, "finding-aa-1-rem-1")

	if len(runner.created) != 1 {
		t.Fatalf("jobs = %d, want 1", len(runner.created))
	}
	spec := runner.created[0]
	if spec.Kind != "remediation" || spec.Phase != "remediate" {
		t.Errorf("spec kind/phase = %q/%q", spec.Kind, spec.Phase)
	}
	// The spawner-resolved harness/model ride the Job spec so it runs the right
	// runner image on the right model.
	if spec.Harness != "claude" || spec.Model != "anthropic/claude-sonnet-5" {
		t.Errorf("spec harness/model = %q/%q, want claude / anthropic/claude-sonnet-5", spec.Harness, spec.Model)
	}
	if spec.InvestigationMarkdown == "" {
		t.Error("investigation report not handed to the remediation pod")
	}
}

// TestRemediationLaunchFailsWhenHarnessDisabled: if the resolved harness is no
// longer enabled at launch (enabled set changed since spawn), the run fails
// cleanly instead of creating a Job for a runner that does not exist.
func TestRemediationLaunchFailsWhenHarnessDisabled(t *testing.T) {
	objs := runningRemediation()
	rem := objs[1].(*v1alpha1.Remediation)
	rem.Status.JobRef = nil
	rem.Spec.Parameters = v1alpha1.AgentParameters{Model: "openai/gpt-5.3-codex", Harness: "codex"}
	runner := &fakeCRRunner{}
	r, c := newRemediation(t, runner, &fakeForge{}, objs...)
	r.Enabled = []string{"claude"} // codex not enabled anymore
	remOnce(t, r, "finding-aa-1-rem-1")

	if len(runner.created) != 0 {
		t.Fatalf("jobs = %d, want 0 (harness disabled)", len(runner.created))
	}
	var got v1alpha1.Remediation
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}, &got); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status.Phase != v1alpha1.RunFailed {
		t.Errorf("phase = %q, want Failed", got.Status.Phase)
	}
}
