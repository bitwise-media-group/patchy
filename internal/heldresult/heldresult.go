// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package heldresult

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bitwise-media-group/patchy/internal/envelope"
	"github.com/bitwise-media-group/patchy/internal/runarchive"
)

// Result is what a collected run said, as its controller applies it.
type Result struct {
	// Events are the run's envelope events.
	Events []envelope.Event `json:"events,omitempty"`
	// Record is what collection decided the run's status should carry.
	Record *runarchive.Record `json:"record,omitempty"`
	// Failure, when set, is a run that never reported: its Job vanished, or
	// its pod died before the agent ran. The run fails with it.
	Failure *Failure `json:"failure,omitempty"`
}

// Failure is the outcome of a run that produced no result.
type Failure struct {
	Outcome string `json:"outcome"`
	Detail  string `json:"detail"`
}

// key holds the gzipped Result JSON in the ConfigMap.
const key = "result.json.gz"

// MaxBytes keeps the ConfigMap under the 1 MiB object limit with room for
// metadata. A larger result is not held: Put reports it, and the caller
// applies it at once rather than lose it.
const MaxBytes = 900 << 10

// Name is the held-result ConfigMap of a run.
func Name(run string) string { return run + "-held" }

// Put keeps res in a ConfigMap owned by the run. ok is false when the
// result is too large to keep. A ConfigMap left by an earlier pass is kept
// as it is: collection is deterministic, so it holds the same result.
func Put(
	ctx context.Context, c client.Client, run client.Object, owner metav1.TypeMeta,
	labels map[string]string, res Result,
) (ok bool, err error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(res); err != nil {
		return false, fmt.Errorf("hold result: %w", err)
	}
	if err := zw.Close(); err != nil {
		return false, fmt.Errorf("hold result: %w", err)
	}
	if buf.Len() > MaxBytes {
		return false, nil
	}
	cm := &corev1.ConfigMap{
		Name:      Name(run.GetName()),
		Namespace: run.GetNamespace(),
		Labels:    labels,
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: owner.APIVersion,
			Kind:       owner.Kind,
			Name:       run.GetName(),
			UID:        run.GetUID(),
		}},
		BinaryData: map[string][]byte{key: buf.Bytes()},
	}
	if err := c.Create(ctx, cm); err != nil && !kerrors.IsAlreadyExists(err) {
		return false, fmt.Errorf("hold result: %w", err)
	}
	return true, nil
}

// Get loads a run's held result. It returns nil, nil when there is none.
func Get(ctx context.Context, c client.Reader, namespace, run string) (*Result, error) {
	var cm corev1.ConfigMap
	err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: Name(run)}, &cm)
	switch {
	case kerrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("load held result: %w", err)
	}
	raw, ok := cm.BinaryData[key]
	if !ok {
		return nil, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("load held result: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(zr, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("load held result: %w", err)
	}
	var res Result
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("load held result: %w", err)
	}
	return &res, nil
}
