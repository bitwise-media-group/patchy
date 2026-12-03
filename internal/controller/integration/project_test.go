// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/kube"
)

// fakeTracker records every tracking-system write.
type fakeTracker struct {
	nextNumber    int
	issues        map[int]*ghclient.Issue
	comments      []string // Comment() bodies, in call order
	issueComments map[int][]*ghclient.Comment
	nextCommentID int64
	commentEdits  int
	assigned      []string
	closed        []int
	dismissed     []int
	resolved      []string // ResolveSecretAlert calls, "number/resolution"
	bodyEdits     int
	createErr     error // returned by Create while set
}

func newFakeTracker() *fakeTracker {
	return &fakeTracker{
		nextNumber:    7,
		issues:        map[int]*ghclient.Issue{},
		issueComments: map[int][]*ghclient.Comment{},
	}
}

func (f *fakeTracker) Create(
	_ context.Context, repo ghclient.Repo, req ghclient.IssueRequest,
) (*ghclient.Issue, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	n := f.nextNumber
	f.nextNumber++
	is := &ghclient.Issue{Repo: repo, Number: n, Title: req.Title, Body: req.Body, State: "open", Labels: req.Labels}
	f.issues[n] = is
	return is, nil
}

func (f *fakeTracker) GetIssue(_ context.Context, _ ghclient.Repo, number int) (*ghclient.Issue, error) {
	is, ok := f.issues[number]
	if !ok {
		return nil, fmt.Errorf("ghclient: get issue #%d: %w", number,
			&github.ErrorResponse{Response: &http.Response{StatusCode: http.StatusNotFound}})
	}
	return is, nil
}

func (f *fakeTracker) EditBody(_ context.Context, _ ghclient.Repo, number int, body string) error {
	f.bodyEdits++
	f.issues[number].Body = body
	return nil
}

func (f *fakeTracker) AddLabels(_ context.Context, _ ghclient.Repo, number int, add []string) error {
	f.issues[number].Labels = append(f.issues[number].Labels, add...)
	return nil
}

func (f *fakeTracker) RemoveLabel(_ context.Context, _ ghclient.Repo, number int, name string) error {
	out := f.issues[number].Labels[:0]
	for _, l := range f.issues[number].Labels {
		if l != name {
			out = append(out, l)
		}
	}
	f.issues[number].Labels = out
	return nil
}

func (f *fakeTracker) Comment(_ context.Context, _ ghclient.Repo, number int, body string) error {
	f.comments = append(f.comments, body)
	f.nextCommentID++
	f.issueComments[number] = append(f.issueComments[number], &ghclient.Comment{ID: f.nextCommentID, Body: body})
	return nil
}

func (f *fakeTracker) ListComments(_ context.Context, _ ghclient.Repo, number int) ([]*ghclient.Comment, error) {
	return f.issueComments[number], nil
}

func (f *fakeTracker) EditComment(_ context.Context, _ ghclient.Repo, commentID int64, body string) error {
	for _, cs := range f.issueComments {
		for _, c := range cs {
			if c.ID == commentID {
				c.Body = body
				f.commentEdits++
				return nil
			}
		}
	}
	return fmt.Errorf("comment %d not found", commentID)
}

func (f *fakeTracker) Assign(_ context.Context, _ ghclient.Repo, _ int, logins []string) error {
	f.assigned = append(f.assigned, logins...)
	return nil
}

func (f *fakeTracker) Close(_ context.Context, _ ghclient.Repo, number int) error {
	f.closed = append(f.closed, number)
	return nil
}

func (f *fakeTracker) DismissAlert(_ context.Context, _ ghclient.Repo, number int, _, _ string) error {
	f.dismissed = append(f.dismissed, number)
	return nil
}

func (f *fakeTracker) ResolveSecretAlert(_ context.Context, _ ghclient.Repo, number int, res, _ string) error {
	f.resolved = append(f.resolved, fmt.Sprintf("%d/%s", number, res))
	return nil
}

// projectable is a Finding ready for projection.
func projectable(phase v1alpha1.Phase) *v1alpha1.Finding {
	return &v1alpha1.Finding{
		Name: "finding-aa-1", Namespace: "patchy",
		Labels: map[string]string{v1alpha1.LabelKeyHash: "aa"},
		Spec: v1alpha1.FindingSpec{
			IntegrationRef: v1alpha1.LocalObjectReference{Name: "gh"},
			TrackingRef:    &v1alpha1.LocalObjectReference{Name: "gh"},
			Source:         "ghas",
			Repository: &v1alpha1.FindingRepository{
				Type: v1alpha1.RepositoryTypeGitHub,
				URL:  "https://github.com/acme/orders",
				Name: "acme/orders",
			},
			Advisories: []string{"CVE-2026-0001"},
			Title:      "Reflected XSS",
			Severity:   v1alpha1.LevelHigh,
			Alerts:     []v1alpha1.Alert{{ID: "42", URL: "https://github.com/acme/orders/security/42"}},
		},
		Status: v1alpha1.FindingStatus{Phase: phase},
	}
}

func newProjector(t *testing.T, tracker *fakeTracker, objs ...client.Object) (*FindingReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(kube.Scheme()).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.Finding{}, &v1alpha1.Investigation{}, &v1alpha1.Remediation{}).
		Build()
	r := &FindingReconciler{
		Client:    c,
		Namespace: "patchy",
		Now:       func() time.Time { return testClock },
		ClientFor: func(context.Context, *v1alpha1.Integration, ghclient.Repo) (trackerClient, error) {
			return tracker, nil
		},
	}
	return r, c
}

func reconcileFinding(t *testing.T, r *FindingReconciler) {
	t.Helper()
	if _, err := r.Reconcile(t.Context(), ctrl.Request{
		Namespace: "patchy", Name: "finding-aa-1",
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

func TestProjectCreatesIssue(t *testing.T) {
	tracker := newFakeTracker()
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))

	reconcileFinding(t, r)

	f := get(t, c, "finding-aa-1")
	if f.Status.Tracking == nil || f.Status.Tracking.IssueNumber != 7 {
		t.Fatalf("tracking = %+v, want issue 7 linked", f.Status.Tracking)
	}
	if !strings.Contains(f.Status.Tracking.URL, "/acme/orders/issues/7") {
		t.Errorf("tracking url = %q", f.Status.Tracking.URL)
	}
	is := tracker.issues[7]
	if !strings.Contains(is.Body, "patchy:finding patchy/finding-aa-1") {
		t.Errorf("body missing finding marker:\n%s", is.Body)
	}
	if !strings.Contains(is.Title, "CVE-2026-0001") {
		t.Errorf("title = %q", is.Title)
	}
	found := false
	for _, l := range is.Labels {
		if l == "security-finding: opened" {
			found = true
		}
	}
	if !found {
		t.Errorf("labels = %v, want security-finding: opened", is.Labels)
	}
}

// TestProjectRateLimitedRequeuesAtDeadline covers a tracking issue held by
// a GitHub rate limit: the reconcile requeues for when the limit lifts
// instead of returning the error onto the work queue's backoff, records a
// RateLimited event, and the retry opens the issue.
func TestProjectRateLimitedRequeuesAtDeadline(t *testing.T) {
	tracker := newFakeTracker()
	tracker.createErr = fmt.Errorf("ghclient: create issue: %w",
		&ghclient.RateLimitedError{Until: time.Now().Add(30 * time.Minute), Reason: ghclient.ReasonSecondary})
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))
	recorder := events.NewFakeRecorder(4)
	r.Events = recorder

	res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: "finding-aa-1"})
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want the rate limit absorbed into a requeue", err)
	}
	if res.RequeueAfter <= 0 || res.RequeueAfter > 31*time.Minute {
		t.Errorf("RequeueAfter = %v, want no later than the deadline plus jitter (31m)", res.RequeueAfter)
	}
	select {
	case ev := <-recorder.Events:
		if !strings.Contains(ev, v1alpha1.ReasonRateLimited) {
			t.Errorf("event = %q, want reason %s", ev, v1alpha1.ReasonRateLimited)
		}
	default:
		t.Error("no RateLimited event recorded")
	}
	held := get(t, c, "finding-aa-1")
	if held.Status.Tracking != nil {
		t.Fatalf("tracking = %+v, want none while rate limited", held.Status.Tracking)
	}
	if h := held.Status.RateLimit; h == nil || h.Reason != ghclient.ReasonSecondary || h.Operation != opOpenIssue {
		t.Fatalf("rateLimit = %+v, want a secondary hold on opening the tracking issue", h)
	}

	// The requeue the status write causes must not write it again.
	reconcileFinding(t, r)
	if again := get(t, c, "finding-aa-1"); again.ResourceVersion != held.ResourceVersion {
		t.Errorf("resourceVersion %s -> %s, want no second write while the wait is unchanged",
			held.ResourceVersion, again.ResourceVersion)
	}

	tracker.createErr = nil
	reconcileFinding(t, r)
	f := get(t, c, "finding-aa-1")
	if f.Status.Tracking == nil || f.Status.Tracking.IssueNumber != 7 {
		t.Errorf("tracking = %+v after the limit lifts, want issue 7 linked", f.Status.Tracking)
	}
	if f.Status.RateLimit != nil {
		t.Errorf("rateLimit = %+v after the limit lifts, want cleared", f.Status.RateLimit)
	}
}

// TestProjectTemporaryErrorBacksOff checks a failure that is not a rate
// limit is recorded on the finding and retried with backoff, not returned
// to the work queue to spin forever.
func TestProjectTemporaryErrorBacksOff(t *testing.T) {
	tracker := newFakeTracker()
	tracker.createErr = errors.New("dial tcp: connection refused")
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))
	res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: "finding-aa-1"})
	if err != nil || res.RequeueAfter != 30*time.Second {
		t.Fatalf("Reconcile() = %+v, %v; want a 30s backoff", res, err)
	}
	f := get(t, c, "finding-aa-1")
	e := v1alpha1.ForgeErrorFor(f.Status.ForgeErrors, opOpenIssue)
	if e == nil || e.Stalled() || e.Reason != v1alpha1.ForgeReasonUnavailable {
		t.Errorf("forgeErrors = %+v, want a retrying Unavailable on opening the issue", f.Status.ForgeErrors)
	}
}

func TestProjectRerendersOnPhaseChange(t *testing.T) {
	tracker := newFakeTracker()
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))
	reconcileFinding(t, r)

	// Same state: no extra writes.
	reconcileFinding(t, r)
	if tracker.bodyEdits != 0 {
		t.Fatalf("bodyEdits = %d after idempotent reconcile, want 0", tracker.bodyEdits)
	}

	f := get(t, c, "finding-aa-1")
	f.Status.Phase = v1alpha1.PhaseEnhanced
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("update phase: %v", err)
	}
	reconcileFinding(t, r)
	if tracker.bodyEdits != 1 {
		t.Errorf("bodyEdits = %d after phase change, want 1", tracker.bodyEdits)
	}
	labels := tracker.issues[7].Labels
	found := false
	for _, l := range labels {
		if l == "security-finding: enhanced" {
			found = true
		}
	}
	if !found {
		t.Errorf("labels = %v, want security-finding: enhanced", labels)
	}
}

func TestProjectReprojectsWhenIssueGone(t *testing.T) {
	tracker := newFakeTracker()
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))
	reconcileFinding(t, r)

	// The issue vanishes on the forge (deleted there, or an ephemeral
	// tracker was reset) and a phase change forces the projection to touch
	// it: the dead link is dropped, then a fresh issue is projected.
	delete(tracker.issues, 7)
	f := get(t, c, "finding-aa-1")
	f.Status.Phase = v1alpha1.PhaseEnhanced
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("update phase: %v", err)
	}

	reconcileFinding(t, r)
	if f = get(t, c, "finding-aa-1"); f.Status.Tracking != nil {
		t.Fatalf("tracking = %+v after 404, want unlinked", f.Status.Tracking)
	}

	reconcileFinding(t, r)
	f = get(t, c, "finding-aa-1")
	if f.Status.Tracking == nil || f.Status.Tracking.IssueNumber != 8 {
		t.Fatalf("tracking = %+v, want fresh issue 8 linked", f.Status.Tracking)
	}
	if _, ok := tracker.issues[8]; !ok {
		t.Errorf("issue 8 not created; issues = %v", tracker.issues)
	}
}

func TestProjectEnrichmentCommentOnce(t *testing.T) {
	tracker := newFakeTracker()
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))
	reconcileFinding(t, r)

	f := get(t, c, "finding-aa-1")
	f.Status.Enrichments = []v1alpha1.Enrichment{{
		Enhancer: "static-context", Markdown: "owned by team-payments", AppliedAt: metav1.NewTime(testClock),
	}}
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("add enrichment: %v", err)
	}
	reconcileFinding(t, r)
	reconcileFinding(t, r)

	n := 0
	for _, cm := range tracker.comments {
		if strings.Contains(cm, "patchy:enrichment static-context") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("enrichment comments = %d, want exactly 1", n)
	}
}

func TestProjectEnrichmentStickyEdit(t *testing.T) {
	tracker := newFakeTracker()
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))
	reconcileFinding(t, r)

	f := get(t, c, "finding-aa-1")
	f.Status.Enrichments = []v1alpha1.Enrichment{{
		Enhancer: "static-context", Markdown: "owned by team-payments", AppliedAt: metav1.NewTime(testClock),
	}}
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("add enrichment: %v", err)
	}
	reconcileFinding(t, r)

	// The markdown moves: the existing comment is edited in place, not
	// re-posted.
	f = get(t, c, "finding-aa-1")
	f.Status.Enrichments[0].Markdown = "owned by team-checkout"
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("update enrichment: %v", err)
	}
	reconcileFinding(t, r)

	n := 0
	for _, cm := range tracker.comments {
		if strings.Contains(cm, "patchy:enrichment static-context") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("enrichment comments posted = %d, want exactly 1", n)
	}
	if tracker.commentEdits != 1 {
		t.Errorf("comment edits = %d, want 1", tracker.commentEdits)
	}
	sticky := tracker.issueComments[7][len(tracker.issueComments[7])-1]
	if !strings.Contains(sticky.Body, "team-checkout") {
		t.Errorf("sticky body not updated:\n%s", sticky.Body)
	}
}

func TestProjectEnrichmentAttributesAsLabels(t *testing.T) {
	tracker := newFakeTracker()
	r, c := newProjector(t, tracker, testIntegration(), projectable(v1alpha1.PhaseOpened))
	reconcileFinding(t, r)

	f := get(t, c, "finding-aa-1")
	f.Status.Enrichments = []v1alpha1.Enrichment{{
		Enhancer:   "static-context",
		Attributes: map[string]string{"environment": "prod", "system": "storefront"},
		AppliedAt:  metav1.NewTime(testClock),
	}}
	if err := c.Status().Update(t.Context(), f); err != nil {
		t.Fatalf("add enrichment: %v", err)
	}
	reconcileFinding(t, r)

	got := tracker.issues[7].Labels
	for _, want := range []string{"security-context: environment=prod", "security-context: system=storefront"} {
		if !slices.Contains(got, want) {
			t.Errorf("labels = %v, want %q", got, want)
		}
	}
	// Attributes alone post no comment.
	for _, cm := range tracker.comments {
		if strings.Contains(cm, "patchy:enrichment") {
			t.Errorf("unexpected enrichment comment:\n%s", cm)
		}
	}
}

func TestProjectDismissed(t *testing.T) {
	tracker := newFakeTracker()
	fnd := projectable(v1alpha1.PhaseDismissed)
	fnd.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7, URL: "u", State: "open"}
	tracker.issues[7] = &ghclient.Issue{Number: 7, State: "open"}
	r, c := newProjector(t, tracker, testIntegration(), fnd)

	reconcileFinding(t, r)

	if len(tracker.dismissed) != 1 || tracker.dismissed[0] != 42 {
		t.Errorf("dismissed = %v, want [42]", tracker.dismissed)
	}
	if len(tracker.closed) != 1 {
		t.Errorf("closed = %v, want the tracking issue", tracker.closed)
	}
	if got := get(t, c, "finding-aa-1").Status.Tracking.State; got != "closed" {
		t.Errorf("tracking state = %q, want closed", got)
	}
}

// secretProjectable is a leaked-secret Finding ready for projection, on an
// Integration that ingests both code and secret scanning.
func secretProjectable(phase v1alpha1.Phase) (*v1alpha1.Finding, *v1alpha1.Integration) {
	fnd := projectable(phase)
	fnd.Spec.Source = "ghas-secrets"
	fnd.Spec.Category = v1alpha1.FindingCategorySecret
	fnd.Spec.Advisories = []string{"secret:slack_api_token"}
	fnd.Spec.Alerts = []v1alpha1.Alert{{ID: "5", Source: "ghas-secrets"}}
	fnd.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7, URL: "u", State: "open"}
	integ := testIntegration()
	integ.Spec.GitHub.SecretScanningAlerts = &v1alpha1.GitHubSecretScanningAlerts{Enabled: true}
	return fnd, integ
}

// A dismissed secret resolves its alert (never the code-scanning dismiss)
// with the investigation's reason, and the comment says which.
func TestProjectDismissedSecret(t *testing.T) {
	tests := []struct {
		reason      v1alpha1.DismissReason
		wantResolve string
		wantComment string
	}{
		{"", "5/false_positive", "false positive"},
		{v1alpha1.DismissUsedInTests, "5/used_in_tests", "used only in tests"},
		{v1alpha1.DismissWontFix, "5/wont_fix", "won't fix"},
	}
	for _, tt := range tests {
		t.Run(string(tt.reason), func(t *testing.T) {
			tracker := newFakeTracker()
			fnd, integ := secretProjectable(v1alpha1.PhaseDismissed)
			fnd.Status.Investigation = &v1alpha1.InvestigationSummary{
				Name: "i", Recommendation: v1alpha1.RecommendationIgnore, DismissReason: tt.reason,
			}
			tracker.issues[7] = &ghclient.Issue{Number: 7, State: "open"}
			r, _ := newProjector(t, tracker, integ, fnd)

			reconcileFinding(t, r)

			if len(tracker.dismissed) != 0 {
				t.Errorf("code-scanning dismissals = %v, want none", tracker.dismissed)
			}
			if want := []string{tt.wantResolve}; !slices.Equal(tracker.resolved, want) {
				t.Errorf("resolved = %v, want %v", tracker.resolved, want)
			}
			if !slices.ContainsFunc(tracker.comments, func(c string) bool {
				return strings.Contains(c, tt.wantComment) && strings.Contains(c, "secret-scanning alert")
			}) {
				t.Errorf("comments = %q, want one naming %q", tracker.comments, tt.wantComment)
			}
		})
	}
}

// A handed-off or held secret tells its owners to rotate first.
func TestProjectSecretNoticesLeadWithRotation(t *testing.T) {
	for _, phase := range []v1alpha1.Phase{v1alpha1.PhaseHandedOff, v1alpha1.PhaseAwaitingApproval} {
		t.Run(string(phase), func(t *testing.T) {
			tracker := newFakeTracker()
			fnd, integ := secretProjectable(phase)
			fnd.Status.Investigation = &v1alpha1.InvestigationSummary{
				Name: "i", Recommendation: v1alpha1.RecommendationIgnore,
			}
			tracker.issues[7] = &ghclient.Issue{Number: 7, State: "open"}
			r, _ := newProjector(t, tracker, integ, fnd)

			reconcileFinding(t, r)

			if !slices.ContainsFunc(tracker.comments, func(c string) bool {
				return strings.Contains(c, "Rotate or revoke the credential") && strings.Contains(c, "/approve")
			}) {
				t.Errorf("comments = %q, want a rotate-first notice with /approve", tracker.comments)
			}
		})
	}
}

// A Failed notice names the stage and outcome code, never the message.
func TestProjectFailedNoticeNamesTheStage(t *testing.T) {
	tracker := newFakeTracker()
	fnd := projectable(v1alpha1.PhaseFailed)
	fnd.Status.PhaseTimes = []v1alpha1.PhaseTime{
		{Phase: v1alpha1.PhaseQueued}, {Phase: v1alpha1.PhaseRemediating}, {Phase: v1alpha1.PhaseFailed},
	}
	fnd.Status.Attempts.Remediation = 2
	fnd.Status.Remediation = &v1alpha1.RemediationSummary{Name: "r", Attempt: 2, Outcome: "commit_failed"}
	fnd.Status.LastFailureReason = "commit_failed: commit.sh failed: src/private/path.js"
	fnd.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7, URL: "u", State: "open"}
	tracker.issues[7] = &ghclient.Issue{Number: 7, State: "open"}
	r, _ := newProjector(t, tracker, testIntegration(), fnd)

	reconcileFinding(t, r)

	want := "patchy could not remediate this finding automatically " +
		"(the remediation failed on attempt 2: commit_failed); it needs human attention."
	if !slices.ContainsFunc(tracker.comments, func(c string) bool { return strings.Contains(c, want) }) {
		t.Errorf("comments = %q, want %q", tracker.comments, want)
	}
	for _, c := range tracker.comments {
		if strings.Contains(c, "src/private/path.js") {
			t.Errorf("notice repeats the failure message: %q", c)
		}
	}
}

func TestProjectAwaitingApprovalNotifies(t *testing.T) {
	tracker := newFakeTracker()
	fnd := projectable(v1alpha1.PhaseAwaitingApproval)
	fnd.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7, URL: "u", State: "open"}
	fnd.Status.Owners = []string{"alice", "bob"}
	tracker.issues[7] = &ghclient.Issue{Number: 7, State: "open"}
	r, _ := newProjector(t, tracker, testIntegration(), fnd)

	reconcileFinding(t, r)
	reconcileFinding(t, r) // idempotent

	notices := 0
	for _, cm := range tracker.comments {
		if strings.Contains(cm, "/approve") {
			notices++
		}
	}
	if notices != 1 {
		t.Errorf("approval notices = %d, want exactly 1", notices)
	}
	if len(tracker.assigned) != 2 {
		t.Errorf("assigned = %v, want alice+bob", tracker.assigned)
	}
}
