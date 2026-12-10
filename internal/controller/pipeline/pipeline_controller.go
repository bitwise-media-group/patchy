// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/pause"
)

// scopeName identifies this package's meter.
const scopeName = "github.com/bitwise-media-group/patchy/internal/controller/pipeline"

// Reconciler records suspensions on the namespace's Pipeline.
type Reconciler struct {
	client.Client
	// Namespace is the namespace whose Pipeline is reported by the gauge.
	Namespace string
	// Events receives the Suspended and Resumed events; nil discards.
	Events events.EventRecorder
	// Now overrides the clock (tests).
	Now func() time.Time
	// Log receives diagnostics; nil discards.
	Log *slog.Logger
}

// Transition is what a Record observed.
type Transition struct {
	// Resumed: a suspension was lifted (and moved into status.pauses).
	Resumed bool
	// Suspended: a suspension began.
	Suspended bool
}

// Reconcile brings the Pipeline's status in line with its spec.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Name != v1alpha1.PipelineName {
		return ctrl.Result{}, nil
	}
	var (
		p  v1alpha1.Pipeline
		tr Transition
	)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
			return err
		}
		before := p.Status.DeepCopy()
		tr = Record(&p, r.now())
		if equalStatus(before, &p.Status) {
			return nil
		}
		return r.Status().Update(ctx, &p)
	})
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	r.announce(ctx, &p, tr)
	return ctrl.Result{}, nil
}

// announce logs and records an Event for each state change.
func (r *Reconciler) announce(ctx context.Context, p *v1alpha1.Pipeline, tr Transition) {
	if tr.Resumed {
		by := ""
		if p.Spec.Resumed != nil {
			by = p.Spec.Resumed.By
		}
		r.log().LogAttrs(ctx, slog.LevelInfo, "pipeline resumed",
			slog.String("namespace", p.Namespace), slog.String("by", by))
		r.event(p, corev1.EventTypeNormal, v1alpha1.ReasonPipelineResumed, "Resume", "patchy resumed by "+by)
	}
	if s := p.Spec.Suspend; tr.Suspended && s != nil {
		r.log().LogAttrs(ctx, slog.LevelWarn, "pipeline suspended",
			slog.String("namespace", p.Namespace), slog.String("by", s.By), slog.String("reason", s.Reason))
		r.event(p, corev1.EventTypeWarning, v1alpha1.ReasonPipelineSuspended, "Suspend", "patchy "+describe(s))
	}
}

func (r *Reconciler) event(p *v1alpha1.Pipeline, kind, reason, action, note string) {
	if r.Events != nil {
		r.Events.Eventf(p, nil, kind, reason, action, "%s", note)
	}
}

// Record updates p's status from its spec at time now and reports the state
// changes it saw. It is pure, so the bookkeeping is testable without a
// cluster.
func Record(p *v1alpha1.Pipeline, now time.Time) Transition {
	var tr Transition
	st := &p.Status
	spec := p.Spec

	// A resume happened since the last record (perhaps followed by a fresh
	// suspend): close the interval in force at the resume time.
	if since := st.SuspendedSince; since != nil {
		resumed := spec.Resumed != nil && spec.Resumed.At.After(since.Time)
		resuspended := resumed && spec.Suspend != nil && !spec.Suspend.At.Before(&spec.Resumed.At)
		if spec.Suspend == nil || resuspended {
			end, resumedBy := now, ""
			if resumed {
				end, resumedBy = spec.Resumed.At.Time, spec.Resumed.By
			}
			closePause(st, end, resumedBy)
			tr.Resumed = true
		}
	}
	if spec.Suspend != nil && st.SuspendedSince == nil {
		at := spec.Suspend.At
		st.SuspendedSince = &at
		st.SuspendedBy, st.SuspendedReason = spec.Suspend.By, spec.Suspend.Reason
		tr.Suspended = true
	}
	cond := metav1.Condition{
		Type:               v1alpha1.ConditionSuspended,
		Status:             metav1.ConditionFalse,
		Reason:             v1alpha1.ReasonPipelineResumed,
		Message:            "patchy is running",
		ObservedGeneration: p.Generation,
	}
	if s := spec.Suspend; s != nil {
		cond.Status = metav1.ConditionTrue
		cond.Reason = v1alpha1.ReasonPipelineSuspended
		cond.Message = describe(s)
	}
	meta.SetStatusCondition(&st.Conditions, cond)
	st.ObservedGeneration = p.Generation
	return tr
}

// closePause moves the suspension in force into status.pauses.
func closePause(st *v1alpha1.PipelineStatus, end time.Time, resumedBy string) {
	if end.Before(st.SuspendedSince.Time) {
		end = st.SuspendedSince.Time
	}
	ps := v1alpha1.PipelinePause{
		Start: *st.SuspendedSince, End: metav1.NewTime(end),
		By: st.SuspendedBy, ResumedBy: resumedBy, Reason: st.SuspendedReason,
	}
	st.Pauses = append(st.Pauses, ps)
	if n := len(st.Pauses) - v1alpha1.MaxPipelinePauses; n > 0 {
		st.Pauses = append([]v1alpha1.PipelinePause(nil), st.Pauses[n:]...)
	}
	total := end.Sub(st.SuspendedSince.Time)
	if st.TotalPaused != nil {
		total += st.TotalPaused.Duration
	}
	st.TotalPaused = &metav1.Duration{Duration: total}
	st.SuspendedSince = nil
	st.SuspendedBy, st.SuspendedReason = "", ""
}

// describe is the Suspended condition's message.
func describe(s *v1alpha1.PipelineSuspension) string {
	msg := "suspended by " + s.By
	if s.Reason != "" {
		msg += ": " + s.Reason
	}
	return msg
}

func equalStatus(a, b *v1alpha1.PipelineStatus) bool {
	return equalTime(a.SuspendedSince, b.SuspendedSince) && len(a.Pauses) == len(b.Pauses) &&
		a.SuspendedBy == b.SuspendedBy && a.SuspendedReason == b.SuspendedReason &&
		a.ObservedGeneration == b.ObservedGeneration && equalConditions(a.Conditions, b.Conditions)
}

func equalTime(a, b *metav1.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(b)
}

func equalConditions(a, b []metav1.Condition) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].Status != b[i].Status || a[i].Reason != b[i].Reason ||
			a[i].Message != b[i].Message || a[i].ObservedGeneration != b[i].ObservedGeneration {
			return false
		}
	}
	return true
}

// SetupWithManager registers the reconciler and the suspension gauge.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := r.registerGauge(); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Pipeline{}, builder.WithPredicates(predicate.NewPredicateFuncs(pause.IsPipeline))).
		Named("pipeline").
		Complete(r)
}

// registerGauge exports patchy_pipeline_suspended (1 while suspended) and
// patchy_pipeline_suspended_seconds (how long the suspension in force has
// lasted), read from the cache on each collection, so an alert can fire on
// a suspension left on.
func (r *Reconciler) registerGauge() error {
	m := otel.Meter(scopeName)
	suspended, err := m.Int64ObservableGauge("patchy.pipeline.suspended",
		metric.WithDescription("1 while the namespace's Pipeline is suspended, else 0"))
	if err != nil {
		return fmt.Errorf("pipeline gauge: %w", err)
	}
	seconds, err := m.Float64ObservableGauge("patchy.pipeline.suspended_seconds",
		metric.WithDescription("how long the suspension in force has lasted"), metric.WithUnit("s"))
	if err != nil {
		return fmt.Errorf("pipeline gauge: %w", err)
	}
	_, err = m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		p, err := pause.Get(ctx, r.Client, r.Namespace)
		if err != nil {
			return nil //nolint:nilerr // a failed read reports nothing rather than a wrong state
		}
		var on int64
		var lasted float64
		if p.Suspended() {
			on = 1
			lasted = r.now().Sub(p.Spec.Suspend.At.Time).Seconds()
		}
		o.ObserveInt64(suspended, on)
		o.ObserveFloat64(seconds, lasted)
		return nil
	}, suspended, seconds)
	if err != nil {
		return fmt.Errorf("pipeline gauge: %w", err)
	}
	return nil
}

func (r *Reconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *Reconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}
