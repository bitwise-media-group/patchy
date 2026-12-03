// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/ghas"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/kube"
	"github.com/bitwise-media-group/patchy/internal/webhook"
)

// noSleep records the waits a fetch asks for without waiting.
type noSleep struct{ waits []time.Duration }

func (s *noSleep) sleep(_ context.Context, d time.Duration) error {
	s.waits = append(s.waits, d)
	return nil
}

// recoveryHarness is a receiver for one PAT Integration against a fake
// GitHub whose alert endpoint answers from alert.
type recoveryHarness struct {
	receiver *Receiver
	client   client.Client
	sleeps   *noSleep
	events   *fakeEvents
	calls    atomic.Int32
}

func newRecoveryHarness(t *testing.T, alert func(n int32, w http.ResponseWriter)) *recoveryHarness {
	t.Helper()
	h := &recoveryHarness{sleeps: &noSleep{}, events: &fakeEvents{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/orders/code-scanning/alerts/42", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		alert(h.calls.Add(1), w)
	})
	srv := httptest.NewServer(http.StripPrefix("/api/v3", mux))
	t.Cleanup(srv.Close)

	integ := testIntegration()
	integ.Spec.GitHub.BaseURL = srv.URL
	secret := &corev1.Secret{Name: "creds", Namespace: "patchy", Data: map[string][]byte{"token": []byte("pat")}}
	h.client = fake.NewClientBuilder().
		WithScheme(kube.Scheme()).
		WithObjects(integ, secret).
		WithStatusSubresource(&v1alpha1.Finding{}, &v1alpha1.BackfillRequest{}).
		WithIndex(&v1alpha1.Finding{}, KeyHashIndex, KeyHashIndexer).
		Build()
	h.receiver = &Receiver{
		Reader:     h.client,
		Creds:      NewCreds(h.client),
		Ingest:     &Ingestor{Client: h.client, Namespace: "patchy", Window: time.Hour},
		Namespace:  "patchy",
		FetchRetry: FetchRetry{Sleep: h.sleeps.sleep},
		Recovery:   &Recovery{Client: h.client, Namespace: "patchy", Now: func() time.Time { return testClock }},
		Events:     h.events,
	}
	return h
}

func (h *recoveryHarness) deliver(t *testing.T) error {
	t.Helper()
	return h.receiver.handleGitHub(t.Context(), webhook.Event{Type: ghas.EventType, Payload: []byte(`{
		"action": "created", "alert": {"number": 42},
		"repository": {"name": "orders", "owner": {"login": "acme"}}
	}`)})
}

func serverError(_ int32, w http.ResponseWriter) {
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write([]byte(`{"message":"Bad Gateway"}`))
}

// A fetch that fails for a temporary reason is retried in the process with
// the forge backoff, and a later success ingests the alert as usual.
func TestReceiverRetriesATemporaryFetchFailure(t *testing.T) {
	h := newRecoveryHarness(t, func(n int32, w http.ResponseWriter) {
		if n == 1 {
			serverError(n, w)
			return
		}
		_, _ = w.Write([]byte(`{"number":42,"state":"open","rule":{"id":"js/xss","severity":"error"}}`))
	})
	if err := h.deliver(t); err != nil {
		t.Fatalf("deliver() error = %v", err)
	}
	if !slices.Equal(h.sleeps.waits, []time.Duration{30 * time.Second}) {
		t.Errorf("waits = %v, want one 30s backoff", h.sleeps.waits)
	}
	var findings v1alpha1.FindingList
	if err := h.client.List(t.Context(), &findings); err != nil || len(findings.Items) != 1 {
		t.Errorf("findings = %d (%v), want the alert ingested", len(findings.Items), err)
	}
	if n := h.receiver.Recovery.Pending("gh"); n != 0 {
		t.Errorf("pending recovery = %d, want none", n)
	}
}

// A fetch that keeps failing is given up after three tries: the handler
// error names the reason for the metric, the Integration gets a Warning,
// and the repository is filed for a recovery backfill on the next flush.
func TestReceiverFilesARecoveryBackfill(t *testing.T) {
	h := newRecoveryHarness(t, serverError)
	err := h.deliver(t)
	if got := webhook.ErrorReason(err); got != v1alpha1.ForgeReasonUnavailable {
		t.Fatalf("deliver() error = %v, reason %q; want Unavailable", err, got)
	}
	if h.calls.Load() != 3 || !slices.Equal(h.sleeps.waits, []time.Duration{30 * time.Second, time.Minute}) {
		t.Errorf("calls %d, waits %v; want three tries 30s and 1m apart", h.calls.Load(), h.sleeps.waits)
	}
	if len(h.events.notes) != 1 || !strings.Contains(h.events.notes[0], "recovery backfill") {
		t.Errorf("events = %q, want one Warning", h.events.notes)
	}

	// A second lost delivery for the same repository files nothing more.
	_ = h.deliver(t)
	h.receiver.Recovery.Flush(t.Context())
	reqs := recoveryRequests(t, h.client)
	if len(reqs) != 1 {
		t.Fatalf("recovery requests = %d, want 1", len(reqs))
	}
	b := reqs[0]
	if b.Spec.Via != v1alpha1.BackfillViaRecovery || b.Spec.RequestedBy != v1alpha1.BackfillRecoveryRequester ||
		b.Spec.IntegrationRef.Name != "gh" || !slices.Equal(b.Spec.Repositories, []string{"acme/orders"}) {
		t.Errorf("request spec = %+v, want a recovery of acme/orders", b.Spec)
	}

	// The open request covers the next lost delivery: nothing new is filed.
	_ = h.deliver(t)
	h.receiver.Recovery.Flush(t.Context())
	if n := len(recoveryRequests(t, h.client)); n != 1 {
		t.Errorf("recovery requests = %d after a covered loss, want still 1", n)
	}
	if n := h.receiver.Recovery.Pending("gh"); n != 0 {
		t.Errorf("pending = %d, want the covered repository dropped", n)
	}
}

// A refusal retrying cannot fix is given up at once, with its reason.
func TestReceiverGivesUpAPermanentFailureAtOnce(t *testing.T) {
	h := newRecoveryHarness(t, func(_ int32, w http.ResponseWriter) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
	})
	err := h.deliver(t)
	if got := webhook.ErrorReason(err); got != v1alpha1.ForgeReasonForbidden || h.calls.Load() != 1 {
		t.Errorf("reason %q after %d calls, want Forbidden after one", got, h.calls.Load())
	}
	if n := h.receiver.Recovery.Pending("gh"); n != 1 {
		t.Errorf("pending = %d, want the repository collected", n)
	}
}

// A short rate limit is waited out in the process; a long one is not.
func TestFetchRetryRateLimits(t *testing.T) {
	now := testClock
	p := FetchRetry{Now: func() time.Time { return now }}
	short := &ghclient.RateLimitedError{Until: now.Add(time.Minute), Reason: ghclient.ReasonSecondary}
	if wait, ok := p.retryAfter(1, short); !ok || wait != time.Minute {
		t.Errorf("retryAfter(short limit) = %v, %v; want a 1m wait", wait, ok)
	}
	long := &ghclient.RateLimitedError{Until: now.Add(time.Hour), Reason: ghclient.ReasonPrimary}
	if _, ok := p.retryAfter(1, long); ok {
		t.Error("retryAfter(long limit) retries, want it handed to recovery")
	}
	if _, ok := p.retryAfter(3, short); ok {
		t.Error("retryAfter(third attempt) retries, want the attempts bounded")
	}
	fe := &FetchError{Limited: true, Err: long}
	if got := webhook.ErrorReason(fmt.Errorf("ghas: fetch: %w", fe)); got != "RateLimited" {
		t.Errorf("ErrorReason(limited) = %q, want RateLimited", got)
	}
}

// A repository a recovery request named within the cooldown is held back,
// not dropped, and filed once the cooldown lapses; past fifty repositories
// the request names owners.
func TestRecoveryFlushCooldownAndOwners(t *testing.T) {
	done := &v1alpha1.BackfillRequest{
		Name: "recovery-old", Namespace: "patchy", CreationTimestamp: metav1.NewTime(testClock.Add(-time.Minute)),
		Spec: v1alpha1.BackfillRequestSpec{
			IntegrationRef: v1alpha1.LocalObjectReference{Name: "gh"}, RequestedBy: v1alpha1.BackfillRecoveryRequester,
			Repositories: []string{"acme/orders"}, Via: v1alpha1.BackfillViaRecovery,
		},
		Status: v1alpha1.BackfillRequestStatus{Phase: v1alpha1.BackfillComplete},
	}
	c := fake.NewClientBuilder().WithScheme(kube.Scheme()).WithObjects(done).Build()
	now := testClock
	rec := &Recovery{Client: c, Namespace: "patchy", Now: func() time.Time { return now }}

	rec.Add("gh", ghclient.Repo{Owner: "acme", Name: "orders"})
	rec.Flush(t.Context())
	if n := len(recoveryRequests(t, c)); n != 1 || rec.Pending("gh") != 1 {
		t.Fatalf("requests %d, pending %d; want the repository held through the cooldown", n, rec.Pending("gh"))
	}
	now = now.Add(defaultRecoveryCooldown)
	rec.Flush(t.Context())
	if n := len(recoveryRequests(t, c)); n != 2 || rec.Pending("gh") != 0 {
		t.Errorf("requests %d, pending %d; want it filed once the cooldown lapsed", n, rec.Pending("gh"))
	}

	for i := range 60 {
		rec.Add("gh", ghclient.Repo{Owner: fmt.Sprintf("org%d", i%2), Name: fmt.Sprintf("repo-%d", i)})
	}
	rec.Flush(t.Context())
	reqs := recoveryRequests(t, c)
	if n := len(reqs); n != 3 || !slices.ContainsFunc(reqs, func(b v1alpha1.BackfillRequest) bool {
		return slices.Equal(b.Spec.Repositories, []string{"org0/", "org1/"})
	}) {
		t.Errorf("requests = %+v, want a third naming one prefix per owner", reqs)
	}
}

func TestRecoveryEntriesSplit(t *testing.T) {
	repos := make([]ghclient.Repo, 0, 120)
	for i := range 120 {
		repos = append(repos, ghclient.Repo{Owner: fmt.Sprintf("o%03d", i), Name: "r"})
	}
	got := recoveryEntries(repos)
	if len(got) != 3 || len(got[0]) != 50 || len(got[2]) != 20 || got[0][0] != "o000/" {
		t.Errorf("recoveryEntries(120 owners) = %d chunks, want 50+50+20 owner prefixes", len(got))
	}
}

// recoveryRequests lists the recovery BackfillRequests.
func recoveryRequests(t *testing.T, c client.Client) []v1alpha1.BackfillRequest {
	t.Helper()
	var list v1alpha1.BackfillRequestList
	if err := c.List(t.Context(), &list); err != nil {
		t.Fatalf("list backfill requests: %v", err)
	}
	var out []v1alpha1.BackfillRequest
	for _, b := range list.Items {
		if b.Spec.Via == v1alpha1.BackfillViaRecovery {
			out = append(out, b)
		}
	}
	return out
}
