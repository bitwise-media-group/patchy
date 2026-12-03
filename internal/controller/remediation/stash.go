// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package remediation

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/envelope"
)

// publishInput is what the forge writes need from a collected run: the
// change to push and the report the pull request body is rendered from.
// It is kept apart from the agent Job, whose log the Job's TTL deletes, so
// a push or pull request that waits for a human retry can still happen
// without running the agent again.
type publishInput struct {
	ReportMarkdown string              `json:"report_markdown,omitempty"`
	Changeset      *envelope.Changeset `json:"changeset"`
}

// stashKey holds the gzipped publishInput JSON in the stash ConfigMap.
const stashKey = "publish.json.gz"

// maxStashBytes keeps the stash under the 1 MiB object limit with room for
// metadata. A larger change is not stashed: a retry then reads it from the
// run archive, or from the Job while it still exists.
const maxStashBytes = 900 << 10

// stashName is the stash ConfigMap of a Remediation.
func stashName(rem string) string { return rem + "-publish" }

// stash keeps the collected run's publish input in a ConfigMap owned by the
// Remediation, so it goes when the run does. It is written once, before
// the run is recorded as collected. A change too large to keep is logged
// and skipped, not failed: the push can still happen now, and only a later
// retry would need it.
func (r *RemediationReconciler) stash(ctx context.Context, rem *v1alpha1.Remediation, in *publishInput) error {
	in = &publishInput{ReportMarkdown: in.ReportMarkdown, Changeset: in.Changeset}
	if in.Changeset != nil && in.Changeset.Patch != "" {
		// The patch only ever feeds the archive; the push never reads it.
		cs := *in.Changeset
		cs.Patch = ""
		in.Changeset = &cs
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(in); err != nil {
		return fmt.Errorf("stash publish input: %w", err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("stash publish input: %w", err)
	}
	if buf.Len() > maxStashBytes {
		if r.Log != nil {
			r.Log.LogAttrs(ctx, slog.LevelWarn,
				"remediation change too large to stash; a push retry will need the archive or the job",
				slog.String("remediation", rem.Name), slog.Int("bytes", buf.Len()))
		}
		return nil
	}
	cm := &corev1.ConfigMap{
		Name:      stashName(rem.Name),
		Namespace: rem.Namespace,
		Labels:    transcriptLabels(rem),
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: remGVK.APIVersion,
			Kind:       remGVK.Kind,
			Name:       rem.Name,
			UID:        rem.UID,
		}},
		BinaryData: map[string][]byte{stashKey: buf.Bytes()},
	}
	if err := r.Create(ctx, cm); err != nil && !kerrors.IsAlreadyExists(err) {
		return fmt.Errorf("stash publish input: %w", err)
	}
	return nil
}

// unstash reads the stashed publish input; nil when there is none.
func (r *RemediationReconciler) unstash(ctx context.Context, rem *v1alpha1.Remediation) (*publishInput, error) {
	var cm corev1.ConfigMap
	key := types.NamespacedName{Namespace: rem.Namespace, Name: stashName(rem.Name)}
	if err := r.reader().Get(ctx, key, &cm); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read stashed publish input: %w", err)
	}
	raw, ok := cm.BinaryData[stashKey]
	if !ok {
		return nil, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("read stashed publish input: %w", err)
	}
	defer func() { _ = zr.Close() }()
	var in publishInput
	if err := json.NewDecoder(io.LimitReader(zr, 16<<20)).Decode(&in); err != nil {
		return nil, fmt.Errorf("read stashed publish input: %w", err)
	}
	return &in, nil
}

// dropStash deletes the stash once the run has settled, best-effort: it is
// owned by the Remediation, so the Finding's TTL removes it in any case.
func (r *RemediationReconciler) dropStash(ctx context.Context, rem *v1alpha1.Remediation) {
	cm := &corev1.ConfigMap{Name: stashName(rem.Name), Namespace: rem.Namespace}
	if err := r.Delete(ctx, cm); err != nil && !kerrors.IsNotFound(err) && r.Log != nil {
		r.Log.LogAttrs(ctx, slog.LevelWarn, "delete remediation stash",
			slog.String("remediation", rem.Name), slog.Any("error", err))
	}
}

// loadPublishInput recovers a collected run's publish input for a later
// pass: from the stash, else the run archive (the change, with the report
// from status), else the agent Job while it still exists. nil means the
// change is gone, and only another agent run can produce it.
func (r *RemediationReconciler) loadPublishInput(
	ctx context.Context, rem *v1alpha1.Remediation,
) (*publishInput, error) {
	if in, err := r.unstash(ctx, rem); err != nil || in != nil {
		return in, err
	}
	if r.Archive != nil && rem.Status.Stage != nil && rem.Status.Stage.Archive != nil {
		cs, err := r.Archive.Changeset(ctx, rem.Status.Stage.Archive)
		if err != nil {
			return nil, err
		}
		if cs != nil {
			// The archived report is the full one; status.report is cut short.
			report, err := r.Archive.Report(ctx, rem.Status.Stage.Archive)
			if err != nil {
				return nil, err
			}
			if report == "" {
				report = rem.Status.Report
			}
			return &publishInput{ReportMarkdown: report, Changeset: cs}, nil
		}
	}
	if rem.Status.JobRef == nil {
		return nil, nil
	}
	if _, err := r.Runner.Status(ctx, rem.Status.JobRef.Name); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	out, err := r.Runner.Result(ctx, rem.Status.JobRef.Name)
	if err != nil {
		return nil, err
	}
	for _, e := range out.Events {
		if e.Type == envelope.TypeRemediation && e.Remediation != nil && e.Remediation.Changeset != nil {
			return &publishInput{ReportMarkdown: e.Remediation.ReportMarkdown, Changeset: e.Remediation.Changeset}, nil
		}
	}
	return nil, nil
}

// reader reads past the informer cache: ConfigMaps are only ever addressed
// by name, so the controller has no list/watch on them.
func (r *RemediationReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}
