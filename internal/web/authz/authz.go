// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package authz

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bitwise-media-group/patchy/internal/action"
	"github.com/bitwise-media-group/patchy/internal/web/auth"
)

// The verb vocabulary is owned by internal/action, which also holds the
// state-machine gating behind each verb; authz only resolves who may use them.
// Re-exported here so the server keeps reading its grants and its actions from
// one place.
const (
	// VerbApprove is the custom RBAC verb behind the approve action.
	VerbApprove = action.VerbApprove
	// VerbRetry is the custom RBAC verb behind the retry action (recover a
	// Failed finding to the state it failed from).
	VerbRetry = action.VerbRetry
	// VerbRecheck is the custom RBAC verb behind the recheck action (look
	// for a handed-off finding's repository again, optionally naming it).
	VerbRecheck = action.VerbRecheck
	// VerbExpedite is the custom RBAC verb behind the expedite action (skip
	// the waiting stages: accumulation, minimum age, queue position).
	VerbExpedite = action.VerbExpedite
	// VerbSuspend is the custom RBAC verb behind the suspend action.
	VerbSuspend = action.VerbSuspend
	// VerbResume is the custom RBAC verb behind the resume action.
	VerbResume = action.VerbResume
	// VerbBackfill is the custom RBAC verb (on integrations) behind the
	// backfill action: list an integration's pre-existing open alerts into
	// findings.
	VerbBackfill = action.VerbBackfill
	// VerbReplay is the custom RBAC verb (on integrations) behind the
	// replay action (redeliver the webhook delivery log; demo tooling).
	VerbReplay = action.VerbReplay
	// VerbReset is the custom RBAC verb (on integrations) behind the reset
	// action (delete every pipeline resource; demo tooling).
	VerbReset = action.VerbReset
)

// ActionVerbs lists the per-finding custom verbs in the order the UI
// receives them.
var ActionVerbs = action.ActionVerbs

// AdminVerbs lists the demo-tooling custom verbs the user menu renders,
// resolved on integrations like every integration-scoped verb.
var AdminVerbs = action.AdminVerbs

// IntegrationVerbs lists the integration-scoped custom verbs in the order
// the UI receives them.
var IntegrationVerbs = action.IntegrationVerbs

// MaintainedVerbs lists the scoped maintainer verbs and the base verb each
// stands in for.
var MaintainedVerbs = action.MaintainedVerbs

// PipelineVerbs lists the verbs on the namespace's Pipeline switch (suspend
// and resume patchy as a whole), resolved on pipelines.
var PipelineVerbs = action.PipelineVerbs

// group is the API group carrying the custom verbs.
const group = "patchy.bitwisemedia.uk"

// defaultTTL bounds how stale a cached grant may be. It is short so a
// revoked approver loses the buttons within seconds; the seventeen SARs per
// identity per window (see Reviewer.Grants) are cheap.
const defaultTTL = 20 * time.Second

// cacheLimit bounds the grant cache. At the limit the cache resets rather
// than evicting piecemeal; grants rebuild in one round of reviews.
const cacheLimit = 1024

// Grants is what one identity may do in the server's namespace. RBAC is
// namespace-scoped, so grants apply uniformly across findings.
type Grants struct {
	// View reports native get on findings: the dashboard read gate.
	View bool
	// Metrics reports native get on findingrollups: the metrics read gate.
	Metrics bool
	// Config reports native get on integrations: the configuration-view
	// read gate.
	Config bool
	// Verbs are the granted custom action verbs, in ActionVerbs order.
	Verbs []string
	// Integration are the granted integration-scoped verbs, in
	// IntegrationVerbs order.
	Integration []string
	// Admin are the granted demo-tooling verbs (the AdminVerbs subset of
	// Integration), kept separate so the user menu and the adminActions
	// wire field stay stable.
	Admin []string
	// Maintained are the granted scoped maintainer verbs
	// (backfill-maintained, approve-maintained, expedite-maintained), in
	// MaintainedVerbs order.
	Maintained []string
	// Pipeline are the granted verbs on the namespace's Pipeline switch
	// (suspend, resume), in PipelineVerbs order.
	Pipeline []string
}

// AllowsPipeline reports whether the verb on the Pipeline switch is
// granted.
func (g Grants) AllowsPipeline(verb string) bool {
	return slices.Contains(g.Pipeline, verb)
}

// AllowsMaintained reports whether the scoped verb standing in for base
// (backfill, approve or expedite) is granted.
func (g Grants) AllowsMaintained(base string) bool {
	m, ok := action.MaintainedFor(base)
	return ok && slices.Contains(g.Maintained, m.Verb)
}

// Allows reports whether the per-finding verb is granted.
func (g Grants) Allows(verb string) bool {
	return slices.Contains(g.Verbs, verb)
}

// AllowsAdmin reports whether the demo-tooling verb is granted.
func (g Grants) AllowsAdmin(verb string) bool {
	return slices.Contains(g.Admin, verb)
}

// AllowsIntegration reports whether the integration-scoped verb is granted.
func (g Grants) AllowsIntegration(verb string) bool {
	return slices.Contains(g.Integration, verb)
}

// Full is the bypass granter for auth mode none: everything, for everyone.
type Full struct{}

// Grants returns every grant.
func (Full) Grants(context.Context, auth.Identity) (Grants, error) {
	return Grants{
		View:        true,
		Metrics:     true,
		Config:      true,
		Verbs:       append([]string(nil), ActionVerbs...),
		Integration: append([]string(nil), IntegrationVerbs...),
		Admin:       append([]string(nil), AdminVerbs...),
		Maintained:  maintainedVerbNames(),
		Pipeline:    append([]string(nil), PipelineVerbs...),
	}, nil
}

func maintainedVerbNames() []string {
	out := make([]string, 0, len(MaintainedVerbs))
	for _, m := range MaintainedVerbs {
		out = append(out, m.Verb)
	}
	return out
}

// Reviewer resolves grants through SubjectAccessReviews, cached briefly per
// identity.
type Reviewer struct {
	client    client.Client
	namespace string
	ttl       time.Duration
	now       func() time.Time

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	grants  Grants
	expires time.Time
}

// NewReviewer builds a Reviewer for the server's namespace. ttl <= 0 uses
// the default.
func NewReviewer(c client.Client, namespace string, ttl time.Duration) *Reviewer {
	if ttl <= 0 {
		ttl = defaultTTL
	}
	return &Reviewer{
		client:    c,
		namespace: namespace,
		ttl:       ttl,
		now:       time.Now,
		cache:     make(map[string]cached),
	}
}

// Grants resolves the identity's grants: native get on findings for View,
// on findingrollups for Metrics and on integrations for Config, then one
// review per custom verb on its own resource, the scoped maintainer verbs
// included (17 SARs per identity per TTL window).
func (r *Reviewer) Grants(ctx context.Context, id auth.Identity) (Grants, error) {
	key := cacheKey(id)
	r.mu.Lock()
	if hit, ok := r.cache[key]; ok && r.now().Before(hit.expires) {
		r.mu.Unlock()
		return hit.grants, nil
	}
	r.mu.Unlock()

	var g Grants
	view, err := r.review(ctx, id, "findings", "get")
	if err != nil {
		return Grants{}, err
	}
	g.View = view
	metrics, err := r.review(ctx, id, "findingrollups", "get")
	if err != nil {
		return Grants{}, err
	}
	g.Metrics = metrics
	for _, verb := range ActionVerbs {
		allowed, err := r.review(ctx, id, "findings", verb)
		if err != nil {
			return Grants{}, err
		}
		if allowed {
			g.Verbs = append(g.Verbs, verb)
		}
	}
	config, err := r.review(ctx, id, "integrations", "get")
	if err != nil {
		return Grants{}, err
	}
	g.Config = config
	for _, verb := range IntegrationVerbs {
		allowed, err := r.review(ctx, id, "integrations", verb)
		if err != nil {
			return Grants{}, err
		}
		if allowed {
			g.Integration = append(g.Integration, verb)
			if slices.Contains(AdminVerbs, verb) {
				g.Admin = append(g.Admin, verb)
			}
		}
	}

	for _, m := range MaintainedVerbs {
		allowed, err := r.review(ctx, id, m.Resource, m.Verb)
		if err != nil {
			return Grants{}, err
		}
		if allowed {
			g.Maintained = append(g.Maintained, m.Verb)
		}
	}
	for _, verb := range PipelineVerbs {
		allowed, err := r.review(ctx, id, action.ResourcePipelines, verb)
		if err != nil {
			return Grants{}, err
		}
		if allowed {
			g.Pipeline = append(g.Pipeline, verb)
		}
	}

	r.mu.Lock()
	if len(r.cache) >= cacheLimit {
		r.cache = make(map[string]cached)
	}
	r.cache[key] = cached{grants: g, expires: r.now().Add(r.ttl)}
	r.mu.Unlock()
	return g, nil
}

// review runs one SubjectAccessReview for verb on the given resource.
func (r *Reviewer) review(ctx context.Context, id auth.Identity, resource, verb string) (bool, error) {
	sar := &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			User:   id.Username,
			Groups: id.Groups,
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: r.namespace,
				Group:     group,
				Resource:  resource,
				Verb:      verb,
			},
		},
	}
	if err := r.client.Create(ctx, sar); err != nil {
		return false, fmt.Errorf("access review %s %s for %s: %w", verb, resource, id.Username, err)
	}
	return sar.Status.Allowed, nil
}

// cacheKey folds the identity into a stable cache key; groups are order-
// insensitive.
func cacheKey(id auth.Identity) string {
	groups := append([]string(nil), id.Groups...)
	slices.Sort(groups)
	return id.Username + "\x00" + strings.Join(groups, "\x00")
}
