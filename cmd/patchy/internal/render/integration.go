// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package render

import (
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/printer"
	"github.com/bitwise-media-group/patchy/internal/problem"
)

// IntegrationDetail renders an Integration's state: whether its credential
// works, what its sweeps and demo reset last did, and what is wrong with
// them (internal/problem), worded as the configuration view words it. The
// spec is configuration; `-o yaml` shows it whole.
func IntegrationDetail(d *printer.Doc, integ *v1alpha1.Integration, now time.Time) {
	d.Section(fmt.Sprintf("Integration %s", integ.Name)).
		Field("Provider", string(integ.Spec.Provider)).
		Field("Webhook path", integ.Status.WebhookPath).
		Field("Age", Age(integ.CreationTimestamp.Time, now))
	if integ.Spec.Suspend {
		d.Field("Suspended", "yes")
	}
	if ready := meta.FindStatusCondition(integ.Status.Conditions, v1alpha1.ConditionReady); ready != nil {
		d.Field("Ready", string(ready.Status)).Field("Reason", ready.Reason).Field("Message", ready.Message)
	}
	d.Field("Last delivery", Timestamp(integ.Status.LastEventAt, now))

	if red := integ.Status.Redelivery; red != nil && red.LastSweepAt != nil {
		d.Section("Redelivery sweep").
			Field("Last sweep", Timestamp(red.LastSweepAt, now)).
			Fieldf("Checked", "%d deliveries, redelivered %d", red.Scanned, red.Redelivered)
		if red.Truncated {
			d.Field("Truncated", "yes: the sweep hit its page budget")
		}
	}
	Problems(d, problem.OfIntegration(integ), now, "check the Integration again")
}
