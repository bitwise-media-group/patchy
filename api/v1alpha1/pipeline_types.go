// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PipelineName is the name of the one Pipeline each namespace may hold. Every
// controller reads only this object. A Pipeline under another name means
// nothing to patchy, and a namespace with none runs normally.
const PipelineName = "patchy"

// MaxPipelinePauses bounds status.pauses. The oldest interval goes first;
// every clock patchy shifts by paused time is far shorter than the span this
// many pauses cover in practice.
const MaxPipelinePauses = 32

// PipelineSuspension is a human's request to suspend the whole pipeline.
type PipelineSuspension struct {
	// By is the suspending identity.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	By string `json:"by"`
	// At is when the suspension was requested. Paused time counts from here.
	At metav1.Time `json:"at"`
	// Reason is an optional note shown on every page while suspended.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Reason string `json:"reason,omitempty"`
}

// PipelineSpec is the namespace-wide switch. Both fields are human-written:
// the status page and the CLI set them, and the admission policy requires the
// suspend verb on pipelines to set spec.suspend and the resume verb to clear
// it.
type PipelineSpec struct {
	// Suspend, while set, stops every controller from taking a step that
	// advances the pipeline or calls a forge or model provider. Ingestion
	// keeps recording findings, and agent Jobs already running finish and are
	// collected, but their verdicts wait for the resume. Clearing it resumes
	// from where patchy stopped.
	// +optional
	Suspend *PipelineSuspension `json:"suspend,omitempty"`
	// Resumed records the last resume: who cleared spec.suspend, and when.
	// Paused time ends here.
	// +optional
	Resumed *ActionRequest `json:"resumed,omitempty"`
}

// PipelinePause is one finished suspension.
type PipelinePause struct {
	// Start is when the suspension was requested (spec.suspend.at).
	Start metav1.Time `json:"start"`
	// End is when it was lifted (spec.resumed.at).
	End metav1.Time `json:"end"`
	// By suspended the pipeline.
	// +optional
	By string `json:"by,omitempty"`
	// ResumedBy lifted the suspension.
	// +optional
	ResumedBy string `json:"resumedBy,omitempty"`
	// Reason is the suspension's note.
	// +optional
	Reason string `json:"reason,omitempty"`
}

// PipelineStatus is the record of suspensions. The remediation-controller is
// its only writer.
type PipelineStatus struct {
	// ObservedGeneration is the spec generation the status reflects.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Conditions carries Suspended.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// SuspendedSince is the start of the suspension in force, as recorded;
	// it is moved into pauses once the resume is observed.
	// +optional
	SuspendedSince *metav1.Time `json:"suspendedSince,omitempty"`
	// SuspendedBy and SuspendedReason are the suspension in force's
	// requester and note, kept so the finished pause records them even when
	// the spec has moved on.
	// +optional
	SuspendedBy string `json:"suspendedBy,omitempty"`
	// +optional
	SuspendedReason string `json:"suspendedReason,omitempty"`
	// Pauses are the finished suspensions, oldest first, at most
	// MaxPipelinePauses. Every patchy clock that measures a waiting period
	// (accumulation, minimum age, queue aging, forge retry windows) leaves
	// this time out.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	Pauses []PipelinePause `json:"pauses,omitempty"`
	// TotalPaused is the sum of every recorded pause, including the ones
	// dropped from pauses.
	// +optional
	TotalPaused *metav1.Duration `json:"totalPaused,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=pl,categories=patchy
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'patchy'",message="the pipeline switch must be named patchy"
// +kubebuilder:printcolumn:name="Suspended",type=string,JSONPath=`.status.conditions[?(@.type=="Suspended")].status`
// +kubebuilder:printcolumn:name="By",type=string,JSONPath=`.spec.suspend.by`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.spec.suspend.reason`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Pipeline is the namespace-wide switch that suspends and resumes patchy as a
// whole. There is at most one, named patchy (PipelineName), and a namespace
// without one runs normally, so the chart need not create it: the status page
// and the CLI create it the first time someone suspends.
type Pipeline struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional
	Spec PipelineSpec `json:"spec,omitempty"`
	// +optional
	Status PipelineStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PipelineList contains a list of Pipeline.
type PipelineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Pipeline `json:"items"`
}

// Suspended reports whether the pipeline is suspended. A nil Pipeline (none
// in the namespace) is running.
func (p *Pipeline) Suspended() bool {
	return p != nil && p.Spec.Suspend != nil
}

// PausedBetween returns how much of [from, to) the pipeline spent suspended:
// the recorded pauses, a resume not yet recorded in status, and the
// suspension in force (counted up to to). A nil Pipeline was never paused.
func (p *Pipeline) PausedBetween(from, to time.Time) time.Duration {
	if p == nil || !to.After(from) {
		return 0
	}
	var total time.Duration
	add := func(start, end time.Time) {
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		if end.After(start) {
			total += end.Sub(start)
		}
	}
	for _, ps := range p.Status.Pauses {
		add(ps.Start.Time, ps.End.Time)
	}
	// The suspension status records as in force. It ends at a resume made
	// after it, which the status writer may not have recorded yet.
	open := p.Status.SuspendedSince
	resumedSince := false
	if open != nil {
		end := to
		if r := p.Spec.Resumed; r != nil && r.At.After(open.Time) {
			end, resumedSince = r.At.Time, true
		}
		add(open.Time, end)
	}
	// A suspension in force that status has not recorded: a fresh one, or
	// one made after that resume.
	if s := p.Spec.Suspend; s != nil && (open == nil || (resumedSince && !s.At.Before(&p.Spec.Resumed.At))) {
		add(s.At.Time, to)
	}
	return total
}
