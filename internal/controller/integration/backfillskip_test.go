// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/pkg/source"
)

// ghStatus is GitHub answering path with status and message.
func ghStatus(status int, path, message string) error {
	return &github.ErrorResponse{
		Response: &http.Response{
			StatusCode: status,
			Request:    &http.Request{Method: http.MethodGet, URL: &url.URL{Path: path}},
		},
		Message: message,
	}
}

// refused is GitHub refusing to list o/name's alerts.
func refused(name string) repoErr {
	return repoErr{
		repo: ghclient.Repo{Owner: "o", Name: name},
		err: ghStatus(http.StatusForbidden, "/repos/o/"+name+"/code-scanning/alerts",
			"Resource not accessible by integration"),
	}
}

// fakeEvents records the Warnings the reconciler emits.
type fakeEvents struct{ notes []string }

func (f *fakeEvents) Eventf(_ runtime.Object, _ runtime.Object, eventtype, reason, action, note string, args ...any) {
	if eventtype == corev1.EventTypeWarning && reason == v1alpha1.ReasonForgeError {
		f.notes = append(f.notes, action+": "+fmt.Sprintf(note, args...))
	}
}

// A repository the App may not list is skipped and the walk carries on:
// the request completes with the alerts it could list and a summary of
// what it skipped (#762).
func TestReconcileBackfillSkipsRefusedRepositories(t *testing.T) {
	lister := &fakeLister{
		findings: []source.Finding{testSourceFinding(42)},
		complete: true,
		repoErrs: []repoErr{refused("locked"), refused("secret"), refused("locked")},
	}
	r, _ := newBackfillReconciler(t, testIntegration(), backfillRequest("o/"), lister, true)
	events := &fakeEvents{}
	r.Events = events

	_, bfr := reconcileBackfill(t, r)
	st := bfr.Status
	if st.Phase != v1alpha1.BackfillComplete || st.Listed != 1 || st.Ingested != 1 || st.Attempts != 1 {
		t.Fatalf("status = %+v, want Complete with the listable alert ingested", st)
	}
	if st.SkippedRepositories != 2 || len(st.Skipped) != 1 {
		t.Fatalf("skipped %d, %+v; want 2 repositories in one entry", st.SkippedRepositories, st.Skipped)
	}
	s := st.Skipped[0]
	if s.Operation != v1alpha1.ForgeOpListAlerts || s.Reason != v1alpha1.ForgeReasonForbidden || s.Count != 2 ||
		strings.Join(s.Samples, ",") != "o/locked,o/secret" || !strings.Contains(s.Hint, "backfill again") {
		t.Errorf("summary = %+v, want the refused listings", s)
	}
	if len(events.notes) != 1 || !strings.Contains(events.notes[0], "skipped 2 repositories") {
		t.Errorf("events = %q, want one Warning for the kind of skip", events.notes)
	}
}

// A request naming exact repositories that are all refused lists nothing:
// it fails, with the skips saying why.
func TestReconcileBackfillFailsWhenNothingListed(t *testing.T) {
	lister := &fakeLister{complete: true, repoErrs: []repoErr{refused("locked")}}
	r, _ := newBackfillReconciler(t, testIntegration(), backfillRequest("O/Locked"), lister, true)

	_, bfr := reconcileBackfill(t, r)
	if st := bfr.Status; st.Phase != v1alpha1.BackfillFailed || st.SkippedRepositories != 1 || st.Error == "" {
		t.Errorf("status = %+v, want Failed with the skip", st)
	}
}

// A temporary failure on one repository is not skipped: the walk ends and
// the reconciler retries it whole.
func TestReconcileBackfillRetriesATemporaryRepositoryFailure(t *testing.T) {
	lister := &fakeLister{complete: true, repoErrs: []repoErr{{
		repo: ghclient.Repo{Owner: "o", Name: "flaky"},
		err:  ghStatus(http.StatusBadGateway, "/repos/o/flaky/code-scanning/alerts", "Bad Gateway"),
	}}}
	r, _ := newBackfillReconciler(t, testIntegration(), backfillRequest("o/"), lister, true)

	_, bfr := reconcileBackfill(t, r)
	if st := bfr.Status; st.Phase != v1alpha1.BackfillPending || st.Attempts != 1 || st.SkippedRepositories != 0 {
		t.Errorf("status = %+v, want Pending for a retry, nothing skipped", st)
	}
}

// A rate limit holds the request until it lifts, without spending an
// attempt; the next walk clears the hold.
func TestReconcileBackfillWaitsOutARateLimit(t *testing.T) {
	until := testClock.Add(20 * time.Minute)
	lister := &fakeLister{err: &ghclient.RateLimitedError{Until: until, Reason: ghclient.ReasonPrimary}}
	r, _ := newBackfillReconciler(t, testIntegration(), backfillRequest(), lister, true)

	res, bfr := reconcileBackfill(t, r)
	st := bfr.Status
	if st.Phase != v1alpha1.BackfillPending || st.Attempts != 0 || st.RateLimit == nil ||
		!st.RateLimit.Until.Time.Equal(until) || st.RateLimit.Operation != v1alpha1.ForgeOpListAlerts {
		t.Fatalf("status = %+v, want a held request with no attempt spent", st)
	}
	if res.RequeueAfter < 20*time.Minute || res.RequeueAfter > 21*time.Minute {
		t.Errorf("requeue = %v, want the limit's deadline plus jitter", res.RequeueAfter)
	}

	lister.err, lister.complete = nil, true
	_, bfr = reconcileBackfill(t, r)
	if st := bfr.Status; st.Phase != v1alpha1.BackfillComplete || st.RateLimit != nil || st.Attempts != 1 {
		t.Errorf("after the limit: %+v, want Complete with the hold cleared", st)
	}
}

// The forge refusing the credential itself is final: no retry can fix it.
func TestReconcileBackfillFailsOnARefusedCredential(t *testing.T) {
	lister := &fakeLister{err: ghStatus(http.StatusUnauthorized, "/app/installations", "Bad credentials")}
	r, _ := newBackfillReconciler(t, testIntegration(), backfillRequest(), lister, true)

	_, bfr := reconcileBackfill(t, r)
	if st := bfr.Status; st.Phase != v1alpha1.BackfillFailed || st.Attempts != 1 {
		t.Errorf("status = %+v, want Failed at once", st)
	}
}
