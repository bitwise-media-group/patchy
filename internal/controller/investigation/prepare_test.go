// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package investigation

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/agentresult"
	"github.com/bitwise-media-group/patchy/internal/jobs"
)

// launchRepo is the granted investigation's Repository in the given state.
func launchRepo(conds ...metav1.Condition) *v1alpha1.Repository {
	return &v1alpha1.Repository{
		Name: "finding-aa-1-src", Namespace: "patchy",
		Spec: v1alpha1.RepositorySpec{URL: "https://github.com/acme/orders"},
		Status: v1alpha1.RepositoryStatus{
			ResolvedSHA: "abc123",
			// A pre-restart URL: the status still names it, but the store
			// no longer serves it.
			Artifact:   &v1alpha1.Artifact{URL: "http://arts/old.tar.gz", Digest: "deadbeef"},
			Conditions: conds,
		},
	}
}

func getInv(t *testing.T, r *InvestigationReconciler) *v1alpha1.Investigation {
	t.Helper()
	var inv v1alpha1.Investigation
	if err := r.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1-inv-1"}, &inv); err != nil {
		t.Fatalf("Get investigation: %v", err)
	}
	return &inv
}

// TestLaunchWaitsForReadyArtifact: a Repository that names an artifact but is
// not Ready (the source-controller restarted and has not re-fetched it yet)
// holds the launch, rather than creating a Job whose fetch would 404.
func TestLaunchWaitsForReadyArtifact(t *testing.T) {
	cases := []struct {
		name  string
		conds []metav1.Condition
	}{
		{"no ready condition", nil},
		{"artifact missing", []metav1.Condition{{
			Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "ArtifactMissing",
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			objs := investigationFixture()
			objs[1].(*v1alpha1.Investigation).Status.JobRef = nil
			runner := &fakeRunner{}
			r, c := newInvestigation(t, runner, append(objs, launchRepo(tc.conds...))...)

			res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: "finding-aa-1-inv-1"})
			if err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			if len(runner.created) != 0 {
				t.Fatalf("jobs created = %d, want none before the artifact is Ready", len(runner.created))
			}
			if res.RequeueAfter <= 0 {
				t.Errorf("result = %+v, want a requeue to check the artifact again", res)
			}
			if inv := getInv(t, r); inv.Status.Phase != v1alpha1.RunRunning || inv.Status.JobRef != nil {
				t.Errorf("investigation phase %q jobRef %+v, want Running with no Job", inv.Status.Phase, inv.Status.JobRef)
			}
			if got := getF(t, c).Status.Phase; got != v1alpha1.PhaseInvestigating {
				t.Errorf("finding phase = %q, want Investigating", got)
			}
		})
	}
}

// TestLaunchFailsOnStalledArtifact: a Repository whose fetch has stalled
// waits for a human, so the run fails (prepare_failed) instead of holding its
// slot forever.
func TestLaunchFailsOnStalledArtifact(t *testing.T) {
	objs := investigationFixture()
	objs[1].(*v1alpha1.Investigation).Status.JobRef = nil
	repo := launchRepo(
		metav1.Condition{Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "ResolveFailed"},
		metav1.Condition{Type: v1alpha1.ConditionStalled, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ForgeReasonNotFound, Message: "check the branch exists"},
	)
	runner := &fakeRunner{}
	r, c := newInvestigation(t, runner, append(objs, repo)...)
	applyOnce(t, r)

	if len(runner.created) != 0 {
		t.Fatalf("jobs created = %d, want none for a stalled artifact", len(runner.created))
	}
	inv := getInv(t, r)
	if inv.Status.Phase != v1alpha1.RunFailed || inv.Status.Stage == nil ||
		inv.Status.Stage.Outcome != agentresult.OutcomePrepareFailed {
		t.Fatalf("investigation phase %q stage %+v, want Failed with prepare_failed", inv.Status.Phase, inv.Status.Stage)
	}
	f := getF(t, c)
	if f.Status.Phase != v1alpha1.PhaseEnhanced {
		t.Errorf("finding phase = %q, want Enhanced (attempt 1 of 2 reverts for the gate)", f.Status.Phase)
	}
	if !strings.Contains(f.Status.LastFailureReason, "check the branch exists") {
		t.Errorf("lastFailureReason = %q, want the stall's hint", f.Status.LastFailureReason)
	}
}

// TestCollectFailsNeverStartedJob: a Job whose prepare step failed never
// runs the agent and can never report. The run fails at once (it used to
// back off on the Job forever, leaving the finding Remediating/Investigating
// with nothing but suspend available).
func TestCollectFailsNeverStartedJob(t *testing.T) {
	runner := &fakeRunner{done: true, resultErr: &jobs.NeverStartedError{
		Job: "job-1", PodPhase: corev1.PodFailed, Reason: "PodInitializing",
		InitContainer: "prepare", ExitCode: 22, InitReason: "Error",
	}}
	r, c := newInvestigation(t, runner, investigationFixture()...)
	applyOnce(t, r)

	inv := getInv(t, r)
	if inv.Status.Phase != v1alpha1.RunFailed || inv.Status.Stage == nil ||
		inv.Status.Stage.Outcome != agentresult.OutcomePrepareFailed {
		t.Fatalf("investigation phase %q stage %+v, want Failed with prepare_failed", inv.Status.Phase, inv.Status.Stage)
	}
	f := getF(t, c)
	if f.Status.Phase != v1alpha1.PhaseEnhanced || f.Status.ActiveRun != nil {
		t.Errorf("finding phase %q activeRun %+v, want Enhanced with no active run", f.Status.Phase, f.Status.ActiveRun)
	}
	if !strings.Contains(f.Status.LastFailureReason, "init container prepare exited 22") {
		t.Errorf("lastFailureReason = %q, want the init container's exit", f.Status.LastFailureReason)
	}
}
