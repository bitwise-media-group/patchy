// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/kube"
)

// fakeResetClient records the demo reset's forge calls.
type fakeResetClient struct {
	deleted      []string
	closed       []string
	opened       []string
	reopened     []string // secret-scanning reopens
	deleteErr    error    // DeleteIssue's answer, when set
	unauthorized bool
	gone         bool // every call answers 404, as a deleted repository does
}

func (f *fakeResetClient) DeleteIssue(_ context.Context, repo ghclient.Repo, number int) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if f.gone {
		return notFoundErr(fmt.Sprintf("delete issue %s#%d", repo, number))
	}
	if f.unauthorized {
		return fmt.Errorf("delete issue %s#%d: %w", repo, number, ghclient.ErrDeleteUnauthorized)
	}
	f.deleted = append(f.deleted, fmt.Sprintf("%s#%d", repo, number))
	return nil
}

func (f *fakeResetClient) Close(_ context.Context, repo ghclient.Repo, number int) error {
	f.closed = append(f.closed, fmt.Sprintf("%s#%d", repo, number))
	return nil
}

func (f *fakeResetClient) OpenAlert(_ context.Context, repo ghclient.Repo, number int) error {
	if f.gone {
		return notFoundErr(fmt.Sprintf("open alert %s#%d", repo, number))
	}
	f.opened = append(f.opened, fmt.Sprintf("%s#%d", repo, number))
	return nil
}

func (f *fakeResetClient) ReopenSecretAlert(_ context.Context, repo ghclient.Repo, number int) error {
	if f.gone {
		return notFoundErr(fmt.Sprintf("reopen secret alert %s#%d", repo, number))
	}
	f.reopened = append(f.reopened, fmt.Sprintf("%s#%d", repo, number))
	return nil
}

// notFoundErr builds the wrapped GitHub 404 a call against a deleted or
// recreated repository returns.
func notFoundErr(op string) error {
	return fmt.Errorf("ghclient: %s: %w", op, &github.ErrorResponse{
		Response: &http.Response{StatusCode: http.StatusNotFound},
		Message:  "Not Found",
	})
}

func newResetReconciler(
	t *testing.T, fc *fakeResetClient, objs ...client.Object,
) (*IntegrationReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(kube.Scheme()).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.Finding{}, &v1alpha1.Integration{}).
		Build()
	r := &IntegrationReconciler{
		Client: c,
		ClientFor: func(context.Context, *v1alpha1.Integration, ghclient.Repo) (resetClient, error) {
			return fc, nil
		},
	}
	return r, c
}

// resetClock is the reset tests' time; tests move it.
var resetClock = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

// reset runs one reset pass for a request made at resetClock on integ (a
// fresh test Integration when nil), and returns the Integration with its
// status and the wait until the next pass (zero once finished).
func reset(t *testing.T, r *IntegrationReconciler, integ *v1alpha1.Integration) (*v1alpha1.Integration, time.Duration) {
	t.Helper()
	if integ == nil {
		integ = testIntegration()
	}
	if r.Now == nil {
		r.Now = func() time.Time { return resetClock }
	}
	wait := r.consumeReset(t.Context(), integ, &v1alpha1.ActionRequest{By: "op", At: metav1.NewTime(resetClock)})
	return integ, wait
}

// finished asserts the reset finished: no wait, the echo written.
func finished(t *testing.T, integ *v1alpha1.Integration, wait time.Duration) {
	t.Helper()
	if wait != 0 || integ.Status.ResetAt == nil || integ.Status.Reset == nil || integ.Status.Reset.CompletedAt == nil {
		t.Fatalf("reset wait %v, status %+v; want it finished and echoed", wait, integ.Status.Reset)
	}
}

// resetDone runs one pass on a fresh Integration and asserts it finished.
func resetDone(t *testing.T, r *IntegrationReconciler) *v1alpha1.Integration {
	t.Helper()
	integ, wait := reset(t, r, nil)
	finished(t, integ, wait)
	return integ
}

func TestRunReset(t *testing.T) {
	tracked := projectable(v1alpha1.PhaseDismissed)
	tracked.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7}
	untracked := projectable(v1alpha1.PhaseOpened)
	untracked.Name = "finding-bb-1"

	fc := &fakeResetClient{}
	r, c := newResetReconciler(t, fc,
		testIntegration(), tracked, untracked,
		&v1alpha1.Investigation{Name: "inv-1", Namespace: "patchy"},
		&v1alpha1.Remediation{Name: "rem-1", Namespace: "patchy"},
		&v1alpha1.Repository{Name: "repo-1", Namespace: "patchy"},
		&v1alpha1.FindingRollup{Name: "total", Namespace: "patchy"},
	)

	integ, wait := reset(t, r, nil)
	finished(t, integ, wait)
	if left := integ.Status.Reset.LeftOver; left != nil {
		t.Errorf("left over = %+v, want nothing", left)
	}

	if want := []string{"acme/orders#7"}; !slices.Equal(fc.deleted, want) {
		t.Errorf("deleted issues = %v, want %v", fc.deleted, want)
	}
	// Only the dismissed finding's own alert (#42) is restored: never a
	// repository-wide sweep, and never alerts of non-dismissed findings.
	if want := []string{"acme/orders#42"}; !slices.Equal(fc.opened, want) {
		t.Errorf("reopened alerts = %v, want %v", fc.opened, want)
	}

	for _, list := range []client.ObjectList{
		&v1alpha1.FindingList{}, &v1alpha1.InvestigationList{}, &v1alpha1.RemediationList{},
		&v1alpha1.RepositoryList{}, &v1alpha1.FindingRollupList{},
	} {
		if err := c.List(t.Context(), list, client.InNamespace("patchy")); err != nil {
			t.Fatalf("list %T: %v", list, err)
		}
		if n := len(listItems(t, list)); n != 0 {
			t.Errorf("%T holds %d items after reset, want 0", list, n)
		}
	}
	var integs v1alpha1.IntegrationList
	if err := c.List(t.Context(), &integs, client.InNamespace("patchy")); err != nil {
		t.Fatalf("list integrations: %v", err)
	}
	if len(integs.Items) != 1 {
		t.Errorf("integrations = %d, want the configuration untouched", len(integs.Items))
	}
}

// Each dismissed alert is reopened through its own source's API. A code
// alert and a secret alert can share a number, so the source decides, never
// the id's shape; and a source whose capability is off reopens nothing.
func TestRunResetReopensBySource(t *testing.T) {
	mixed := projectable(v1alpha1.PhaseDismissed)
	mixed.Spec.Alerts = []v1alpha1.Alert{
		{ID: "42", Source: "ghas"},
		{ID: "42", Source: "ghas-secrets"},
		{ID: "7", Source: "ghas-secrets"},
	}
	tests := []struct {
		name         string
		secrets      bool
		wantOpened   []string
		wantReopened []string
	}{
		{"both capabilities", true, []string{"acme/orders#42"}, []string{"acme/orders#42", "acme/orders#7"}},
		{"secret scanning off", false, []string{"acme/orders#42"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			integ := testIntegration()
			if tt.secrets {
				integ.Spec.GitHub.SecretScanningAlerts = &v1alpha1.GitHubSecretScanningAlerts{Enabled: true}
			}
			fc := &fakeResetClient{}
			r, _ := newResetReconciler(t, fc, integ, mixed.DeepCopy())
			resetDone(t, r)
			if !slices.Equal(fc.opened, tt.wantOpened) {
				t.Errorf("code-scanning reopens = %v, want %v", fc.opened, tt.wantOpened)
			}
			if !slices.Equal(fc.reopened, tt.wantReopened) {
				t.Errorf("secret-scanning reopens = %v, want %v", fc.reopened, tt.wantReopened)
			}
		})
	}
}

func TestRunResetClosesWhenDeleteUnauthorized(t *testing.T) {
	tracked := projectable(v1alpha1.PhaseDismissed)
	tracked.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7}
	fc := &fakeResetClient{unauthorized: true}
	r, c := newResetReconciler(t, fc, testIntegration(), tracked)

	resetDone(t, r)
	if len(fc.deleted) != 0 {
		t.Errorf("deleted issues = %v, want none", fc.deleted)
	}
	if want := []string{"acme/orders#7"}; !slices.Equal(fc.closed, want) {
		t.Errorf("closed issues = %v, want %v", fc.closed, want)
	}

	var findings v1alpha1.FindingList
	if err := c.List(t.Context(), &findings, client.InNamespace("patchy")); err != nil {
		t.Fatalf("list findings: %v", err)
	}
	if len(findings.Items) != 0 {
		t.Errorf("findings = %d after reset, want 0", len(findings.Items))
	}
}

// The benchmark repositories a demo runs against get deleted and recreated
// between runs, so the issues and alerts a reset cleans up may be gone. The
// pipeline resources must still be deleted.
func TestRunResetIgnoresMissingForgeObjects(t *testing.T) {
	tracked := projectable(v1alpha1.PhaseDismissed)
	tracked.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7}
	fc := &fakeResetClient{gone: true}
	r, c := newResetReconciler(t, fc, testIntegration(), tracked)

	integ, wait := reset(t, r, nil)
	finished(t, integ, wait)
	if left := integ.Status.Reset.LeftOver; left != nil {
		t.Errorf("left over = %+v, want the missing issue and alert counted as cleaned up", left)
	}

	var findings v1alpha1.FindingList
	if err := c.List(t.Context(), &findings, client.InNamespace("patchy")); err != nil {
		t.Fatalf("list findings: %v", err)
	}
	if len(findings.Items) != 0 {
		t.Errorf("findings = %d after reset, want 0", len(findings.Items))
	}
}

// A repository that is gone takes its credential with it: the App
// installation lookup 404s before any issue or alert call is made.
func TestRunResetIgnoresMissingRepository(t *testing.T) {
	tracked := projectable(v1alpha1.PhaseDismissed)
	tracked.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7}
	r, c := newResetReconciler(t, &fakeResetClient{}, testIntegration(), tracked)
	r.ClientFor = func(_ context.Context, _ *v1alpha1.Integration, repo ghclient.Repo) (resetClient, error) {
		return nil, notFoundErr(fmt.Sprintf("resolve installation for %s", repo))
	}

	resetDone(t, r)

	var findings v1alpha1.FindingList
	if err := c.List(t.Context(), &findings, client.InNamespace("patchy")); err != nil {
		t.Fatalf("list findings: %v", err)
	}
	if len(findings.Items) != 0 {
		t.Errorf("findings = %d after reset, want 0", len(findings.Items))
	}
}

// A temporary failure keeps the Findings (they carry the issue numbers a
// retry needs) and retries the whole cleanup with backoff, until the retry
// window, counted from the first pass, closes; then the reset finishes and
// reports the issue as left over.
func TestResetRetriesATemporaryFailureThenLeavesItOver(t *testing.T) {
	tracked := projectable(v1alpha1.PhaseDismissed)
	tracked.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7}
	fc := &fakeResetClient{deleteErr: ghStatus(http.StatusBadGateway, "/repos/acme/orders/issues/7", "Bad Gateway")}
	r, c := newResetReconciler(t, fc, testIntegration(), tracked)
	r.ForgeRetry.Window = time.Hour
	countFindings := func() int {
		var findings v1alpha1.FindingList
		if err := c.List(t.Context(), &findings, client.InNamespace("patchy")); err != nil {
			t.Fatalf("list findings: %v", err)
		}
		return len(findings.Items)
	}

	integ, wait := reset(t, r, nil)
	st := integ.Status.Reset
	if wait != 30*time.Second || st.Attempts != 1 || st.CompletedAt != nil || integ.Status.ResetAt != nil {
		t.Fatalf("first pass: wait %v, status %+v; want a retry in 30s, not echoed", wait, st)
	}
	if len(st.Retrying) != 1 || st.Retrying[0].Operation != v1alpha1.ForgeOpDeleteIssue ||
		st.Retrying[0].Samples[0] != "acme/orders#7" || st.Retrying[0].Reason != v1alpha1.ForgeReasonUnavailable {
		t.Errorf("retrying = %+v, want the issue's temporary failure", st.Retrying)
	}
	if n := countFindings(); n != 1 {
		t.Errorf("findings = %d after a retried pass, want 1 (kept for retry)", n)
	}

	// Woken early, the reset waits for its own schedule.
	if _, wait := reset(t, r, integ); wait != 30*time.Second || integ.Status.Reset.Attempts != 1 {
		t.Errorf("early wake: wait %v, attempts %d; want no pass", wait, integ.Status.Reset.Attempts)
	}

	// Past the window, counted from the first pass, the reset finishes.
	r.Now = func() time.Time { return resetClock.Add(time.Hour) }
	integ, wait = reset(t, r, integ)
	finished(t, integ, wait)
	left := integ.Status.Reset.LeftOver
	if len(left) != 1 || left[0].Count != 1 || left[0].Permanent || !strings.Contains(left[0].Hint, "by hand") {
		t.Errorf("left over = %+v, want the issue with the by-hand hint", left)
	}
	if integ.Status.Reset.Retrying != nil || integ.Status.Reset.Attempts != 2 {
		t.Errorf("status = %+v, want two passes and nothing retrying", integ.Status.Reset)
	}
	if n := countFindings(); n != 0 {
		t.Errorf("findings = %d after the reset finished, want 0", n)
	}
}

// A permanent failure does not hold the reset: it finishes at once and
// reports the leftover, with a Warning event.
func TestResetLeavesAPermanentFailureOver(t *testing.T) {
	tracked := projectable(v1alpha1.PhaseDismissed)
	tracked.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7}
	fc := &fakeResetClient{deleteErr: ghStatus(http.StatusForbidden, "/repos/acme/orders/issues/7",
		"Resource not accessible by integration")}
	r, _ := newResetReconciler(t, fc, testIntegration(), tracked)
	events := &fakeEvents{}
	r.Events = events

	integ, wait := reset(t, r, nil)
	finished(t, integ, wait)
	left := integ.Status.Reset.LeftOver
	if len(left) != 1 || left[0].Reason != v1alpha1.ForgeReasonForbidden || !left[0].Permanent ||
		integ.Status.Reset.Attempts != 1 {
		t.Errorf("left over = %+v, want the refused delete after one pass", left)
	}
	if len(events.notes) != 1 || !strings.Contains(events.notes[0], "left 1 objects behind") {
		t.Errorf("events = %q, want one Warning", events.notes)
	}
}

// A rate limit holds the reset until it lifts without spending an attempt.
func TestResetWaitsOutARateLimit(t *testing.T) {
	tracked := projectable(v1alpha1.PhaseDismissed)
	tracked.Status.Tracking = &v1alpha1.TrackingStatus{Integration: "gh", IssueNumber: 7}
	until := resetClock.Add(10 * time.Minute)
	fc := &fakeResetClient{deleteErr: &ghclient.RateLimitedError{Until: until, Reason: ghclient.ReasonSecondary}}
	r, _ := newResetReconciler(t, fc, testIntegration(), tracked)

	integ, wait := reset(t, r, nil)
	st := integ.Status.Reset
	if wait < 10*time.Minute || wait > 11*time.Minute || st.Attempts != 0 || st.RateLimit == nil ||
		st.CompletedAt != nil {
		t.Fatalf("wait %v, status %+v; want a held reset with no attempt spent", wait, st)
	}

	fc.deleteErr = nil
	r.Now = func() time.Time { return until.Add(time.Minute) }
	integ, wait = reset(t, r, integ)
	finished(t, integ, wait)
	if integ.Status.Reset.RateLimit != nil || integ.Status.Reset.Attempts != 1 {
		t.Errorf("status = %+v, want the hold cleared after one pass", integ.Status.Reset)
	}
}

// A new request starts a fresh record: its own window and attempts.
func TestResetNewRequestStartsAfresh(t *testing.T) {
	r, _ := newResetReconciler(t, &fakeResetClient{}, testIntegration())
	integ, wait := reset(t, r, nil)
	finished(t, integ, wait)

	resetClock = resetClock.Add(time.Hour)
	t.Cleanup(func() { resetClock = resetClock.Add(-time.Hour) })
	r.Now = func() time.Time { return resetClock }
	integ, wait = reset(t, r, integ)
	finished(t, integ, wait)
	if st := integ.Status.Reset; st.Attempts != 1 || !st.StartedAt.Time.Equal(resetClock) {
		t.Errorf("status = %+v, want a fresh record for the new request", st)
	}
}

func TestConsumeResetDropsDedupAndEchoes(t *testing.T) {
	fc := &fakeResetClient{}
	r, _ := newResetReconciler(t, fc, testIntegration())
	dropped := false
	r.ResetDedup = func() { dropped = true }

	integ, wait := reset(t, r, nil)
	finished(t, integ, wait)
	if !dropped {
		t.Error("dedup window not dropped")
	}
	if !integ.Status.ResetAt.Time.Equal(resetClock) {
		t.Errorf("status.resetAt = %v, want the request echoed", integ.Status.ResetAt)
	}
}

// listItems extracts the items of any ObjectList via the meta accessor.
func listItems(t *testing.T, list client.ObjectList) []client.Object {
	t.Helper()
	items, err := meta.ExtractList(list)
	if err != nil {
		t.Fatalf("extract list: %v", err)
	}
	out := make([]client.Object, 0, len(items))
	for _, it := range items {
		out = append(out, it.(client.Object))
	}
	return out
}
