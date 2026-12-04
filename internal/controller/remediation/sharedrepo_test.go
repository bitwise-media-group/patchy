// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package remediation

import (
	"testing"

	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// TestSpawnerUsesInvestigationRepository: the remediation works on the tree
// the investigation analysed, so it takes the Investigation's Repository
// (shared by findings on one repository), and falls back to the
// one-per-finding name of earlier releases when the Investigation names
// none.
func TestSpawnerUsesInvestigationRepository(t *testing.T) {
	cases := []struct {
		name string
		ref  *v1alpha1.LocalObjectReference
		want string
	}{
		{"shared", &v1alpha1.LocalObjectReference{Name: "src-0a1b2c3d4e5f-493"}, "src-0a1b2c3d4e5f-493"},
		{"legacy", nil, "finding-aa-1-src"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := invChild()
			inv.Spec.RepositoryRef = tc.ref
			r, c := newSpawner(t, queuedFinding(v1alpha1.PhaseQueued), inv)
			spawnOnce(t, r)

			var rem v1alpha1.Remediation
			key := types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-rem-1"}
			if err := c.Get(t.Context(), key, &rem); err != nil {
				t.Fatalf("Remediation not created: %v", err)
			}
			if rem.Spec.RepositoryRef.Name != tc.want {
				t.Errorf("repositoryRef = %q, want %q", rem.Spec.RepositoryRef.Name, tc.want)
			}
		})
	}
}
