// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package action

import (
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// ResourcePipelines is where the namespace-wide suspend and resume verbs are
// granted. They share their names with the per-finding verbs but are a
// separate grant: suspending one finding is not suspending patchy.
const ResourcePipelines = "pipelines"

// PipelineVerbs lists the verbs on the namespace's Pipeline switch, in the
// order clients present them.
var PipelineVerbs = []string{VerbSuspend, VerbResume}

// MaxPipelineReason bounds a suspension's note (the CRD's limit).
const MaxPipelineReason = 500

// ApplyPipeline records verb (suspend or resume) on the namespace's Pipeline
// as user at time now, mutating its spec only. p may be a fresh object for a
// namespace that has none yet. reason is kept with a suspension and ignored
// by resume. changed is false when the switch is already where the verb
// would put it; a second suspend while suspended keeps the first
// suspension, so paused time is not reset.
func ApplyPipeline(p *v1alpha1.Pipeline, verb, user, reason string, now time.Time) (changed bool, err error) {
	switch verb {
	case VerbSuspend:
		if p.Spec.Suspend != nil {
			return false, nil
		}
		reason = strings.TrimSpace(reason)
		if len(reason) > MaxPipelineReason {
			reason = reason[:MaxPipelineReason]
		}
		p.Spec.Suspend = &v1alpha1.PipelineSuspension{By: user, At: metav1.NewTime(now), Reason: reason}
	case VerbResume:
		if p.Spec.Suspend == nil {
			return false, nil
		}
		p.Spec.Suspend = nil
		p.Spec.Resumed = &v1alpha1.ActionRequest{By: user, At: metav1.NewTime(now)}
	default:
		return false, ErrUnknownVerb
	}
	return true, nil
}
