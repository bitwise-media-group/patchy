// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package action_test

import (
	"strings"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/kube"
)

// pipelineClient impersonates username, granted the native writes on
// pipelines plus exactly the given custom verbs on them.
func (e *policyEnv) pipelineClient(t *testing.T, username string, verbs ...string) client.Client {
	t.Helper()
	safe := strings.NewReplacer("@", "-", ".", "-", ":", "-").Replace(username)
	role := &rbacv1.Role{
		Name: "pipeline-" + safe, Namespace: policyNamespace,
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{v1alpha1.GroupVersion.Group},
			Resources: []string{"pipelines"},
			Verbs:     append([]string{"get", "create", "update", "delete"}, verbs...),
		}},
	}
	if err := e.admin.Create(t.Context(), role); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("create role: %v", err)
	}
	binding := &rbacv1.RoleBinding{
		Name: "pipeline-" + safe, Namespace: policyNamespace,
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: role.Name},
		Subjects: []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: username}},
	}
	if err := e.admin.Create(t.Context(), binding); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("create rolebinding: %v", err)
	}
	cfg := rest.CopyConfig(e.cfg)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: username}
	c, err := client.New(cfg, client.Options{Scheme: kube.Scheme()})
	if err != nil {
		t.Fatalf("build user client: %v", err)
	}
	return c
}

func suspendedPipeline(by string) *v1alpha1.Pipeline {
	return &v1alpha1.Pipeline{
		Name: v1alpha1.PipelineName, Namespace: policyNamespace,
		Spec: v1alpha1.PipelineSpec{Suspend: &v1alpha1.PipelineSuspension{By: by, At: metav1.Now()}},
	}
}

// eventuallyRefused retries write until the policy (which propagates on its
// own schedule) refuses it, and returns the refusal.
func eventuallyRefused(t *testing.T, write func() error) error {
	t.Helper()
	var err error
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if err = write(); err != nil {
			return err
		}
	}
	t.Fatal("the write was never refused")
	return nil
}

// Suspending patchy as a whole needs the suspend verb on pipelines, and
// resuming needs resume: the per-finding verbs confer neither.
func TestPolicyPipelineVerbs(t *testing.T) {
	env := startPolicyEnv(t)
	key := types.NamespacedName{Namespace: policyNamespace, Name: v1alpha1.PipelineName}

	// Without the verb a user may not create a suspended Pipeline.
	const dev = "dev@acme.test"
	devc := env.pipelineClient(t, dev)
	err := eventuallyRefused(t, func() error {
		if err := devc.Create(t.Context(), suspendedPipeline(dev)); err != nil {
			return err
		}
		// Admitted before the policy was ready: undo and try again.
		_ = env.admin.Delete(t.Context(), suspendedPipeline(dev))
		return nil
	})
	if !strings.Contains(err.Error(), "'suspend' verb on pipelines") {
		t.Fatalf("refusal = %v, want the suspend verb named", err)
	}

	// With it they may, but only in their own name.
	const op = "op@acme.test"
	opc := env.pipelineClient(t, op, "suspend")
	if err := opc.Create(t.Context(), suspendedPipeline("someone-else")); err == nil ||
		!strings.Contains(err.Error(), "your own username") {
		t.Fatalf("suspend in another's name = %v, want refused", err)
	}
	if err := opc.Create(t.Context(), suspendedPipeline(op)); err != nil {
		t.Fatalf("suspend with the verb: %v", err)
	}

	// Resuming needs resume, which op lacks: clearing spec.suspend and
	// deleting the suspended Pipeline are both refused.
	var p v1alpha1.Pipeline
	if err := opc.Get(t.Context(), key, &p); err != nil {
		t.Fatal(err)
	}
	p.Spec.Suspend = nil
	p.Spec.Resumed = &v1alpha1.ActionRequest{By: op, At: metav1.Now()}
	if err := opc.Update(t.Context(), &p); err == nil || !strings.Contains(err.Error(), "'resume' verb") {
		t.Fatalf("resume without the verb = %v, want refused", err)
	}
	if err := opc.Delete(t.Context(), &v1alpha1.Pipeline{Name: key.Name, Namespace: key.Namespace}); err == nil ||
		!strings.Contains(err.Error(), "'resume' verb") {
		t.Fatalf("deleting the suspended Pipeline without resume = %v, want refused", err)
	}

	// A resumer may lift it.
	const lead = "lead@acme.test"
	leadc := env.pipelineClient(t, lead, "resume")
	if err := leadc.Get(t.Context(), key, &p); err != nil {
		t.Fatal(err)
	}
	p.Spec.Suspend = nil
	p.Spec.Resumed = &v1alpha1.ActionRequest{By: lead, At: metav1.Now()}
	if err := leadc.Update(t.Context(), &p); err != nil {
		t.Fatalf("resume with the verb: %v", err)
	}
}
