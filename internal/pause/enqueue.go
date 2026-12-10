// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package pause

import (
	"context"
	"sync"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// Held remembers the objects a reconciler set aside because the pipeline
// was suspended, so the resume wakes exactly those rather than every object
// of the kind (a namespace may hold millions of findings). It lives in
// memory only. That is enough: a restarted controller reconciles every
// object once on start, and each one checks the switch again.
type Held struct {
	mu   sync.Mutex
	keys map[types.NamespacedName]struct{}
}

// Hold records key as waiting for the resume.
func (h *Held) Hold(key types.NamespacedName) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.keys == nil {
		h.keys = make(map[types.NamespacedName]struct{})
	}
	h.keys[key] = struct{}{}
}

// Len reports how many objects are waiting (tests, logs).
func (h *Held) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.keys)
}

// drain returns the waiting objects in obj's namespace and forgets them.
func (h *Held) drain(namespace string) []ctrl.Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []ctrl.Request
	for k := range h.keys {
		if k.Namespace == namespace {
			out = append(out, ctrl.Request{NamespacedName: k})
			delete(h.keys, k)
		}
	}
	return out
}

// Resumed is the Pipeline watch handler that wakes the held objects when
// the suspension is lifted: spec.suspend cleared, or the Pipeline deleted.
// Use it with the Toggled predicate.
func (h *Held) Resumed() handler.EventHandler {
	add := func(q workqueue.TypedRateLimitingInterface[ctrl.Request], namespace string) {
		for _, req := range h.drain(namespace) {
			q.Add(req)
		}
	}
	return handler.Funcs{
		UpdateFunc: func(_ context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[ctrl.Request]) {
			if p, ok := e.ObjectNew.(*v1alpha1.Pipeline); ok && !p.Suspended() {
				add(q, p.Namespace)
			}
		},
		DeleteFunc: func(_ context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[ctrl.Request]) {
			add(q, e.Object.GetNamespace())
		},
	}
}

// EnqueueOne maps a Pipeline toggle to one fixed request in the Pipeline's
// namespace: a scheduler's singleton request.
func EnqueueOne(name string) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		return []ctrl.Request{{Namespace: obj.GetNamespace(), Name: name}}
	})
}
