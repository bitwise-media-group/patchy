// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package authz

import (
	"context"
	"slices"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/bitwise-media-group/patchy/internal/kube"
	"github.com/bitwise-media-group/patchy/internal/web/auth"
)

// sarClient fabricates SubjectAccessReview responses: allow decides per
// (user, resource, verb) and calls counts reviews.
func sarClient(t *testing.T, calls *int, allow func(user, resource, verb string) bool) client.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(kube.Scheme()).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
				sar, ok := obj.(*authorizationv1.SubjectAccessReview)
				if !ok {
					t.Fatalf("unexpected create of %T", obj)
				}
				*calls++
				switch res := sar.Spec.ResourceAttributes.Resource; res {
				case "findings", "findingrollups", "integrations", "pipelines":
				default:
					t.Errorf("review resource = %q, want findings, findingrollups, integrations or pipelines", res)
				}
				sar.Status.Allowed = allow(sar.Spec.User, sar.Spec.ResourceAttributes.Resource,
					sar.Spec.ResourceAttributes.Verb)
				return nil
			},
		}).
		Build()
}

func TestReviewerGrants(t *testing.T) {
	cases := []struct {
		name            string
		allow           func(user, resource, verb string) bool
		wantView        bool
		wantMetrics     bool
		wantConfig      bool
		wantVerbs       []string
		wantIntegration []string
		wantAdmin       []string
		wantMaintained  []string
		wantPipeline    []string
	}{
		{
			name:     "viewer only",
			allow:    func(_, resource, verb string) bool { return resource == "findings" && verb == "get" },
			wantView: true,
		},
		{
			name: "approver",
			allow: func(_, resource, verb string) bool {
				return resource == "findings" && (verb == "get" || verb == VerbApprove)
			},
			wantView:  true,
			wantVerbs: []string{VerbApprove},
		},
		{
			name:            "operator",
			allow:           func(string, string, string) bool { return true },
			wantView:        true,
			wantMetrics:     true,
			wantConfig:      true,
			wantVerbs:       []string{VerbApprove, VerbRetry, VerbRecheck, VerbExpedite, VerbSuspend, VerbResume},
			wantIntegration: []string{VerbBackfill, VerbReplay, VerbReset},
			wantAdmin:       []string{VerbReplay, VerbReset},
			wantMaintained:  []string{"backfill-maintained", "approve-maintained", "expedite-maintained"},
			wantPipeline:    []string{VerbSuspend, VerbResume},
		},
		{
			// Suspending patchy as a whole is its own grant, on pipelines:
			// the per-finding suspend on findings does not confer it, and
			// it confers nothing on findings.
			name: "pipeline switch only",
			allow: func(_, resource, verb string) bool {
				return resource == "pipelines" && (verb == VerbSuspend || verb == VerbResume)
			},
			wantPipeline: []string{VerbSuspend, VerbResume},
		},
		{
			name:        "metrics only",
			allow:       func(_, resource, verb string) bool { return resource == "findingrollups" && verb == "get" },
			wantMetrics: true,
		},
		{
			name:  "nothing",
			allow: func(string, string, string) bool { return false },
		},
		{
			// A verb grant without view still surfaces: the view gate and
			// the action gate are independent reviews.
			name:      "actions without view",
			allow:     func(_, resource, verb string) bool { return resource == "findings" && verb == VerbSuspend },
			wantVerbs: []string{VerbSuspend},
		},
		{
			// The integration-scoped verbs resolve on integrations, never
			// on findings: a findings-only grant of "backfill" is inert.
			name: "integration verbs need the integrations resource",
			allow: func(_, resource, verb string) bool {
				return resource == "findings" && verb == VerbBackfill
			},
		},
		{
			name: "config view plus backfill only",
			allow: func(_, resource, verb string) bool {
				return resource == "integrations" && (verb == "get" || verb == VerbBackfill)
			},
			wantConfig:      true,
			wantIntegration: []string{VerbBackfill},
		},
		{
			// The maintainer role: view, plus the scoped verbs, each on its
			// own resource. A scoped verb on the wrong resource is inert.
			name: "maintainer",
			allow: func(_, resource, verb string) bool {
				return map[string]bool{
					"findings/get": true, "findings/approve-maintained": true,
					"findings/expedite-maintained": true, "integrations/backfill-maintained": true,
				}[resource+"/"+verb]
			},
			wantView:       true,
			wantMaintained: []string{"backfill-maintained", "approve-maintained", "expedite-maintained"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			r := NewReviewer(sarClient(t, &calls, tc.allow), "patchy", 0)
			g, err := r.Grants(t.Context(), auth.Identity{Username: "u"})
			if err != nil {
				t.Fatalf("Grants: %v", err)
			}
			if g.View != tc.wantView || g.Metrics != tc.wantMetrics || g.Config != tc.wantConfig {
				t.Errorf("View/Metrics/Config = %v/%v/%v, want %v/%v/%v",
					g.View, g.Metrics, g.Config, tc.wantView, tc.wantMetrics, tc.wantConfig)
			}
			checkVerbs(t, "Verbs", g.Verbs, tc.wantVerbs)
			checkVerbs(t, "Integration", g.Integration, tc.wantIntegration)
			checkVerbs(t, "Admin", g.Admin, tc.wantAdmin)
			checkVerbs(t, "Maintained", g.Maintained, tc.wantMaintained)
			checkVerbs(t, "Pipeline", g.Pipeline, tc.wantPipeline)
			for _, verb := range PipelineVerbs {
				if got, want := g.AllowsPipeline(verb), slices.Contains(tc.wantPipeline, verb); got != want {
					t.Errorf("AllowsPipeline(%s) = %v, want %v", verb, got, want)
				}
			}
			checkAllowsMaintained(t, g, len(tc.wantMaintained) > 0)
		})
	}
}

func checkVerbs(t *testing.T, field string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", field, got, want)
	}
}

func checkAllowsMaintained(t *testing.T, g Grants, want bool) {
	t.Helper()
	for _, base := range []string{VerbBackfill, VerbApprove, VerbExpedite} {
		if got := g.AllowsMaintained(base); got != want {
			t.Errorf("AllowsMaintained(%s) = %v, want %v", base, got, want)
		}
	}
	if g.AllowsMaintained(VerbRetry) {
		t.Error("AllowsMaintained(retry) = true; retry has no scoped verb")
	}
}

func TestReviewerCache(t *testing.T) {
	calls := 0
	r := NewReviewer(sarClient(t, &calls, func(string, string, string) bool { return true }), "patchy", time.Minute)
	now := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }

	id := auth.Identity{Username: "u", Groups: []string{"b", "a"}}
	if _, err := r.Grants(t.Context(), id); err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if calls != 17 {
		t.Fatalf("first resolve made %d reviews, want 17", calls)
	}

	// Same identity with reordered groups hits the cache.
	if _, err := r.Grants(t.Context(), auth.Identity{Username: "u", Groups: []string{"a", "b"}}); err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if calls != 17 {
		t.Errorf("cached resolve made %d extra reviews", calls-17)
	}

	// A different identity misses.
	if _, err := r.Grants(t.Context(), auth.Identity{Username: "v"}); err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if calls != 34 {
		t.Errorf("distinct identity made %d reviews total, want 34", calls)
	}

	// Expiry re-resolves.
	now = now.Add(2 * time.Minute)
	if _, err := r.Grants(t.Context(), id); err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if calls != 51 {
		t.Errorf("expired resolve made %d reviews total, want 51", calls)
	}
}

func TestFullGrantsEverything(t *testing.T) {
	g, err := Full{}.Grants(t.Context(), auth.Identity{})
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if !g.View || !g.Metrics || !g.Config || !slices.Equal(g.Verbs, ActionVerbs) ||
		!slices.Equal(g.Integration, IntegrationVerbs) || !slices.Equal(g.Admin, AdminVerbs) {
		t.Errorf("Full grants = %+v, want everything", g)
	}
	for _, verb := range ActionVerbs {
		if !g.Allows(verb) {
			t.Errorf("Allows(%s) = false", verb)
		}
	}
	for _, verb := range IntegrationVerbs {
		if !g.AllowsIntegration(verb) {
			t.Errorf("AllowsIntegration(%s) = false", verb)
		}
	}
}
