// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package cli

import (
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/action"
)

func (h *harness) pipeline(t *testing.T) *v1alpha1.Pipeline {
	t.Helper()
	var p v1alpha1.Pipeline
	key := types.NamespacedName{Namespace: testNamespace, Name: v1alpha1.PipelineName}
	if err := h.client.Get(t.Context(), key, &p); err != nil {
		t.Fatalf("get pipeline: %v", err)
	}
	return &p
}

func TestSuspendAndResumeAll(t *testing.T) {
	h := newHarness(t)
	if !isPipelineNoun(action.VerbSuspend, "all") || !isPipelineNoun(action.VerbResume, "pipeline") ||
		isPipelineNoun(action.VerbApprove, "all") || isPipelineNoun(action.VerbSuspend, "finding") {
		t.Fatal("isPipelineNoun routes the wrong nouns")
	}

	err := runPipelineAction(t.Context(), h.opts, &actionFlags{reason: "upgrade"}, action.VerbSuspend, nil)
	if err != nil {
		t.Fatalf("suspend all: %v", err)
	}
	p := h.pipeline(t)
	if s := p.Spec.Suspend; s == nil || s.By != "op@acme.test" || s.Reason != "upgrade" || !s.At.Time.Equal(testClock) {
		t.Fatalf("spec.suspend = %+v", s)
	}
	if !strings.Contains(h.out.String(), "patchy in namespace patchy suspended") {
		t.Errorf("out = %q", h.out.String())
	}

	// get all says so on stderr (the name output needs no table server).
	h.opts.Output = "name"
	if err := runGet(t.Context(), h.opts, &getFlags{}, "all", nil); err != nil {
		t.Fatalf("get all: %v", err)
	}
	if !strings.Contains(h.errOut.String(), "patchy is suspended in namespace patchy by op@acme.test") {
		t.Errorf("errOut = %q, want the suspended note", h.errOut.String())
	}

	// A second suspend keeps the first.
	h.out.Reset()
	if err := runPipelineAction(t.Context(), h.opts, &actionFlags{reason: "other"}, action.VerbSuspend, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.out.String(), "was already suspended by op@acme.test") ||
		h.pipeline(t).Spec.Suspend.Reason != "upgrade" {
		t.Errorf("second suspend: out %q, reason %q", h.out.String(), h.pipeline(t).Spec.Suspend.Reason)
	}

	if err := runPipelineAction(t.Context(), h.opts, &actionFlags{}, action.VerbResume, nil); err != nil {
		t.Fatalf("resume all: %v", err)
	}
	if p := h.pipeline(t); p.Spec.Suspend != nil || p.Spec.Resumed == nil || p.Spec.Resumed.By != "op@acme.test" {
		t.Errorf("spec after resume = %+v", p.Spec)
	}
}

func TestSuspendAllRefusals(t *testing.T) {
	h := newHarness(t)
	if err := runPipelineAction(t.Context(), h.opts, &actionFlags{selector: "x=y"}, action.VerbSuspend, nil); err == nil {
		t.Error("suspend all -l was accepted")
	}
	if err := runPipelineAction(t.Context(), h.opts, &actionFlags{}, action.VerbSuspend, []string{"x"}); err == nil {
		t.Error("suspend all with a name was accepted")
	}
	if err := runPipelineAction(t.Context(), h.opts, &actionFlags{dryRun: true}, action.VerbSuspend, nil); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	var list v1alpha1.PipelineList
	if err := h.client.List(t.Context(), &list); err != nil || len(list.Items) != 0 {
		t.Errorf("dry run wrote %d pipelines (err %v)", len(list.Items), err)
	}
	h.deny()
	err := runPipelineAction(t.Context(), h.opts, &actionFlags{}, action.VerbSuspend, nil)
	if !errors.Is(err, errDenied) || !strings.Contains(err.Error(), "'suspend' verb on pipelines") {
		t.Errorf("denied suspend = %v, want errDenied naming the verb", err)
	}
}

func TestCanISuspendAllResolvesOnPipelines(t *testing.T) {
	if res, ok := verbResource("suspend", "all"); !ok || res != "pipelines" {
		t.Errorf("verbResource(suspend, all) = %q, %v", res, ok)
	}
	if res, ok := verbResource("suspend", ""); !ok || res != "findings" {
		t.Errorf("verbResource(suspend) = %q, %v", res, ok)
	}
	if _, ok := verbResource("approve", "all"); ok {
		t.Error("approve all resolved")
	}
}
