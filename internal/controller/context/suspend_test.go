// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package context

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/pkg/enhance"
)

func TestEnhanceHoldsWhileSuspended(t *testing.T) {
	enh := &crdEnhancer{id: "cmdb", enr: &enhance.Enrichment{Owners: []string{"alice"}}}
	pl := &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: "patchy",
		Spec: v1alpha1.PipelineSpec{Suspend: &v1alpha1.PipelineSuspension{By: "op", At: metav1.NewTime(crdClock)}},
	}
	r, c := newCRDReconciler(t, []enhance.Enhancer{enh}, openedFinding(), pl)
	run(t, r)
	f := getFinding(t, c)
	if f.Status.Phase != v1alpha1.PhaseOpened || len(f.Status.Enrichments) != 0 {
		t.Fatalf("phase %q, %d enrichments while suspended; want Opened and none", f.Status.Phase, len(f.Status.Enrichments))
	}
	if r.held.Len() != 1 {
		t.Errorf("held = %d, want the finding remembered", r.held.Len())
	}
}
