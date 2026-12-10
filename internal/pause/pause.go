// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package pause

import (
	"context"
	"fmt"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// Get returns the namespace's Pipeline, or nil when there is none (the
// pipeline runs). r is normally the manager's cached client, so this costs
// no API call.
func Get(ctx context.Context, r client.Reader, namespace string) (*v1alpha1.Pipeline, error) {
	if r == nil {
		return nil, nil
	}
	var p v1alpha1.Pipeline
	err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: v1alpha1.PipelineName}, &p)
	switch {
	case kerrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("get pipeline: %w", err)
	}
	return &p, nil
}

// Suspended reports whether the namespace's pipeline is suspended.
func Suspended(ctx context.Context, r client.Reader, namespace string) (bool, error) {
	p, err := Get(ctx, r, namespace)
	if err != nil {
		return false, err
	}
	return p.Suspended(), nil
}

// Since returns the time elapsed from since to now, less the time the
// pipeline spent suspended in between. A waiting period measured with it
// (accumulation, minimum age, queue aging, a forge retry window) neither
// expires nor matures while patchy is paused.
func Since(p *v1alpha1.Pipeline, since, now time.Time) time.Duration {
	return now.Sub(since) - p.PausedBetween(since, now)
}

// Shift moves a deadline that was set at from later by the time the
// pipeline has spent suspended since then.
func Shift(p *v1alpha1.Pipeline, deadline, from, now time.Time) time.Time {
	return deadline.Add(p.PausedBetween(from, now))
}

// IsPipeline reports whether obj is the namespace's switch (and not a
// Pipeline under another name, which patchy ignores).
func IsPipeline(obj client.Object) bool {
	_, ok := obj.(*v1alpha1.Pipeline)
	return ok && obj.GetName() == v1alpha1.PipelineName
}

// Toggled passes only events that change whether the pipeline is suspended:
// its creation or deletion while suspended, and a suspend or resume. A
// status write or a reason edit does not wake anything.
var Toggled = predicate.Funcs{
	CreateFunc: func(e event.CreateEvent) bool {
		p, ok := e.Object.(*v1alpha1.Pipeline)
		return ok && IsPipeline(p) && p.Suspended()
	},
	UpdateFunc: func(e event.UpdateEvent) bool {
		o, ok1 := e.ObjectOld.(*v1alpha1.Pipeline)
		n, ok2 := e.ObjectNew.(*v1alpha1.Pipeline)
		return ok1 && ok2 && IsPipeline(n) && o.Suspended() != n.Suspended()
	},
	DeleteFunc: func(e event.DeleteEvent) bool {
		p, ok := e.Object.(*v1alpha1.Pipeline)
		return ok && IsPipeline(p) && p.Suspended()
	},
	GenericFunc: func(event.GenericEvent) bool { return false },
}
