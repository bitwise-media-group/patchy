// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package e2e

import (
	"fmt"
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/e2e/fakeoidc"
)

// TestSuspendResume suspends patchy as a whole with the real binaries
// running: a delivery that arrives meanwhile is still recorded as a finding,
// but nothing advances it until the resume, and the remediation-controller
// records the pause.
func TestSuspendResume(t *testing.T) {
	cl := startCluster(t)
	ctx := t.Context()

	oidc, err := fakeoidc.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(oidc.Close)
	seedSCCIntegration(t, cl)

	// Suspend before anything runs, as an operator would before an upgrade.
	if err := cl.client.Create(ctx, &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: namespace,
		Spec: v1alpha1.PipelineSpec{Suspend: &v1alpha1.PipelineSuspension{
			By: "op@acme.test", At: metav1.Now(), Reason: "e2e",
		}},
	}); err != nil {
		t.Fatal(err)
	}

	listen := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	cl.controller(t, "integration-controller",
		"--listen-addr", listen, "--google-oidc-issuer", oidc.URL, "--accumulation-window", "1s")
	cl.controller(t, "context-controller")
	cl.controller(t, "remediation-controller", runnerArgs...)

	key := types.NamespacedName{Namespace: namespace, Name: v1alpha1.PipelineName}
	eventually(t, "the remediation-controller to record the suspension", func() bool {
		var p v1alpha1.Pipeline
		return cl.client.Get(ctx, key, &p) == nil && p.Status.SuspendedSince != nil
	})

	token, err := oidc.Token(sccServiceAccount, sccAudience)
	if err != nil {
		t.Fatal(err)
	}
	if got := postSCC(t, "http://"+listen+"/google-cloud/webhooks", token, fixture(t, "scc.notification.json")); got !=
		http.StatusAccepted {
		t.Fatalf("delivery while suspended = %d, want 202", got)
	}

	// Recorded, but held at Opened.
	var fnd v1alpha1.Finding
	eventually(t, "the delivery to be recorded while suspended", func() bool {
		found := findingsBySource(t, cl, "gcp-scc")
		if len(found) == 0 {
			return false
		}
		fnd = found[0]
		return true
	})
	consistently(t, "the finding to stay Opened while suspended", func() bool {
		var cur v1alpha1.Finding
		return cl.client.Get(ctx, client.ObjectKeyFromObject(&fnd), &cur) == nil &&
			cur.Status.Phase == v1alpha1.PhaseOpened && len(cur.Status.Enrichments) == 0
	})

	// Resume: the held finding carries on at once.
	var p v1alpha1.Pipeline
	if err := cl.client.Get(ctx, key, &p); err != nil {
		t.Fatal(err)
	}
	p.Spec.Suspend = nil
	p.Spec.Resumed = &v1alpha1.ActionRequest{By: "op@acme.test", At: metav1.Now()}
	if err := cl.client.Update(ctx, &p); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the held finding to be enhanced after the resume", func() bool {
		var cur v1alpha1.Finding
		return cl.client.Get(ctx, client.ObjectKeyFromObject(&fnd), &cur) == nil &&
			cur.Status.Phase != v1alpha1.PhaseOpened
	})
	eventually(t, "the pause to be recorded", func() bool {
		var cur v1alpha1.Pipeline
		return cl.client.Get(ctx, key, &cur) == nil && cur.Status.SuspendedSince == nil &&
			len(cur.Status.Pauses) == 1 && cur.Status.Pauses[0].Reason == "e2e"
	})
}
