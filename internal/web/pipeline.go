// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/action"
	"github.com/bitwise-media-group/patchy/internal/pause"
	"github.com/bitwise-media-group/patchy/internal/web/auth"
	"github.com/bitwise-media-group/patchy/internal/web/authz"
)

// PipelineState is the payload behind GET /api/pipeline: whether patchy is
// suspended as a whole, which every page shows as a banner. It mirrors
// ui/src/types.ts.
type PipelineState struct {
	Suspended bool `json:"suspended"`
	// By, At and Reason describe the suspension in force.
	By     string `json:"by,omitempty"`
	At     string `json:"at,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Acknowledged reports that the controllers have recorded the current
	// state (the Pipeline's Suspended condition matches its spec).
	Acknowledged bool `json:"acknowledged,omitempty"`
	// ResumedBy and ResumedAt describe the last resume.
	ResumedBy string `json:"resumedBy,omitempty"`
	ResumedAt string `json:"resumedAt,omitempty"`
	// TotalPaused is the sum of every finished suspension, in seconds.
	TotalPaused int64 `json:"totalPaused,omitempty"`
	// Actions are the caller's granted verbs on the switch (suspend,
	// resume).
	Actions []string `json:"actions,omitempty"`
}

// pipelineRequest is the optional body of POST /api/pipeline/suspend.
type pipelineRequest struct {
	Reason string `json:"reason"`
}

// handlePipeline serves the switch's state to any authorised viewer: the
// banner shows on every page, whichever of them the caller may read.
func (s *Server) handlePipeline(w http.ResponseWriter, r *http.Request) {
	v, ok := s.gate(w, r, func(g authz.Grants) bool { return g.View || g.Metrics || g.Config }, "view patchy")
	if !ok {
		return
	}
	st, err := s.pipelineState(r.Context())
	if err != nil {
		s.log.LogAttrs(r.Context(), slog.LevelError, "read pipeline", slog.Any("error", err))
		http.Error(w, "failed to read the pipeline state", http.StatusInternalServerError)
		return
	}
	st.Actions = v.grants.Pipeline
	writeJSON(w, st)
}

// pipelineState projects the namespace's Pipeline.
func (s *Server) pipelineState(ctx context.Context) (*PipelineState, error) {
	p, err := pause.Get(ctx, s.client, s.namespace)
	if err != nil {
		return nil, err
	}
	st := &PipelineState{Acknowledged: true}
	if p == nil {
		return st, nil
	}
	if sp := p.Spec.Suspend; sp != nil {
		st.Suspended, st.By, st.At, st.Reason = true, sp.By, stamp(sp.At), sp.Reason
	}
	if rs := p.Spec.Resumed; rs != nil {
		st.ResumedBy, st.ResumedAt = rs.By, stamp(rs.At)
	}
	if t := p.Status.TotalPaused; t != nil {
		st.TotalPaused = int64(t.Duration / time.Second)
	}
	c := meta.FindStatusCondition(p.Status.Conditions, v1alpha1.ConditionSuspended)
	st.Acknowledged = c != nil && c.ObservedGeneration == p.Generation &&
		(c.Status == metav1.ConditionTrue) == st.Suspended
	return st, nil
}

// handlePipelineAction suspends or resumes patchy as a whole. The caller
// needs the verb on pipelines; the write is spec only, and the controllers
// honour it on their next step.
func (s *Server) handlePipelineAction(w http.ResponseWriter, r *http.Request) {
	verb := r.PathValue("verb")
	if !slices.Contains(authz.PipelineVerbs, verb) {
		http.NotFound(w, r)
		return
	}
	v, ok := s.gate(w, r, func(g authz.Grants) bool { return g.View || g.Metrics || g.Config }, "view patchy")
	if !ok {
		return
	}
	if !v.grants.AllowsPipeline(verb) {
		http.Error(w, fmt.Sprintf("Permission denied. User %q may not %s patchy in namespace %q.",
			v.id.Display(), verb, s.namespace), http.StatusForbidden)
		return
	}
	reason, serr := pipelineReason(w, r)
	if serr != nil {
		http.Error(w, serr.msg, serr.code)
		return
	}
	changed, err := s.applyPipeline(r.Context(), v.id, verb, reason)
	if err != nil {
		s.log.LogAttrs(r.Context(), slog.LevelError, "pipeline action failed",
			slog.String("verb", verb), slog.Any("error", err))
		http.Error(w, "action failed", http.StatusInternalServerError)
		return
	}
	if changed {
		s.log.LogAttrs(r.Context(), slog.LevelInfo, "pipeline action applied",
			slog.String("verb", verb), slog.String("user", v.id.Username), slog.String("reason", reason))
	}
	st, err := s.pipelineState(r.Context())
	if err != nil {
		writeJSON(w, map[string]any{})
		return
	}
	st.Actions = v.grants.Pipeline
	writeJSON(w, st)
}

// pipelineReason reads the optional suspension note.
func pipelineReason(w http.ResponseWriter, r *http.Request) (string, *statusError) {
	if r.Body == nil {
		return "", nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxActionBody))
	if err != nil {
		return "", &statusError{code: http.StatusRequestEntityTooLarge, msg: "request body too large"}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return "", nil
	}
	var req pipelineRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return "", &statusError{code: http.StatusBadRequest, msg: "request body is not valid JSON"}
	}
	if len(req.Reason) > action.MaxPipelineReason {
		return "", &statusError{code: http.StatusBadRequest, msg: fmt.Sprintf(
			"The reason is too long: keep it under %d characters.", action.MaxPipelineReason)}
	}
	return req.Reason, nil
}

// applyPipeline writes the verb onto the namespace's Pipeline, creating it
// on the first suspend. The read goes to the cache; a conflict re-reads.
func (s *Server) applyPipeline(ctx context.Context, id auth.Identity, verb, reason string) (bool, error) {
	changed := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		p, err := pause.Get(ctx, s.client, s.namespace)
		if err != nil {
			return err
		}
		create := p == nil
		if create {
			p = &v1alpha1.Pipeline{Name: v1alpha1.PipelineName, Namespace: s.namespace}
		}
		changed, err = action.ApplyPipeline(p, verb, id.Username, reason, s.now())
		if err != nil || !changed {
			return err
		}
		if create {
			err = s.client.Create(ctx, p)
			if kerrors.IsAlreadyExists(err) {
				// Created meanwhile; the cache will have it on the retry.
				return kerrors.NewConflict(v1alpha1.GroupVersion.WithResource("pipelines").GroupResource(),
					p.Name, err)
			}
			return err
		}
		return s.client.Update(ctx, p)
	})
	return changed, err
}
