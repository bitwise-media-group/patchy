// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package investigation

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// TestGateMirrorsStalledRepositoryAndHandsOnRetry: a Finding behind a
// Repository the forge keeps refusing shows why (forgeErrors, Stalled) and
// stays Enhanced rather than being handed off; a human retry reaches the
// Repository as its retry annotation; the mirror clears once it is ready.
func TestGateMirrorsStalledRepositoryAndHandsOnRetry(t *testing.T) {
	stalledAt := metav1.NewTime(clock.Add(-time.Hour))
	fe := v1alpha1.ForgeError{
		Operation: v1alpha1.ForgeOpFetchRepository, Reason: v1alpha1.ForgeReasonNotInstalled, Permanent: true,
		Message: "GET /repos/acme/orders/installation: 404 Not Found", Hint: "Install the App.",
		Attempts: 1, FirstFailedAt: stalledAt, LastFailedAt: stalledAt, StalledAt: &stalledAt,
	}
	// A Repository of an earlier release: one per finding, controlled by it.
	repo := &v1alpha1.Repository{
		Name: "finding-aa-1-src", Namespace: "patchy",
		Labels: map[string]string{v1alpha1.LabelFinding: fndName},
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(enhancedFinding(), v1alpha1.GroupVersion.WithKind("Finding")),
		},
		Spec: v1alpha1.RepositorySpec{URL: "https://github.com/acme/orders"},
		Status: v1alpha1.RepositoryStatus{
			ForgeError: &fe,
			Conditions: []metav1.Condition{
				{
					Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "CredentialInvalid",
					LastTransitionTime: stalledAt,
				},
				{Type: v1alpha1.ConditionStalled, Status: metav1.ConditionTrue, Reason: fe.Reason, LastTransitionTime: stalledAt},
			},
		},
	}
	r, c := newGate(t, enhancedFinding(), testForge(), repo)

	gateOnce(t, r)
	f := getF(t, c)
	if f.Status.Phase != v1alpha1.PhaseEnhanced {
		t.Errorf("phase = %q, want Enhanced: a forge stall waits for a retry, it is not a hand-off", f.Status.Phase)
	}
	if got := v1alpha1.ForgeErrorFor(f.Status.ForgeErrors, v1alpha1.ForgeOpFetchRepository); got == nil ||
		got.Reason != v1alpha1.ForgeReasonNotInstalled {
		t.Fatalf("forgeErrors = %+v, want the repository's mirrored", f.Status.ForgeErrors)
	}
	if !meta.IsStatusConditionTrue(f.Status.Conditions, v1alpha1.ConditionStalled) {
		t.Errorf("conditions = %+v, want Stalled", f.Status.Conditions)
	}

	f.Spec.Retry = &v1alpha1.ActionRequest{By: "alice", At: metav1.NewTime(clock)}
	if err := c.Update(t.Context(), f); err != nil {
		t.Fatalf("Update finding: %v", err)
	}
	gateOnce(t, r)
	var got v1alpha1.Repository
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: repo.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if at := got.Annotations[v1alpha1.AnnotationRetry]; at != clock.Format(time.RFC3339) {
		t.Errorf("retry annotation = %q, want the finding's retry time", at)
	}

	// The fetch succeeds.
	got.Status.ForgeError = nil
	got.Status.Conditions = []metav1.Condition{{
		Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "ArtifactReady", LastTransitionTime: stalledAt,
	}}
	got.Status.Artifact = &v1alpha1.Artifact{URL: "http://arts/x.tar.gz", Digest: "d"}
	if err := c.Status().Update(t.Context(), &got); err != nil {
		t.Fatal(err)
	}
	gateOnce(t, r)
	f = getF(t, c)
	if len(f.Status.ForgeErrors) != 0 || meta.FindStatusCondition(f.Status.Conditions, v1alpha1.ConditionStalled) != nil {
		t.Errorf("after the fetch: forgeErrors %+v conditions %+v, want both clear",
			f.Status.ForgeErrors, f.Status.Conditions)
	}
	if f.Status.Phase != v1alpha1.PhaseInvestigating {
		t.Errorf("phase = %q, want Investigating", f.Status.Phase)
	}
}
