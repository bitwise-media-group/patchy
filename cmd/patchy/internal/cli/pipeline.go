// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"fmt"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/kubecfg"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/resource"
	"github.com/bitwise-media-group/patchy/internal/action"
)

// pipelineHelp extends the suspend and resume help with the whole-pipeline
// form.
var pipelineHelp = map[string]string{
	action.VerbSuspend: "`patchy suspend all` suspends patchy as a whole in the namespace. Every controller\n" +
		"stops taking steps: no enrichment, no investigations or fixes, no pushes, pull\n" +
		"requests or issue updates, and no new agent runs. Alerts from scanners are still\n" +
		"recorded, and agent runs already going finish; their results wait. --reason is\n" +
		"shown on every page of the status page. It needs the 'suspend' verb on pipelines,\n" +
		"a separate grant from suspending findings. `patchy resume all` lifts it.",
	action.VerbResume: "`patchy resume all` resumes patchy as a whole after `patchy suspend all`. Held\n" +
		"work carries on from where it stopped: the queue keeps its order, and waiting\n" +
		"periods (accumulation, minimum age, retry windows) leave out the paused time. It\n" +
		"needs the 'resume' verb on pipelines.",
}

// pipelineExample extends the suspend and resume examples.
var pipelineExample = map[string]string{
	action.VerbSuspend: "\n  patchy suspend all --reason \"upgrading patchy to 0.17\"",
	action.VerbResume:  "\n  patchy resume all",
}

// isPipelineNoun reports whether a suspend or resume names patchy as a
// whole: the `all` pseudo-noun, or the pipeline kind itself.
func isPipelineNoun(verb, noun string) bool {
	if verb != action.VerbSuspend && verb != action.VerbResume {
		return false
	}
	if resource.IsAll(noun) {
		return true
	}
	kind, err := resource.Lookup(noun)
	return err == nil && kind.Singular == "pipeline"
}

// runPipelineAction suspends or resumes patchy as a whole in the namespace.
func runPipelineAction(ctx context.Context, opts *Options, f *actionFlags, verb string, names []string) error {
	if f.selector != "" {
		return errUsage(fmt.Errorf("-l selects findings; %s all takes none", verb))
	}
	for _, n := range names {
		if n != v1alpha1.PipelineName {
			return errUsage(fmt.Errorf("%s all acts on the namespace as a whole and takes no names", verb))
		}
	}
	env, err := opts.Connect()
	if err != nil {
		return err
	}
	if env.Namespace == "" {
		return errUsage(errors.New("actions need a single namespace; drop --all-namespaces or pass -n"))
	}
	allowed, err := opts.access(ctx, env, action.ResourcePipelines, verb)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%w: you may not %s patchy in namespace %s (the '%s' verb on pipelines)",
			errDenied, verb, env.Namespace, verb)
	}
	user := opts.identity(ctx, env)
	opts.debugf("acting as %s", user)

	p, changed, err := applyPipeline(ctx, opts, env, f, verb, user)
	if err != nil {
		return err
	}
	switch {
	case f.dryRun && changed:
		notef(opts.Out, "patchy in namespace %s would be %s\n", env.Namespace, past(verb))
	case changed:
		notef(opts.Out, "patchy in namespace %s %s\n", env.Namespace, past(verb))
	case verb == action.VerbSuspend && p != nil && p.Spec.Suspend != nil:
		s := p.Spec.Suspend
		notef(opts.Out, "patchy in namespace %s was already suspended by %s at %s\n",
			env.Namespace, s.By, s.At.UTC().Format("2006-01-02 15:04 MST"))
	default:
		notef(opts.Out, "patchy in namespace %s was already %s\n", env.Namespace, past(verb))
	}
	return nil
}

// applyPipeline writes the verb onto the namespace's Pipeline under conflict
// retry, creating it on the first suspend.
func applyPipeline(ctx context.Context, opts *Options, env *kubecfg.Env, f *actionFlags, verb, user string,
) (*v1alpha1.Pipeline, bool, error) {
	var (
		p       *v1alpha1.Pipeline
		changed bool
	)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		callCtx, cancel := opts.Timeout(ctx)
		defer cancel()
		p = &v1alpha1.Pipeline{}
		key := types.NamespacedName{Namespace: env.Namespace, Name: v1alpha1.PipelineName}
		err := env.Client.Get(callCtx, key, p)
		create := kerrors.IsNotFound(err)
		switch {
		case create:
			p = &v1alpha1.Pipeline{Name: key.Name, Namespace: key.Namespace}
		case err != nil:
			return err
		}
		if changed, err = action.ApplyPipeline(p, verb, user, f.reason, now()); err != nil || !changed || f.dryRun {
			return err
		}
		if create {
			err = env.Client.Create(callCtx, p)
			if kerrors.IsAlreadyExists(err) {
				return kerrors.NewConflict(v1alpha1.GroupVersion.WithResource("pipelines").GroupResource(), key.Name, err)
			}
			return err
		}
		return env.Client.Update(callCtx, p)
	})
	return p, changed, err
}

// suspendedNote warns on stderr when patchy is suspended in the namespace,
// so a listing that shows nothing moving says why. Best effort: a caller who
// may not read pipelines, or a cluster without the kind, sees no note.
func suspendedNote(ctx context.Context, opts *Options, env *kubecfg.Env) {
	if env.Namespace == "" {
		return
	}
	callCtx, cancel := opts.Timeout(ctx)
	defer cancel()
	var p v1alpha1.Pipeline
	key := types.NamespacedName{Namespace: env.Namespace, Name: v1alpha1.PipelineName}
	if err := env.Client.Get(callCtx, key, &p); err != nil || p.Spec.Suspend == nil {
		return
	}
	s := p.Spec.Suspend
	msg := fmt.Sprintf("patchy is suspended in namespace %s by %s since %s", env.Namespace, s.By,
		s.At.UTC().Format("2006-01-02 15:04 MST"))
	if s.Reason != "" {
		msg += ": " + s.Reason
	}
	notef(opts.ErrOut, "%s (patchy resume all lifts it)\n", msg)
}
