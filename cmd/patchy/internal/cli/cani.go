// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/kubecfg"
	"github.com/bitwise-media-group/patchy/internal/action"
)

func newCanICmd(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "can-i [verb] [all]",
		Short: "Show which actions your RBAC allows",
		Long: "Show what you may do in this namespace.\n\n" +
			"Each action is a custom RBAC verb, granted on its own. Holding 'approve' says\n" +
			"nothing about 'suspend'. The per-finding verbs (approve, retry, recheck,\n" +
			"expedite, suspend, resume) apply to findings. The integration-scoped verbs\n" +
			"(backfill, replay, reset) apply to integrations. Suspending and resuming patchy\n" +
			"as a whole (suspend all, resume all) is a separate grant of the same two verbs\n" +
			"on pipelines: ask with `can-i suspend all`. With no argument this prints every\n" +
			"verb and your answer for each, which is the fastest way to see why something\n" +
			"was refused.",
		Example: "  patchy can-i\n  patchy can-i approve\n  patchy can-i backfill\n  patchy can-i suspend all\n" +
			"  patchy can-i approve -n patchy",
		Args: cobra.MaximumNArgs(2),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 1 && containsFold(action.PipelineVerbs, args[0]) {
				return []string{"all"}, cobra.ShellCompDirectiveNoFileComp
			}
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return append(append([]string{}, action.ActionVerbs...), action.IntegrationVerbs...),
				cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			verb, noun := "", ""
			if len(args) > 0 {
				verb = args[0]
			}
			if len(args) > 1 {
				noun = args[1]
			}
			return runCanI(cmd.Context(), opts, verb, noun)
		},
	}
	return cmd
}

// verbResource resolves which resource a verb is checked on: the per-finding
// verbs on findings, the integration-scoped ones (backfill, replay, reset) on
// integrations, and suspend or resume of patchy as a whole (noun all or
// pipeline) on pipelines. This matches the resource the admission policy's
// authorizer names. get/list mean the findings read gate.
func verbResource(verb, noun string) (string, bool) {
	if noun != "" {
		if isPipelineNoun(strings.ToLower(verb), noun) {
			return action.ResourcePipelines, true
		}
		return "", false
	}
	switch {
	case containsFold(action.ActionVerbs, verb), strings.EqualFold(verb, "get"), strings.EqualFold(verb, "list"):
		return "findings", true
	case containsFold(action.IntegrationVerbs, verb):
		return "integrations", true
	}
	return "", false
}

func runCanI(ctx context.Context, opts *Options, verb, noun string) error {
	env, err := opts.Connect()
	if err != nil {
		return err
	}
	if env.Namespace == "" {
		return errUsage(fmt.Errorf("can-i needs a single namespace; drop --all-namespaces or pass -n"))
	}

	// A single verb answers yes/no and says so in the exit code, so it can
	// drive a shell conditional.
	if verb != "" {
		resource, ok := verbResource(verb, noun)
		if !ok && noun != "" {
			return errUsage(fmt.Errorf("%s %s is not an action; only suspend all and resume all take a noun",
				verb, noun))
		}
		if !ok {
			return errUsage(fmt.Errorf("unknown verb %q; want one of: %s, %s, get, list",
				verb, strings.Join(action.ActionVerbs, ", "), strings.Join(action.IntegrationVerbs, ", ")))
		}
		allowed, err := opts.access(ctx, env, resource, verb)
		if err != nil {
			return err
		}
		if !allowed {
			notef(opts.Out, "no\n")
			return fmt.Errorf("%w: you may not %s %s in namespace %s", errDenied, verb, resource, env.Namespace)
		}
		notef(opts.Out, "yes\n")
		return nil
	}

	p, err := opts.Printer()
	if err != nil {
		return err
	}
	d := p.Doc()
	d.Section(fmt.Sprintf("Grants in namespace %s", env.Namespace)).
		Field("Identity", opts.identity(ctx, env))

	for _, v := range append([]string{"get", "list"}, action.ActionVerbs...) {
		allowed, err := opts.access(ctx, env, "findings", v)
		if err != nil {
			return err
		}
		d.Field(v, yesNo(allowed))
	}

	d.Section("Integrations")
	for _, v := range append([]string{"get", "list"}, action.IntegrationVerbs...) {
		allowed, err := opts.access(ctx, env, "integrations", v)
		if err != nil {
			return err
		}
		d.Field(v, yesNo(allowed))
	}

	d.Section("Patchy as a whole (suspend all, resume all)")
	for _, v := range action.PipelineVerbs {
		allowed, err := opts.access(ctx, env, action.ResourcePipelines, v)
		if err != nil {
			return err
		}
		d.Field(v, yesNo(allowed))
	}
	return d.Render()
}

// whoami asks the API server which identity this kubeconfig authenticates as.
//
// Every authenticated user may perform this review about themselves, so it
// needs no grant. The answer is what lands in spec.approval.by. A kubeconfig's
// context name is a local label and often differs from the username the
// cluster sees.
func whoami(ctx context.Context, opts *Options, env *kubecfg.Env) string {
	callCtx, cancel := opts.Timeout(ctx)
	defer cancel()

	review := &authenticationv1.SelfSubjectReview{}
	if err := env.Client.Create(callCtx, review); err != nil {
		opts.debugf("self subject review failed: %v", err)
		return "unknown"
	}
	if name := review.Status.UserInfo.Username; name != "" {
		return name
	}
	return "unknown"
}

// canI runs a SelfSubjectAccessReview for one verb on one resource.
//
// It uses the Self- form because asking about yourself needs no grant.
// Asking about another user is privileged, and the CLI has no reason to.
func canI(ctx context.Context, opts *Options, env *kubecfg.Env, resource, verb string) (bool, error) {
	callCtx, cancel := opts.Timeout(ctx)
	defer cancel()

	review := &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: env.Namespace,
				Group:     v1alpha1.GroupVersion.Group,
				Resource:  resource,
				Verb:      verb,
			},
		},
	}
	if err := env.Client.Create(callCtx, review); err != nil {
		return false, fmt.Errorf("access review for %s: %w", verb, err)
	}
	opts.debugf("access review: %s %s = %t (%s)", verb, resource, review.Status.Allowed, review.Status.Reason)
	return review.Status.Allowed, nil
}

// yesNo renders a grant.
func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
