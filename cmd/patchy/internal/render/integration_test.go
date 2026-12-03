// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package render_test

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/printer"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/render"
)

// describe integration shows the credential, the sweep, and its problems in
// the same words as describe finding.
func TestIntegrationDetail(t *testing.T) {
	sweep := metav1.NewTime(testClock.Add(-5 * time.Minute))
	integ := &v1alpha1.Integration{}
	integ.Name = "gh"
	integ.CreationTimestamp = metav1.NewTime(testClock.Add(-time.Hour))
	integ.Spec.Provider = v1alpha1.IntegrationProviderGitHub
	integ.Status.WebhookPath = "/github/webhooks"
	integ.Status.Conditions = []metav1.Condition{{
		Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "CredentialValid",
	}}
	integ.Status.Redelivery = &v1alpha1.RedeliveryStatus{
		LastSweepAt: &sweep, Scanned: 40, Redelivered: 2, Error: "list deliveries: 401 Bad credentials",
	}
	got := doc(func(d *printer.Doc) { render.IntegrationDetail(d, integ, testClock) })
	for _, want := range []string{
		"Integration gh", "github", "/github/webhooks", "CredentialValid", "40 deliveries, redelivered 2",
		"Problem: Couldn't sweep for failed webhook deliveries", "401 Bad credentials", "retrying",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("detail missing %q:\n%s", want, got)
		}
	}
}
