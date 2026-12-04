// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package investigation

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// sharedName is the Repository the test finding joins at clock.
func sharedName() string {
	return SharedRepositoryName("https://github.com/acme/orders", "", 0, clock)
}

// secondFinding is another Enhanced finding on the same repository.
func secondFinding() *v1alpha1.Finding {
	f := enhancedFinding()
	f.Name, f.UID = "finding-bb-2", "uid-2"
	return f
}

func gateNamed(t *testing.T, r *GateReconciler, name string) {
	t.Helper()
	if _, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: name}); err != nil {
		t.Fatalf("Reconcile(%s): %v", name, err)
	}
}

func getRepo(t *testing.T, c client.Client, name string) *v1alpha1.Repository {
	t.Helper()
	var repo v1alpha1.Repository
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: name}, &repo); err != nil {
		t.Fatalf("Get repository %s: %v", name, err)
	}
	return &repo
}

func makeReady(t *testing.T, c client.Client, repo *v1alpha1.Repository) {
	t.Helper()
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "ArtifactReady",
	})
	repo.Status.ResolvedSHA = "abc123"
	repo.Status.Artifact = &v1alpha1.Artifact{URL: "http://arts/x.tar.gz", Digest: "d"}
	if err := c.Status().Update(t.Context(), repo); err != nil {
		t.Fatalf("update repo status: %v", err)
	}
}

// TestFindingsShareOneRepository: two findings on one repository admitted
// in the same window join one Repository (one SHA, one download), each as a
// non-controller owner, and both investigations point at it.
func TestFindingsShareOneRepository(t *testing.T) {
	r, c := newGate(t, enhancedFinding(), secondFinding(), testForge())
	gateNamed(t, r, "finding-aa-1")
	gateNamed(t, r, "finding-bb-2")

	var repos v1alpha1.RepositoryList
	if err := c.List(t.Context(), &repos); err != nil {
		t.Fatal(err)
	}
	if len(repos.Items) != 1 {
		t.Fatalf("repositories = %d, want one shared by both findings", len(repos.Items))
	}
	repo := &repos.Items[0]
	if repo.Name != sharedName() || !strings.HasPrefix(repo.Name, "src-") {
		t.Errorf("repository name = %q, want %q", repo.Name, sharedName())
	}
	if len(repo.OwnerReferences) != 2 {
		t.Fatalf("owners = %+v, want both findings", repo.OwnerReferences)
	}
	for _, ref := range repo.OwnerReferences {
		if ref.Controller != nil && *ref.Controller {
			t.Errorf("owner %s is the controller; a shared Repository has none", ref.Name)
		}
	}
	if repo.Labels[v1alpha1.LabelRepoHash] == "" {
		t.Error("shared Repository carries no repo-hash label")
	}

	makeReady(t, c, repo)
	gateNamed(t, r, "finding-aa-1")
	gateNamed(t, r, "finding-bb-2")
	for _, inv := range []string{"finding-aa-1-inv-1", "finding-bb-2-inv-1"} {
		var got v1alpha1.Investigation
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: inv}, &got); err != nil {
			t.Fatalf("Investigation %s: %v", inv, err)
		}
		if got.Spec.RepositoryRef == nil || got.Spec.RepositoryRef.Name != repo.Name {
			t.Errorf("%s repositoryRef = %+v, want %s", inv, got.Spec.RepositoryRef, repo.Name)
		}
	}
}

// TestFindingKeepsItsRepositoryAcrossWindows: a finding that already belongs
// to a Repository keeps it when the window rolls over (its attempts and its
// remediation see one tree), while a finding arriving in the new window gets
// a new Repository, pinned to the head of that moment.
func TestFindingKeepsItsRepositoryAcrossWindows(t *testing.T) {
	r, c := newGate(t, enhancedFinding(), secondFinding(), testForge())
	gateNamed(t, r, "finding-aa-1")
	first := sharedName()

	later := clock.Add(2 * DefaultRepositoryShareWindow)
	r.Now = func() time.Time { return later }
	gateNamed(t, r, "finding-aa-1")
	gateNamed(t, r, "finding-bb-2")

	var repos v1alpha1.RepositoryList
	if err := c.List(t.Context(), &repos); err != nil {
		t.Fatal(err)
	}
	if len(repos.Items) != 2 {
		t.Fatalf("repositories = %d, want the first window's and the new one", len(repos.Items))
	}
	if owners := getRepo(t, c, first).OwnerReferences; len(owners) != 1 || owners[0].Name != "finding-aa-1" {
		t.Errorf("first window's owners = %+v, want finding-aa-1 alone", owners)
	}
	next := SharedRepositoryName("https://github.com/acme/orders", "", 0, later)
	if owners := getRepo(t, c, next).OwnerReferences; len(owners) != 1 || owners[0].Name != "finding-bb-2" {
		t.Errorf("new window's owners = %+v, want finding-bb-2 alone", owners)
	}
}

// TestGateKeepsLegacyRepository: a finding with a <finding>-src Repository
// from before shared Repositories keeps using it.
func TestGateKeepsLegacyRepository(t *testing.T) {
	fnd := enhancedFinding()
	legacy := &v1alpha1.Repository{
		Name: fnd.Name + "-src", Namespace: "patchy",
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(fnd, v1alpha1.GroupVersion.WithKind("Finding")),
		},
		Spec: v1alpha1.RepositorySpec{URL: "https://github.com/acme/orders"},
	}
	r, c := newGate(t, fnd, testForge(), legacy)
	makeReady(t, c, getRepo(t, c, legacy.Name))
	gateOnce(t, r)

	var repos v1alpha1.RepositoryList
	if err := c.List(t.Context(), &repos); err != nil {
		t.Fatal(err)
	}
	if len(repos.Items) != 1 {
		t.Errorf("repositories = %d, want only the legacy one", len(repos.Items))
	}
	var inv v1alpha1.Investigation
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-inv-1"}, &inv); err != nil {
		t.Fatalf("Investigation: %v", err)
	}
	if inv.Spec.RepositoryRef == nil || inv.Spec.RepositoryRef.Name != legacy.Name {
		t.Errorf("repositoryRef = %+v, want %s", inv.Spec.RepositoryRef, legacy.Name)
	}
}

func TestSharedRepositoryName(t *testing.T) {
	const url = "https://github.com/acme/orders"
	at := time.Date(2026, 12, 4, 10, 15, 0, 0, time.UTC)
	same := SharedRepositoryName(url, "main", time.Hour, at)
	if got := SharedRepositoryName(url, "main", time.Hour, at.Add(30*time.Minute)); got != same {
		t.Errorf("same window: %q != %q", got, same)
	}
	if got := SharedRepositoryName(url, "main", time.Hour, at.Add(time.Hour)); got == same {
		t.Error("next window kept the name")
	}
	if got := SharedRepositoryName(url, "release", time.Hour, at); got == same {
		t.Error("another branch shares the name")
	}
	if got := SharedRepositoryName(url+"-api", "main", time.Hour, at); got == same {
		t.Error("another repository shares the name")
	}
	if len(same) > 63 {
		t.Errorf("name %q is not a valid object name length", same)
	}
	if got := SharedRepositoryName(url, "main", time.Millisecond, at); got == "" {
		t.Error("a sub-second window produced no name")
	}
}
