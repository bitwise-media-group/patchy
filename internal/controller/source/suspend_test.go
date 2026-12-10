// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package source

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

func TestRepositoryFetchesNothingWhileSuspended(t *testing.T) {
	gh := &fakeForgeClient{defaultBranch: "main", headSHA: "abc123", tarball: "tar-bytes"}
	pl := &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: "patchy",
		Spec: v1alpha1.PipelineSpec{Suspend: &v1alpha1.PipelineSuspension{By: "op", At: metav1.Now()}},
	}
	r, c := harness(t, gh, testForge("gh"), testRepository(), pl)
	if res := reconcile(t, r); res.RequeueAfter != 0 {
		t.Errorf("held Repository requeued after %v; the resume wakes it", res.RequeueAfter)
	}
	if gh.headCalls != 0 || gh.tarballCalls != 0 {
		t.Fatalf("forge called while suspended: %d head, %d tarball", gh.headCalls, gh.tarballCalls)
	}
	if repo := getRepo(t, c); repo.Status.ResolvedSHA != "" || repo.Status.Artifact != nil {
		t.Errorf("status = %+v, want nothing fetched", repo.Status)
	}
	if r.paused.Len() != 1 {
		t.Errorf("held = %d, want the Repository remembered", r.paused.Len())
	}
}
