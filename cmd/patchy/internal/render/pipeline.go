// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package render

import (
	"fmt"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/printer"
)

// PipelineDetail renders the namespace's switch: whether patchy is
// suspended as a whole, by whom and why, whether the controllers have
// recorded it, and the pauses before it.
func PipelineDetail(d *printer.Doc, p *v1alpha1.Pipeline, now time.Time) {
	d.Section(fmt.Sprintf("Pipeline %s", p.Name))
	if s := p.Spec.Suspend; s != nil {
		d.Field("State", "suspended").
			Field("Suspended by", s.By).
			Field("Suspended", Timestamp(&s.At, now)).
			Field("Reason", s.Reason)
	} else {
		d.Field("State", "running")
		if r := p.Spec.Resumed; r != nil {
			d.Field("Resumed by", r.By).Field("Resumed", Timestamp(&r.At, now))
		}
	}
	c := meta.FindStatusCondition(p.Status.Conditions, v1alpha1.ConditionSuspended)
	switch {
	case c == nil || c.ObservedGeneration != p.Generation:
		d.Field("Recorded", "not yet: the remediation-controller records each change")
	default:
		d.Field("Recorded", Timestamp(&c.LastTransitionTime, now))
	}
	if t := p.Status.TotalPaused; t != nil && t.Duration > 0 {
		d.Field("Paused in all", t.Duration.Round(time.Minute).String())
	}
	if len(p.Status.Pauses) == 0 {
		return
	}
	d.Section("Earlier suspensions")
	for _, ps := range slices.Backward(p.Status.Pauses) {

		line := fmt.Sprintf("%s for %s", Timestamp(&ps.Start, now), ps.End.Sub(ps.Start.Time).Round(time.Second))
		if ps.By != "" {
			line += ", by " + ps.By
		}
		if ps.ResumedBy != "" {
			line += ", resumed by " + ps.ResumedBy
		}
		if ps.Reason != "" {
			line += ": " + ps.Reason
		}
		d.Field("Paused", line)
	}
}
