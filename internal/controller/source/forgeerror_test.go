// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package source

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	"k8s.io/apimachinery/pkg/api/meta"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

var repoClock = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

func ghError(path string, status int, message string) error {
	u, _ := url.Parse("https://api.github.com" + path)
	return &github.ErrorResponse{
		Response: &http.Response{StatusCode: status, Request: &http.Request{Method: "GET", URL: u}},
		Message:  message,
	}
}

// TestReconcilePermanentForgeErrorStallsUntilRetry: a branch that does not
// exist stalls the Repository at once and stops calling the forge; the
// gate's retry annotation (made after the stall) resumes it.
func TestReconcilePermanentForgeErrorStallsUntilRetry(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", tarball: "tar-bytes",
		headErr: ghError("/repos/acme/orders/git/ref/heads/main", 404, "Not Found")}
	r, c := harness(t, gh, testForge("gh"), testRepository())
	now := repoClock
	r.Now = func() time.Time { return now }

	if res := reconcile(t, r); res.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %v, want none for a stall", res.RequeueAfter)
	}
	repo := getRepo(t, c)
	fe := repo.Status.ForgeError
	if fe == nil || !fe.Stalled() || fe.Reason != v1alpha1.ForgeReasonNotFound ||
		fe.Operation != v1alpha1.ForgeOpFetchRepository {
		t.Fatalf("forgeError = %+v, want a stalled NotFound fetch", fe)
	}
	stalled := meta.FindStatusCondition(repo.Status.Conditions, v1alpha1.ConditionStalled)
	if stalled == nil || stalled.Reason != v1alpha1.ForgeReasonNotFound || stalled.Message == "" {
		t.Errorf("Stalled condition = %+v, want NotFound with a hint", stalled)
	}
	if ready := meta.FindStatusCondition(repo.Status.Conditions, v1alpha1.ConditionReady); ready == nil ||
		ready.Reason != "ResolveFailed" {
		t.Errorf("Ready condition = %+v, want False/ResolveFailed", ready)
	}

	reconcile(t, r)
	if gh.headCalls != 1 {
		t.Errorf("head calls = %d, want 1: a stalled fetch waits for a retry", gh.headCalls)
	}

	// The gate hands on a retry made before the stall: ignored.
	repo.Annotations = map[string]string{v1alpha1.AnnotationRetry: repoClock.Add(-time.Minute).Format(time.RFC3339)}
	if err := c.Update(t.Context(), repo); err != nil {
		t.Fatalf("Update: %v", err)
	}
	reconcile(t, r)
	if gh.headCalls != 1 {
		t.Errorf("head calls = %d after a stale retry, want 1", gh.headCalls)
	}

	repo = getRepo(t, c)
	repo.Annotations[v1alpha1.AnnotationRetry] = repoClock.Add(time.Hour).Format(time.RFC3339)
	if err := c.Update(t.Context(), repo); err != nil {
		t.Fatalf("Update: %v", err)
	}
	gh.headErr, gh.headSHA = nil, "abc123"
	reconcile(t, r)
	repo = getRepo(t, c)
	if repo.Status.ForgeError != nil || !meta.IsStatusConditionTrue(repo.Status.Conditions, v1alpha1.ConditionReady) ||
		meta.FindStatusCondition(repo.Status.Conditions, v1alpha1.ConditionStalled) != nil {
		t.Errorf("after the retry: forgeError %+v conditions %+v; want Ready and clean",
			repo.Status.ForgeError, repo.Status.Conditions)
	}
}

// TestReconcileTransientForgeErrorBacksOff: a 5xx retries with backoff, and
// a pass before it is due does not call the forge.
func TestReconcileTransientForgeErrorBacksOff(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headErr: ghError("/repos/acme/orders", 503, "Unavailable")}
	r, c := harness(t, gh, testForge("gh"), testRepository())
	now := repoClock
	r.Now = func() time.Time { return now }

	if res := reconcile(t, r); res.RequeueAfter != 30*time.Second {
		t.Errorf("RequeueAfter = %v, want 30s", res.RequeueAfter)
	}
	if fe := getRepo(t, c).Status.ForgeError; fe == nil || fe.Stalled() || fe.Attempts != 1 {
		t.Fatalf("forgeError = %+v, want a first retrying attempt", fe)
	}
	now = now.Add(5 * time.Second)
	if res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: repoName}); err != nil ||
		res.RequeueAfter != 25*time.Second || gh.headCalls != 1 {
		t.Errorf("early pass = %+v, %v, %d calls; want a 25s wait and no call", res, err, gh.headCalls)
	}
}
