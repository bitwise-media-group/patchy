// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package source

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/artifact"
)

// ownedRepository is a Repository owned by a Finding in phase, as the
// investigation gate creates it.
func ownedRepository(name string, phase v1alpha1.Phase) (*v1alpha1.Finding, *v1alpha1.Repository) {
	fnd := &v1alpha1.Finding{
		Name: "finding-" + name, Namespace: "patchy", UID: types.UID("uid-" + name),
		Status: v1alpha1.FindingStatus{Phase: phase},
	}
	repo := &v1alpha1.Repository{
		Name: "finding-" + name + "-src", Namespace: "patchy",
		Labels: map[string]string{v1alpha1.LabelFinding: fnd.Name},
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(fnd, v1alpha1.GroupVersion.WithKind("Finding")),
		},
		Spec: v1alpha1.RepositorySpec{URL: "https://github.com/acme/orders"},
	}
	return fnd, repo
}

func reconcileNamed(t *testing.T, r *RepositoryReconciler, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: name})
	if err != nil {
		t.Fatalf("Reconcile(%s): %v", name, err)
	}
	return res
}

func getNamed(t *testing.T, c client.Client, name string) *v1alpha1.Repository {
	t.Helper()
	var out v1alpha1.Repository
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: name}, &out); err != nil {
		t.Fatalf("Get(%s): %v", name, err)
	}
	return &out
}

// TestRestartWithMixedPhases is the regression for the stranded-queue
// rollout: after a restart (empty store, statuses still advertising the old
// URLs as Ready), a Repository whose finding can launch a run is re-fetched
// and Ready under a fresh URL, one whose finding cannot is withdrawn without
// a fetch, and neither writes its status again once settled.
func TestRestartWithMixedPhases(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headSHA: "abc123", tarball: "tar-bytes"}
	activeF, active := ownedRepository("active", v1alpha1.PhaseQueued)
	idleF, idle := ownedRepository("idle", v1alpha1.PhaseInvestigating)
	r, c := harness(t, gh, testForge("gh"), activeF, active, idleF, idle)
	reconcileNamed(t, r, active.Name)
	reconcileNamed(t, r, idle.Name)
	before := getNamed(t, c, active.Name).Status.Artifact

	// The idle finding moves on; then the controller restarts.
	idleF = &v1alpha1.Finding{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-idle"}, idleF); err != nil {
		t.Fatal(err)
	}
	idleF.Status.Phase = v1alpha1.PhaseInReview
	if err := c.Status().Update(t.Context(), idleF); err != nil {
		t.Fatal(err)
	}
	fresh, err := artifact.NewStore(t.TempDir(), "http://arts.local")
	if err != nil {
		t.Fatal(err)
	}
	r.Artifacts = fresh
	calls := gh.tarballCalls

	reconcileNamed(t, r, active.Name)
	reconcileNamed(t, r, idle.Name)

	got := getNamed(t, c, active.Name)
	if !got.ArtifactReady() || got.Status.Artifact.URL == before.URL {
		t.Errorf("active artifact = %+v ready=%v, want re-fetched under a fresh URL",
			got.Status.Artifact, got.ArtifactReady())
	}
	if gh.tarballCalls != calls+1 {
		t.Errorf("tarball downloads = %d, want exactly one (the active Repository)", gh.tarballCalls-calls)
	}
	gone := getNamed(t, c, idle.Name)
	ready := meta.FindStatusCondition(gone.Status.Conditions, v1alpha1.ConditionReady)
	if gone.Status.Artifact != nil || ready == nil || ready.Reason != ReasonInactive {
		t.Errorf("idle artifact %+v ready %+v, want none and Ready=False/Inactive", gone.Status.Artifact, ready)
	}
	if gone.Status.ResolvedSHA != "abc123" {
		t.Errorf("idle resolvedSHA = %q, want the pin kept", gone.Status.ResolvedSHA)
	}

	// Settled: further passes write nothing, so nothing re-queues itself.
	rvActive, rvIdle := got.ResourceVersion, gone.ResourceVersion
	for range 3 {
		reconcileNamed(t, r, active.Name)
		reconcileNamed(t, r, idle.Name)
	}
	if rv := getNamed(t, c, active.Name).ResourceVersion; rv != rvActive {
		t.Errorf("active Repository rewritten (%s → %s) with nothing changed", rvActive, rv)
	}
	if rv := getNamed(t, c, idle.Name).ResourceVersion; rv != rvIdle {
		t.Errorf("idle Repository rewritten (%s → %s) with nothing changed", rvIdle, rv)
	}
}

// TestRestartWithdrawsArtifactBeforeFetching: while the re-fetch cannot
// happen (the forge is backing off), the status stops advertising the lost
// artifact, so no run launches from it.
func TestRestartWithdrawsArtifactBeforeFetching(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headSHA: "abc123", tarball: "tar-bytes"}
	fnd, repo := ownedRepository("a", v1alpha1.PhaseRemediating)
	r, c := harness(t, gh, testForge("gh"), fnd, repo)
	reconcileNamed(t, r, repo.Name)

	// Restart, with a fetch failure still backing off.
	cur := getNamed(t, c, repo.Name)
	retryAt := metav1.NewTime(repoClock.Add(time.Hour))
	cur.Status.ForgeError = &v1alpha1.ForgeError{
		Operation: v1alpha1.ForgeOpFetchRepository, Reason: v1alpha1.ForgeReasonUnavailable,
		Attempts: 1, RetryAt: &retryAt,
	}
	if err := c.Status().Update(t.Context(), cur); err != nil {
		t.Fatal(err)
	}
	fresh, err := artifact.NewStore(t.TempDir(), "http://arts.local")
	if err != nil {
		t.Fatal(err)
	}
	r.Artifacts = fresh
	r.Now = func() time.Time { return repoClock }

	if res := reconcileNamed(t, r, repo.Name); res.RequeueAfter <= 0 {
		t.Errorf("result = %+v, want the backoff to hold the fetch", res)
	}
	got := getNamed(t, c, repo.Name)
	ready := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady)
	if got.Status.Artifact != nil || ready == nil || ready.Reason != ReasonArtifactMissing {
		t.Errorf("artifact %+v ready %+v, want none and Ready=False/ArtifactMissing", got.Status.Artifact, ready)
	}
}

// TestSameShaFetchedOnce: two findings' Repositories at the same repository
// and SHA share one download and one URL.
func TestSameShaFetchedOnce(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headSHA: "abc123", tarball: "tar-bytes"}
	f1, r1 := ownedRepository("one", v1alpha1.PhaseEnhanced)
	f2, r2 := ownedRepository("two", v1alpha1.PhaseEnhanced)
	r, c := harness(t, gh, testForge("gh"), f1, r1, f2, r2)
	reconcileNamed(t, r, r1.Name)
	reconcileNamed(t, r, r2.Name)

	if gh.tarballCalls != 1 {
		t.Errorf("tarball downloads = %d, want 1 for one repository at one SHA", gh.tarballCalls)
	}
	a, b := getNamed(t, c, r1.Name).Status.Artifact, getNamed(t, c, r2.Name).Status.Artifact
	if a == nil || b == nil || a.URL != b.URL {
		t.Errorf("artifacts %+v and %+v, want one shared URL", a, b)
	}
}

// TestInactiveFindingNeverFetches: a Repository whose finding cannot launch
// a run does not call the forge at all.
func TestInactiveFindingNeverFetches(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headSHA: "abc123", tarball: "tar-bytes"}
	fnd, repo := ownedRepository("held", v1alpha1.PhaseAwaitingApproval)
	r, c := harness(t, gh, testForge("gh"), fnd, repo)
	reconcileNamed(t, r, repo.Name)

	if gh.headCalls != 0 || gh.tarballCalls != 0 {
		t.Errorf("forge calls head=%d tarball=%d, want none", gh.headCalls, gh.tarballCalls)
	}
	if got := getNamed(t, c, repo.Name); got.ArtifactReady() {
		t.Errorf("Repository Ready for an inactive finding: %+v", got.Status)
	}
}

// TestStalledFetchResumesOnFindingRetry: a remediation retry never passes
// the investigation gate, so the finding's own spec.retry must release a
// stalled fetch.
func TestStalledFetchResumesOnFindingRetry(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headSHA: "abc123", tarball: "tar-bytes"}
	fnd, repo := ownedRepository("retry", v1alpha1.PhaseQueued)
	stalledAt := metav1.NewTime(repoClock)
	repo.Status = v1alpha1.RepositoryStatus{ForgeError: &v1alpha1.ForgeError{
		Operation: v1alpha1.ForgeOpFetchRepository, Reason: v1alpha1.ForgeReasonNotFound,
		Attempts: 1, StalledAt: &stalledAt,
	}}
	r, c := harness(t, gh, testForge("gh"), fnd, repo)
	r.Now = func() time.Time { return repoClock.Add(time.Hour) }

	reconcileNamed(t, r, repo.Name)
	if gh.tarballCalls != 0 {
		t.Fatalf("stalled fetch ran without a retry")
	}

	fnd.Spec.Retry = &v1alpha1.ActionRequest{By: "alice", At: metav1.NewTime(repoClock.Add(time.Minute))}
	if err := c.Update(t.Context(), fnd); err != nil {
		t.Fatal(err)
	}
	reconcileNamed(t, r, repo.Name)
	if got := getNamed(t, c, repo.Name); !got.ArtifactReady() || got.Status.ForgeError != nil {
		t.Errorf("after the finding's retry: %+v, want Ready with the forge error cleared", got.Status)
	}
}

func TestFindingChangePredicate(t *testing.T) {
	base := &v1alpha1.Finding{Name: "f", Status: v1alpha1.FindingStatus{Phase: v1alpha1.PhaseQueued}}
	phase := base.DeepCopy()
	phase.Status.Phase = v1alpha1.PhaseRemediating
	retried := base.DeepCopy()
	retried.Spec.Retry = &v1alpha1.ActionRequest{By: "alice", At: metav1.NewTime(repoClock)}
	other := base.DeepCopy()
	other.Status.LastFailureReason = "noise"

	p := FindingChangePredicate()
	cases := []struct {
		name string
		new  *v1alpha1.Finding
		want bool
	}{
		{"phase change", phase, true},
		{"retry", retried, true},
		{"unrelated status", other, false},
	}
	for _, tc := range cases {
		if got := p.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: tc.new}); got != tc.want {
			t.Errorf("%s: Update = %v, want %v", tc.name, got, tc.want)
		}
	}
	if p.Create(event.CreateEvent{Object: base}) {
		t.Error("Create passed; a new finding has no Repository")
	}
}

func TestFindingCacheTransform(t *testing.T) {
	retry := &v1alpha1.ActionRequest{By: "alice", At: metav1.NewTime(repoClock)}
	in := &v1alpha1.Finding{
		Name: "f", Namespace: "patchy", UID: "u", ResourceVersion: "7",
		Spec:   v1alpha1.FindingSpec{Title: "big", Retry: retry},
		Status: v1alpha1.FindingStatus{Phase: v1alpha1.PhaseQueued, LastFailureReason: "x"},
	}
	out, err := FindingCacheTransform(in)
	if err != nil {
		t.Fatal(err)
	}
	f := out.(*v1alpha1.Finding)
	if f.Name != "f" || f.UID != "u" || f.ResourceVersion != "7" || f.Status.Phase != v1alpha1.PhaseQueued ||
		f.Spec.Retry != retry {
		t.Errorf("transform lost what the reconciler reads: %+v", f)
	}
	if f.Spec.Title != "" || f.Status.LastFailureReason != "" {
		t.Errorf("transform kept fields the reconciler never reads: %+v", f)
	}
	repo := &v1alpha1.Repository{Name: "r"}
	if got, _ := FindingCacheTransform(repo); got != repo {
		t.Error("transform touched a non-Finding")
	}
}

// TestSharedRepositoryHeldWhileAnyOwnerActive: a Repository shared by
// several findings keeps its artifact while any of them can launch a run,
// and drops it once none can.
func TestSharedRepositoryHeldWhileAnyOwnerActive(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headSHA: "abc123", tarball: "tar-bytes"}
	idle, repo := ownedRepository("idle", v1alpha1.PhaseInReview)
	active := &v1alpha1.Finding{
		Name: "finding-active", Namespace: "patchy", UID: "uid-active",
		Status: v1alpha1.FindingStatus{Phase: v1alpha1.PhaseQueued},
	}
	repo.Name = "src-shared"
	repo.OwnerReferences = []metav1.OwnerReference{
		{APIVersion: v1alpha1.GroupVersion.String(), Kind: "Finding", Name: idle.Name, UID: idle.UID},
		{APIVersion: v1alpha1.GroupVersion.String(), Kind: "Finding", Name: active.Name, UID: active.UID},
		// An owner already deleted: garbage collection has not dropped it yet.
		{APIVersion: v1alpha1.GroupVersion.String(), Kind: "Finding", Name: "finding-gone", UID: "uid-gone"},
	}
	r, c := harness(t, gh, testForge("gh"), idle, active, repo)
	reconcileNamed(t, r, repo.Name)
	if got := getNamed(t, c, repo.Name); !got.ArtifactReady() {
		t.Fatalf("shared Repository with an active owner = %+v, want Ready", got.Status)
	}

	active.Status.Phase = v1alpha1.PhaseInReview
	if err := c.Status().Update(t.Context(), active); err != nil {
		t.Fatal(err)
	}
	reconcileNamed(t, r, repo.Name)
	got := getNamed(t, c, repo.Name)
	ready := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady)
	if got.Status.Artifact != nil || ready == nil || ready.Reason != ReasonInactive {
		t.Errorf("all owners idle: artifact %+v ready %+v, want released", got.Status.Artifact, ready)
	}
}

func TestRepositoryOwnerIndexer(t *testing.T) {
	repo := &v1alpha1.Repository{OwnerReferences: []metav1.OwnerReference{
		{Kind: "Finding", Name: "a"}, {Kind: "Forge", Name: "x"}, {Kind: "Finding", Name: "b"},
	}}
	got := RepositoryOwnerIndexer(repo)
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("RepositoryOwnerIndexer = %v, want [a b]", got)
	}
}

// TestFirstReconcileWithdrawsEveryLostArtifact: after a restart the first
// reconcile, whichever Repository it is for, withdraws every artifact the
// empty store no longer holds, before any download. No Repository waiting
// its turn behind the downloads still looks Ready to a launch.
func TestFirstReconcileWithdrawsEveryLostArtifact(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headSHA: "abc123", tarball: "tar-bytes"}
	f1, r1 := ownedRepository("one", v1alpha1.PhaseQueued)
	f2, r2 := ownedRepository("two", v1alpha1.PhaseRemediating)
	f3, r3 := ownedRepository("three", v1alpha1.PhaseInvestigating)
	r3.Spec.URL = "https://github.com/acme/billing"
	r, c := harness(t, gh, testForge("gh"), f1, r1, f2, r2, f3, r3)
	for _, name := range []string{r1.Name, r2.Name, r3.Name} {
		reconcileNamed(t, r, name)
	}

	// Restart: a new reconciler (its sweep not yet run) over an empty store.
	fresh, err := artifact.NewStore(t.TempDir(), "http://arts.local")
	if err != nil {
		t.Fatal(err)
	}
	r = &RepositoryReconciler{Client: c, Forges: r.Forges, Artifacts: fresh, ClientFor: r.ClientFor}
	reconcileNamed(t, r, r1.Name)

	if got := getNamed(t, c, r1.Name); !got.ArtifactReady() {
		t.Errorf("reconciled Repository = %+v, want Ready again", got.Status)
	}
	for _, name := range []string{r2.Name, r3.Name} {
		got := getNamed(t, c, name)
		ready := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady)
		if got.ArtifactReady() || ready == nil || ready.Reason != ReasonArtifactMissing {
			t.Errorf("%s not yet reconciled = artifact %+v ready %+v, want withdrawn (ArtifactMissing)",
				name, got.Status.Artifact, ready)
		}
	}
}
