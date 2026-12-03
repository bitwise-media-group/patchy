// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package action_test

import (
	"strings"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// grantBackfill gives username native create on backfillrequests and the
// backfill verb on integrations, so only the policy's via rules decide.
func (e *policyEnv) grantBackfill(t *testing.T, username string) {
	t.Helper()
	safe := strings.NewReplacer("@", "-", ".", "-", ":", "-").Replace(username)
	role := &rbacv1.Role{
		Name: "backfill-" + safe, Namespace: policyNamespace,
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{v1alpha1.GroupVersion.Group},
				Resources: []string{"backfillrequests"}, Verbs: []string{"create", "get"},
			},
			{
				APIGroups: []string{v1alpha1.GroupVersion.Group},
				Resources: []string{"integrations"}, Verbs: []string{"backfill"},
			},
		},
	}
	if err := e.admin.Create(t.Context(), role); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("create role: %v", err)
	}
	binding := &rbacv1.RoleBinding{
		Name: "backfill-" + safe, Namespace: policyNamespace,
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: role.Name},
		Subjects: []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: username}},
	}
	if err := e.admin.Create(t.Context(), binding); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("create rolebinding: %v", err)
	}
}

func recoveryRequest(requestedBy string) *v1alpha1.BackfillRequest {
	return &v1alpha1.BackfillRequest{
		GenerateName: "recovery-", Namespace: policyNamespace,
		Spec: v1alpha1.BackfillRequestSpec{
			IntegrationRef: v1alpha1.LocalObjectReference{Name: "gh"},
			RequestedBy:    requestedBy,
			Repositories:   []string{"acme/orders"},
			Via:            v1alpha1.BackfillViaRecovery,
		},
	}
}

// A recovery request is patchy's own: the integration-controller may file
// one, and a user holding every backfill grant still may not.
func TestPolicyRecoveryRequestsArePatchysOwn(t *testing.T) {
	env := startPolicyEnv(t)

	const controller = "system:serviceaccount:patchy:patchy-integration-controller"
	env.grantBackfill(t, controller)
	ctl := env.userClient(t, controller)
	if err := ctl.Create(t.Context(), recoveryRequest(v1alpha1.BackfillRecoveryRequester)); err != nil {
		t.Fatalf("integration-controller could not file a recovery request: %v", err)
	}

	const user = "op@acme.test"
	env.grantBackfill(t, user)
	c := env.userClient(t, user)
	// The backfill-request policy propagates on its own schedule; give it
	// the same grace the findings policy gets.
	var err error
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if err = c.Create(t.Context(), recoveryRequest(user)); err != nil {
			break
		}
	}
	if !apierrors.IsForbidden(err) && !apierrors.IsInvalid(err) {
		t.Fatalf("a user filed a recovery request: err = %v, want refused", err)
	}
	if !strings.Contains(err.Error(), "only the integration-controller") {
		t.Errorf("refusal = %v, want the policy's reason", err)
	}
}
