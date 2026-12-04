// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package remediation

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/agentresult"
	"github.com/bitwise-media-group/patchy/internal/jobs"
)

const prepRem = "finding-aa-1-rem-1"

// readRun returns the Remediation and its Finding.
func readRun(t *testing.T, c client.Client) (*v1alpha1.Remediation, *v1alpha1.Finding) {
	t.Helper()
	var rem v1alpha1.Remediation
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: prepRem}, &rem); err != nil {
		t.Fatalf("Get remediation: %v", err)
	}
	var fnd v1alpha1.Finding
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "patchy", Name: "finding-aa-1"}, &fnd); err != nil {
		t.Fatalf("Get finding: %v", err)
	}
	return &rem, &fnd
}

// unlaunched is the granted Remediation fixture with no Job yet, its
// Repository's conditions replaced by conds.
func unlaunched(conds ...metav1.Condition) []client.Object {
	objs := runningRemediation()
	objs[1].(*v1alpha1.Remediation).Status.JobRef = nil
	objs[3].(*v1alpha1.Repository).Status.Conditions = conds
	return objs
}

// TestRemediationLaunchWaitsForReadyArtifact: after a source-controller
// restart the Repository still names its old artifact URL, but is not Ready
// until it is re-fetched. The launch waits rather than create a Job whose
// prepare step would 404.
func TestRemediationLaunchWaitsForReadyArtifact(t *testing.T) {
	runner := &fakeCRRunner{}
	r, c := newRemediation(t, runner, &fakeForge{}, unlaunched(metav1.Condition{
		Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "ArtifactMissing",
	})...)

	res, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "patchy", Name: prepRem})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(runner.created) != 0 {
		t.Fatalf("jobs created = %d, want none before the artifact is Ready", len(runner.created))
	}
	if res.RequeueAfter <= 0 {
		t.Errorf("result = %+v, want a requeue to check the artifact again", res)
	}
	rem, fnd := readRun(t, c)
	if rem.Status.Phase != v1alpha1.RunRunning || fnd.Status.Phase != v1alpha1.PhaseRemediating {
		t.Errorf("run %q finding %q, want Running/Remediating while waiting", rem.Status.Phase, fnd.Status.Phase)
	}
}

// TestRemediationLaunchFailsOnStalledArtifact: a stalled fetch waits for a
// human, so the run fails (prepare_failed) and the finding re-queues.
func TestRemediationLaunchFailsOnStalledArtifact(t *testing.T) {
	runner := &fakeCRRunner{}
	r, c := newRemediation(t, runner, &fakeForge{}, unlaunched(
		metav1.Condition{Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "ArtifactTooLarge"},
		metav1.Condition{Type: v1alpha1.ConditionStalled, Status: metav1.ConditionTrue,
			Reason: "ArtifactTooLarge", Message: "tarball exceeds the 16-byte artifact cap"},
	)...)
	remOnce(t, r, prepRem)

	if len(runner.created) != 0 {
		t.Fatalf("jobs created = %d, want none for a stalled artifact", len(runner.created))
	}
	rem, fnd := readRun(t, c)
	if rem.Status.Phase != v1alpha1.RunFailed || rem.Status.Stage == nil ||
		rem.Status.Stage.Outcome != agentresult.OutcomePrepareFailed {
		t.Fatalf("run phase %q stage %+v, want Failed with prepare_failed", rem.Status.Phase, rem.Status.Stage)
	}
	if fnd.Status.Phase != v1alpha1.PhaseQueued {
		t.Errorf("finding phase = %q, want Queued (attempt 1 of 2)", fnd.Status.Phase)
	}
}

// TestRemediationCollectFailsNeverStartedJob: a Job whose agent never ran
// fails the run at once, re-queueing the finding within its attempt budget,
// instead of backing off forever with the finding stuck Remediating.
func TestRemediationCollectFailsNeverStartedJob(t *testing.T) {
	runner := &fakeCRRunner{done: true, resultErr: &jobs.NeverStartedError{
		Job: "job-rem-1", PodPhase: corev1.PodFailed, Reason: "PodInitializing",
		InitContainer: "prepare", ExitCode: 22, InitReason: "Error",
	}}
	r, c := newRemediation(t, runner, &fakeForge{}, runningRemediation()...)
	remOnce(t, r, prepRem)

	rem, fnd := readRun(t, c)
	if rem.Status.Phase != v1alpha1.RunFailed || rem.Status.Stage == nil ||
		rem.Status.Stage.Outcome != agentresult.OutcomePrepareFailed {
		t.Fatalf("run phase %q stage %+v, want Failed with prepare_failed", rem.Status.Phase, rem.Status.Stage)
	}
	if fnd.Status.Phase != v1alpha1.PhaseQueued || fnd.Status.ActiveRun != nil {
		t.Errorf("finding phase %q activeRun %+v, want Queued with no active run", fnd.Status.Phase, fnd.Status.ActiveRun)
	}
	if !strings.Contains(fnd.Status.LastFailureReason, "prepare_failed: pod phase Failed") {
		t.Errorf("lastFailureReason = %q, want the prepare failure", fnd.Status.LastFailureReason)
	}
}
