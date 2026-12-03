// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package action_test

import (
	"os"
	"reflect"
	"strings"
	"testing"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// The admission policy has to enumerate FindingSpec's fields, because CEL
// cannot subtract keys from a struct: there is no way to say "everything except
// these four". Enumeration means a field added to the Go type would silently
// fall outside the policy and become editable by anyone holding update: a
// security regression with no compile error and no failing behaviour test.
//
// This test closes that gap by deriving the expected field set from the type
// itself. It needs no cluster, so it runs on every `go test`, not only where
// envtest assets exist.

// verbGatedFields may change, each behind its own custom verb.
var verbGatedFields = map[string]string{
	"suspend":  "suspend/resume",
	"approval": "approve",
	"retry":    "retry",
	"expedite": "expedite",
	"recheck":  "recheck",
}

// freeFields may change with plain update and need no verb. Relationship edges
// are documented as human-writable on the type and carry no authority.
var freeFields = map[string]bool{"related": true}

// policyFiles are the two copies of the policy that must stay in step: the
// kustomize base and the Helm mirror. Checking only one lets the other drift,
// and a drifted Helm chart installs a policy that silently leaves a field
// writable, the exact regression this file exists to catch.
var policyFiles = map[string]string{
	"kustomize": "../../deploy/kustomize/base/admission-policy.yaml",
	"helm":      "../../charts/patchy/templates/admission-policy.yaml",
}

func TestAdmissionPolicyCoversEveryFindingSpecField(t *testing.T) {
	specType := reflect.TypeFor[v1alpha1.FindingSpec]()
	for rendering, path := range policyFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s policy: %v", rendering, err)
		}
		policy := string(raw)

		for field := range specType.Fields() {

			name := jsonName(field.Tag.Get("json"))
			if name == "" || name == "-" {
				continue
			}

			t.Run(rendering+"/"+name, func(t *testing.T) {
				switch {
				case verbGatedFields[name] != "":
					// Gated fields are named in their own validation rule.
					if !strings.Contains(policy, "spec."+name) {
						t.Errorf("spec.%s is verb-gated (%s) but %s never mentions it",
							name, verbGatedFields[name], path)
					}
				case freeFields[name]:
					// Absent from the frozen list because a verb gates it.
					// Asserting it stays absent stops it being frozen by
					// accident later.
					if strings.Contains(policy, "spec."+name+" ==") {
						t.Errorf("spec.%s is documented as human-writable but %s freezes it", name, path)
					}
				default:
					// Everything else must be pinned by the frozen-fields rule.
					if !strings.Contains(policy, "old.spec.?"+name+" == object.spec.?"+name) &&
						!strings.Contains(policy, "old.spec."+name+" == object.spec."+name) {
						t.Errorf("spec.%s is new: %s does not freeze it, so anyone holding "+
							"update on findings can now change it. Add it to the frozen-fields "+
							"validation there (and in the other rendering), or to "+
							"freeFields/verbGatedFields here if that is intended.", name, path)
					}
				}
			})
		}
	}
}

// integrationVerbGatedFields maps each request field of IntegrationSpec to
// the custom verb that gates it in the integrations admission policy.
var integrationVerbGatedFields = map[string]string{
	"replay": "replay",
	"reset":  "reset",
}

// TestIntegrationPolicyCoversEveryRequestField mirrors the findings check
// for the integrations policy: every request-shaped field of
// IntegrationSpec (an *ActionRequest) must be gated by
// its own verb in both policy renderings. Unlike findings there is no
// frozen-fields rule (IntegrationSpec is operator configuration), so only
// the request fields are asserted.
func TestIntegrationPolicyCoversEveryRequestField(t *testing.T) {
	specType := reflect.TypeFor[v1alpha1.IntegrationSpec]()
	for rendering, path := range policyFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s policy: %v", rendering, err)
		}
		policy := string(raw)

		for field := range specType.Fields() {

			ft := field.Type
			if ft.Kind() != reflect.Pointer {
				continue
			}
			elem := ft.Elem().Name()
			if elem != "ActionRequest" {
				continue
			}
			name := jsonName(field.Tag.Get("json"))

			t.Run(rendering+"/"+name, func(t *testing.T) {
				verb := integrationVerbGatedFields[name]
				if verb == "" {
					t.Fatalf("IntegrationSpec.%s is a request field with no entry in "+
						"integrationVerbGatedFields; add it and gate it in both policy renderings", name)
				}
				if !strings.Contains(policy, "spec.?"+name) || !strings.Contains(policy, "check('"+verb+"')") {
					t.Errorf("spec.%s is a request field but %s does not gate it behind the %q verb; "+
						"anyone holding update on integrations can now fire it", name, path, verb)
				}
			})
		}
	}
}

// TestAdmissionPolicyExemptsEveryController guards the other direction: a new
// controller that writes Finding spec must be added to the exemption, or the
// pipeline stalls the first time it tries.
//
// Only the kustomize copy is checked: the Helm mirror composes its exempt
// subject list by ranging over the chart's components, so the names never
// appear literally and cannot drift out of step by hand.
func TestAdmissionPolicyExemptsEveryController(t *testing.T) {
	raw, err := os.ReadFile(policyFiles["kustomize"])
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	policy := string(raw)

	accounts, err := os.ReadFile("../../deploy/kustomize/base/serviceaccount.yaml")
	if err != nil {
		t.Fatalf("read serviceaccounts: %v", err)
	}

	for line := range strings.SplitSeq(string(accounts), "\n") {
		name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "name:"))
		// The agent SA runs in the agents namespace and never touches the API.
		// The evaluation controller owns the Evaluation/EvaluationUnit kinds
		// only and never writes Finding spec, so it needs no exemption. The
		// egress broker's only Kubernetes access is TokenReview; it never
		// reads or writes any patchy kind.
		if !strings.HasPrefix(name, "patchy-") || name == "patchy-agent" ||
			name == "patchy-evaluation-controller" ||
			name == "patchy-egress-broker" ||
			strings.Contains(line, "app.kubernetes.io") {
			continue
		}
		subject := "system:serviceaccount:patchy:" + name
		if !strings.Contains(policy, subject) {
			t.Errorf("service account %s is not exempt from the admission policy; if it writes "+
				"Finding spec it will be denied, and if it does not, say so here", name)
		}
	}
}

// TestBackfillRequestPolicyRules pins the BackfillRequest policy's rules in
// both renderings: the requester is the creator, only the status server
// files maintained requests, only the integration-controller files recovery
// ones, a request that runs at once needs the backfill verb, and so does a
// decision.
func TestBackfillRequestPolicyRules(t *testing.T) {
	for rendering, path := range policyFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s policy: %v", rendering, err)
		}
		policy := string(raw)
		for _, want := range []string{
			"resources: [backfillrequests]",
			"object.spec.requestedBy == request.userInfo.username",
			"variables.via != 'maintained'",
			"variables.via != 'recovery'",
			"variables.via == 'requested'",
			"variables.old.spec.?decision == object.spec.?decision",
			"check('backfill')",
		} {
			if !strings.Contains(policy, want) {
				t.Errorf("%s backfill request policy is missing %q", path, want)
			}
		}
		if strings.Contains(policy, "spec.backfill") {
			t.Errorf("%s still gates the removed spec.backfill", path)
		}
	}
}

// jsonName extracts the field name from a json struct tag.
func jsonName(tag string) string {
	name, _, _ := strings.Cut(tag, ",")
	return name
}
