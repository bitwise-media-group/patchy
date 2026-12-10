// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/client-go/util/retry"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/kubecfg"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/resource"
	"github.com/bitwise-media-group/patchy/internal/action"
)

// cliNote records where an approval came from. It mirrors the status page's
// own note so the finding shows the approval's provenance.
const cliNote = "Approved from the patchy CLI."

// verbHelp is the one-line description of each action.
var verbHelp = map[string]string{
	action.VerbApprove:  "Approve a finding, releasing a hold or reviving a handed-off finding",
	action.VerbRetry:    "Retry a failed finding, or a forge request patchy stopped retrying",
	action.VerbRecheck:  "Look again for the repository of a finding handed off without one",
	action.VerbExpedite: "Expedite a finding past the accumulation window and the queue",
	action.VerbSuspend:  "Suspend a finding, pausing its progress through the pipeline",
	action.VerbResume:   "Resume a suspended finding",
}

// actionFlags are the options every action verb accepts.
type actionFlags struct {
	note     string
	selector string
	dryRun   bool
	yes      bool
	// noteSet records an explicit --note. Approving a backfill request uses it
	// as the decision's reason, which has no default.
	noteSet bool
	// repository is the repository a recheck names (recheck only).
	repository string
	// repo is repository, parsed.
	repo *v1alpha1.FindingRepository
	// reason is the note a suspension of patchy as a whole carries
	// (suspend all only).
	reason string
}

// newActionCmds builds one command per action verb. They differ only in the
// verb they carry, so they are generated rather than written five times.
func newActionCmds(opts *Options) []*cobra.Command {
	cmds := make([]*cobra.Command, 0, len(action.ActionVerbs))
	for _, verb := range action.ActionVerbs {
		cmds = append(cmds, newActionCmd(opts, verb))
	}
	return cmds
}

func newActionCmd(opts *Options, verb string) *cobra.Command {
	f := &actionFlags{}
	cmd := &cobra.Command{
		Use:   fmt.Sprintf("%s finding <name...>", verb),
		Short: verbHelp[verb],
		Long: verbHelp[verb] + ".\n\n" +
			"The action writes only to the finding's spec. A controller sees the change and\n" +
			"moves the phase. Repeating an action that has already taken effect does nothing,\n" +
			"so it is safe to re-run.\n\n" +
			"Your RBAC decides whether the write is allowed. The CLI checks the '" + verb + "'\n" +
			"verb before writing, and the cluster's admission policy enforces it for every\n" +
			"client.",
		Example: fmt.Sprintf("  patchy %s finding my-finding\n"+
			"  patchy %s finding -l patchy.bitwisemedia.uk/severity=critical\n"+
			"  patchy %s finding my-finding --dry-run", verb, verb, verb),
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: nounCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			f.noteSet = cmd.Flags().Changed("note")
			if isPipelineNoun(verb, args[0]) {
				return runPipelineAction(cmd.Context(), opts, f, verb, args[1:])
			}
			if f.reason != "" {
				return errUsage(errors.New("--reason applies to suspend all, not to findings"))
			}
			return runAction(cmd.Context(), opts, f, verb, args[0], args[1:])
		},
	}
	if verb == action.VerbApprove {
		// approve also decides backfill requests, which `deny` is the other
		// half of. The finding form stays the headline.
		cmd.Use = "approve (finding|backfillrequest) <name...>"
		cmd.Short = "Approve a finding, or a backfill request awaiting an operator"
		cmd.Long += "\n\n" +
			"approve also decides a backfill request filed with `patchy backfill --request`:\n" +
			"`patchy approve backfillrequest <name>` lets it run, and `patchy deny\n" +
			"backfillrequest <name>` refuses it. A decision is final, and only a request\n" +
			"waiting for an operator takes one. Deciding needs the 'backfill' verb on\n" +
			"integrations rather than 'approve' on findings. An explicit --note becomes the\n" +
			"decision's reason; -l is not supported for backfill requests."
		cmd.Example += "\n  patchy approve backfillrequest backfill-x7k2p\n" +
			"  patchy approve bfr backfill-x7k2p --note \"scoped to acme/shop, go ahead\""
	}

	if verb == action.VerbSuspend || verb == action.VerbResume {
		cmd.Use = verb + " (finding <name...>|all)"
		cmd.Long += "\n\n" + pipelineHelp[verb]
		cmd.Example += pipelineExample[verb]
	}

	if verb == action.VerbRecheck {
		cmd.Long += "\n\n" +
			"recheck applies to a finding handed off because no repository could be\n" +
			"identified, typically a cloud finding whose resource carries no ownership\n" +
			"labels. It runs the context enhancers again and, if a repository turns up,\n" +
			"sends the finding on to be investigated. If none does, the finding is handed\n" +
			"off again.\n\n" +
			"--repository names the repository yourself, as owner/name (on github.com) or\n" +
			"the repository's https URL. It is used instead of anything an enhancer finds,\n" +
			"and a Forge must cover it before the finding can be investigated."
		cmd.Example = "  patchy recheck finding my-finding\n" +
			"  patchy recheck finding my-finding --repository acme/infra\n" +
			"  patchy recheck finding my-finding --repository https://ghe.example.com/acme/infra"
	}

	fl := cmd.Flags()
	if verb == action.VerbApprove {
		fl.StringVar(&f.note, "note", cliNote, "note to record with the approval")
	}
	if verb == action.VerbRecheck {
		fl.StringVar(&f.repository, "repository", "",
			"the finding's repository, as owner/name or an https URL (one finding only)")
	}
	if verb == action.VerbSuspend {
		fl.StringVar(&f.reason, "reason", "",
			"why patchy is suspended, shown on every page of the status page (suspend all only)")
	}
	fl.StringVarP(&f.selector, "selector", "l", "", "act on every finding matching this label selector")
	fl.BoolVar(&f.dryRun, "dry-run", false, "report what would change without writing")
	fl.BoolVarP(&f.yes, "yes", "y", false, "do not prompt when acting on more than one finding")
	return cmd
}

func runAction(ctx context.Context, opts *Options, f *actionFlags, verb, noun string, names []string) error {
	kind, err := resource.Lookup(noun)
	if err != nil {
		return errUsage(err)
	}
	if kind.Singular == "backfillrequest" && verb == action.VerbApprove {
		return runApproveBackfill(ctx, opts, f, names)
	}
	if kind.Singular != "finding" {
		if verb == action.VerbApprove {
			return errUsage(fmt.Errorf("approve applies to findings and backfill requests, not %s", kind.Plural))
		}
		return errUsage(fmt.Errorf("%s applies to findings, not %s", verb, kind.Plural))
	}
	if len(names) == 0 && f.selector == "" {
		return errUsage(fmt.Errorf("name at least one finding, or select them with -l"))
	}
	if err := f.parseRepository(names); err != nil {
		return err
	}

	env, err := opts.Connect()
	if err != nil {
		return err
	}
	if env.Namespace == "" {
		return errUsage(errors.New("actions need a single namespace; drop --all-namespaces or pass -n"))
	}

	// Ask before writing. The admission policy enforces this, but a local
	// check turns "the server rejected your update" into a message that names
	// the missing verb.
	allowed, err := opts.access(ctx, env, "findings", verb)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%w: you may not %s findings in namespace %s",
			errDenied, verb, env.Namespace)
	}

	// spec.approval.by, spec.retry.by and spec.recheck.by are the audit trail, so they have to
	// name the real identity rather than whatever the caller typed.
	user := opts.identity(ctx, env)
	opts.debugf("acting as %s", user)

	targets, err := actionTargets(ctx, opts, env, f, names)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		notef(opts.ErrOut, "No findings matched.\n")
		return nil
	}
	if !f.yes && !f.dryRun && len(targets) > 1 {
		if err := confirm(opts, verb, targets); err != nil {
			return err
		}
	}

	return applyToAll(ctx, opts, env, f, verb, user, targets)
}

// parseRepository validates --repository into f.repo. One repository is
// almost never right for several findings, and a selector that matched more
// than expected would point every one of them at it, so it takes exactly one
// named finding.
func (f *actionFlags) parseRepository(names []string) error {
	if f.repository == "" {
		return nil
	}
	if f.selector != "" || len(names) != 1 {
		return errUsage(errors.New("--repository names one finding's repository; name exactly one finding"))
	}
	repo, err := action.ParseRepository(f.repository)
	if err != nil {
		return errUsage(err)
	}
	f.repo = repo
	return nil
}

// runApproveBackfill routes `approve backfillrequest` onto the decision path
// that `deny` shares, translating the finding-shaped flags. The approval note
// has a default meant for findings, so only an explicit --note becomes the
// decision's reason.
func runApproveBackfill(ctx context.Context, opts *Options, f *actionFlags, names []string) error {
	if f.selector != "" {
		return errUsage(errors.New("-l is not supported for backfill requests; name each one to approve"))
	}
	if f.yes {
		opts.debugf("--yes has no effect on backfill requests")
	}
	df := &decisionFlags{dryRun: f.dryRun}
	if f.noteSet {
		df.reason = f.note
	}
	return runDecision(ctx, opts, df, v1alpha1.BackfillApproved, names)
}

// actionTargets resolves the findings to act on, by name or by selector.
func actionTargets(ctx context.Context, opts *Options, env *kubecfg.Env,
	f *actionFlags, names []string,
) ([]string, error) {
	if len(names) > 0 {
		return names, nil
	}
	callCtx, cancel := opts.Timeout(ctx)
	defer cancel()

	var list v1alpha1.FindingList
	if err := env.Client.List(callCtx, &list, listOptions(env, f.selector)...); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, list.Items[i].Name)
	}
	return out, nil
}

// applyToAll runs the verb against every target, continuing past failures so
// one unavailable finding does not hide the rest. The worst outcome across the
// batch becomes the exit code.
func applyToAll(ctx context.Context, opts *Options, env *kubecfg.Env,
	f *actionFlags, verb, user string, targets []string,
) error {
	var failures []error
	for _, name := range targets {
		changed, err := applyOne(ctx, opts, env, f, verb, user, name)
		switch {
		case err != nil:
			notef(opts.ErrOut, "%s: %v\n", name, err)
			failures = append(failures, err)
		case f.dryRun && changed:
			notef(opts.Out, "%s would be %s\n", name, past(verb))
		case f.dryRun:
			notef(opts.Out, "%s is already %s; nothing to do\n", name, past(verb))
		case changed:
			notef(opts.Out, "%s %s\n", name, past(verb))
		default:
			notef(opts.Out, "%s was already %s\n", name, past(verb))
		}
	}
	if len(failures) > 0 {
		// Propagate one failure so exitCode can classify the run. Each
		// failure's detail is already on stderr.
		return fmt.Errorf("%d of %d findings failed: %w", len(failures), len(targets), failures[0])
	}
	return nil
}

// applyOne applies the verb to one finding under conflict retry. The gating is
// re-evaluated on every attempt because a re-Get may have changed the phase the
// decision rests on.
func applyOne(ctx context.Context, opts *Options, env *kubecfg.Env,
	f *actionFlags, verb, user, name string,
) (bool, error) {
	changed := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		callCtx, cancel := opts.Timeout(ctx)
		defer cancel()

		var fnd v1alpha1.Finding
		if err := env.Client.Get(callCtx, objectKey(env, name), &fnd); err != nil {
			return err
		}
		var err error
		if verb == action.VerbRecheck {
			changed, err = action.Recheck(&fnd, user, f.repo, now())
		} else {
			changed, err = action.Apply(&fnd, verb, user, f.note, now())
		}
		if err != nil {
			return fmt.Errorf("%w (phase %s)", err, fnd.Status.Phase)
		}
		if !changed || f.dryRun {
			return nil
		}
		return env.Client.Update(callCtx, &fnd)
	})
	return changed, err
}

// confirm asks before a bulk write. It names the count and the verb to catch
// a selector that matched more than expected.
func confirm(opts *Options, verb string, targets []string) error {
	notef(opts.ErrOut, "About to %s %d findings:\n", verb, len(targets))
	for _, t := range targets {
		notef(opts.ErrOut, "  %s\n", t)
	}
	notef(opts.ErrOut, "Continue? [y/N] ")

	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || !strings.EqualFold(strings.TrimSpace(line), "y") {
		return errors.New("cancelled")
	}
	return nil
}

// past renders a verb as its past participle, for result lines like
// "fnd-1 suspended".
func past(verb string) string {
	switch verb {
	case action.VerbRetry:
		return "retried"
	case action.VerbSuspend:
		return "suspended"
	case action.VerbRecheck:
		return "rechecked"
	default:
		// approve, resume and expedite all end in 'e'.
		return verb + "d"
	}
}
