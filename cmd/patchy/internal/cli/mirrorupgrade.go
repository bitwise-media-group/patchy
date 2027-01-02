// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/printer"
	"github.com/bitwise-media-group/patchy/internal/mirror"
	"github.com/bitwise-media-group/patchy/internal/mirror/spec"
)

// newMirrorUpgradeCmd is the update path: move pins forward and regenerate
// everything derived from them.
func newMirrorUpgradeCmd(opts *Options, f *mirrorFlags) *cobra.Command {
	var (
		all    bool
		group  string
		to     string
		check  bool
		pinned bool
	)
	cmd := &cobra.Command{
		Use:   "upgrade [name]...",
		Short: "Move pins to newer upstream versions and regenerate derived state",
		Long: "Move entries to their target versions. For each entry, upgrade finds the\n" +
			"newest upstream version that satisfies its constraint and writes the new pin.\n" +
			"It re-picks tracked image tags that are past their cooldown, re-vendors,\n" +
			"re-renders, and regenerates the digest locks. An entry that is already up to\n" +
			"date is left unchanged.\n\n" +
			"Entries in the same lockstep group move together. The group's target is the\n" +
			"lowest of the members' newest satisfying versions, so the bump waits until\n" +
			"upstream has published every member's tag.\n\n" +
			"An entry with a tagPrefix compares versions without it and considers only tags\n" +
			"that carry it. --to accepts the full tag or the version alone, so one --to\n" +
			"works for a group whose members use different prefixes.\n\n" +
			"--check reports the plan as data without changing the tree. It exits 0 with an\n" +
			"empty groups list when everything is current. patchy never commits: the\n" +
			"calling pipeline turns the changed tree into branches and PRs.\n\n" +
			"--pinned uses the pins already in the tree. It is for an external updater\n" +
			"(Renovate) that moved chart.version or a tracked tag itself. No target is\n" +
			"resolved and no tracked tag is re-picked, but every pin must satisfy its\n" +
			"versionConstraint and every lockstep member must share it.",
		Example: "  patchy mirror upgrade --check -o json\n" +
			"  patchy mirror upgrade --all\n" +
			"  patchy mirror upgrade --group flux --to 0.57.0\n" +
			"  patchy mirror upgrade --pinned kyverno\n" +
			"  patchy mirror upgrade opentelemetry-collector",
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: mirrorEntryCompletion(f),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, loaded, err := mirrorRoot(cmd, opts, f)
			if err != nil {
				return err
			}
			eng, err := mirrorEngine(opts, f, root, loaded)
			if err != nil {
				return err
			}
			entries, err := selectMirrorEntries(eng, args, all, group)
			if err != nil {
				return err
			}
			format, err := printer.ParseFormat(opts.Output)
			if err != nil {
				return errUsage(err)
			}

			if pinned && (to != "" || check) {
				return errUsage(fmt.Errorf("--pinned cannot be combined with --to or --check"))
			}
			if check {
				plan, err := eng.CheckUpdates(cmd.Context(), entries)
				if err != nil {
					return err
				}
				return renderUpdatePlan(opts, plan, format)
			}

			if to != "" && all {
				return errUsage(fmt.Errorf("--to needs named entries or a --group, not --all"))
			}
			upgrade := func(entry spec.Entry) (*mirror.UpgradeResult, error) {
				return eng.UpgradePinned(cmd.Context(), entry)
			}
			if !pinned {
				targets, err := upgradeTargets(cmd, eng, entries, to)
				if err != nil {
					return err
				}
				upgrade = func(entry spec.Entry) (*mirror.UpgradeResult, error) {
					return eng.Upgrade(cmd.Context(), entry, targets[entry.Name])
				}
			}
			results, failed := runUpgrades(opts.ErrOut, entries, all, upgrade)
			if err := renderUpgradeResults(opts, results, format); err != nil {
				return err
			}
			if failed > 0 {
				return fmt.Errorf("%d entr%s failed to upgrade", failed, plural(failed, "y", "ies"))
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&all, "all", false, "upgrade every entry in the store")
	fl.StringVar(&group, "group", "", "upgrade one lockstep group")
	fl.StringVar(&to, "to", "", "target version (default: newest satisfying the constraint)")
	fl.BoolVar(&check, "check", false, "report the update plan without touching the tree")
	fl.BoolVar(&pinned, "pinned", false, "use the pins already in the tree: check them, but pick no new versions")
	_ = cmd.RegisterFlagCompletionFunc("group", noFileCompletion)
	_ = cmd.RegisterFlagCompletionFunc("to", noFileCompletion)
	return cmd
}

// upgradeTargets resolves each selected entry's target version: --to for
// every entry when set, otherwise the lockstep-aware plan's group targets
// (entries with no planned work keep their current pin).
func upgradeTargets(cmd *cobra.Command, eng *mirror.Engine, entries []spec.Entry,
	to string) (map[string]string, error) {
	targets := map[string]string{}
	if to != "" {
		for _, e := range entries {
			targets[e.Name] = to
		}
		return targets, nil
	}
	plan, err := eng.CheckUpdates(cmd.Context(), entries)
	if err != nil {
		return nil, err
	}
	for _, g := range plan.Groups {
		for _, m := range g.Members {
			targets[m.Name] = m.Target
		}
	}
	return targets, nil
}

// runUpgrades converges every entry, attempting all of them under --all
// and collecting per-entry failures instead of stopping. Each failure's reason
// also goes to errOut as it happens.
func runUpgrades(errOut io.Writer, entries []spec.Entry, all bool,
	upgrade func(spec.Entry) (*mirror.UpgradeResult, error)) ([]mirror.UpgradeResult, int) {
	var results []mirror.UpgradeResult
	failed := 0
	for _, entry := range entries {
		res, err := upgrade(entry)
		if err != nil {
			failed++
			noteEntryFailure(errOut, entry.Name, err)
			results = append(results, mirror.UpgradeResult{
				Name: entry.Name, Kind: entry.Kind,
				From: entry.Version(), To: entry.Version(),
				Err: err.Error(),
			})
			if !all {
				return results, failed
			}
			continue
		}
		results = append(results, *res)
	}
	return results, failed
}

// renderUpdatePlan writes the --check plan to stdout.
func renderUpdatePlan(opts *Options, plan *mirror.UpdatePlan, format printer.Format) error {
	switch format {
	case printer.FormatJSON:
		return mirrorJSON(opts, plan)
	case printer.FormatMarkdown:
		return renderUpdatePlanMarkdown(opts, plan)
	}
	if len(plan.Groups) == 0 {
		notef(opts.ErrOut, "patchy: everything is current\n")
		return nil
	}
	var rows [][]string
	for _, g := range plan.Groups {
		for _, m := range g.Members {
			rows = append(rows, []string{g.Group, m.Name, m.Current, m.Target, trackedSummary(m.TrackedImages)})
		}
	}
	return mirrorTable(opts, []string{"GROUP", "ENTRY", "CURRENT", "TARGET", "TRACKED"}, rows)
}

// renderUpdatePlanMarkdown writes the plan as an update summary: one
// section per group, one bullet per member.
func renderUpdatePlanMarkdown(opts *Options, plan *mirror.UpdatePlan) error {
	md := &markdownBuilder{}
	if len(plan.Groups) == 0 {
		md.Linef("Everything is current.")
	}
	for _, g := range plan.Groups {
		md.Section(g.Group)
		for _, m := range g.Members {
			line := fmt.Sprintf("- `%s` %s -> %s", m.Name, m.Current, m.Target)
			if tracked := trackedSummary(m.TrackedImages); tracked != "" {
				line += " (" + tracked + ")"
			}
			md.Linef("%s", line)
		}
	}
	_, err := fmt.Fprint(opts.Out, md.String())
	return err
}

// trackedSummary joins a member's moving tracked-image picks.
func trackedSummary(picks []mirror.TrackPlan) string {
	summary := ""
	for _, tp := range picks {
		if !tp.Changed() {
			continue
		}
		if summary != "" {
			summary += ", "
		}
		summary += fmt.Sprintf("%s %s->%s", tp.Image, tp.Current, tp.Selected)
	}
	return summary
}

// renderUpgradeResults writes the apply results to stdout.
func renderUpgradeResults(opts *Options, results []mirror.UpgradeResult, format printer.Format) error {
	switch format {
	case printer.FormatJSON:
		return mirrorJSON(opts, results)
	case printer.FormatMarkdown:
		return renderUpgradeResultsMarkdown(opts, results)
	}
	var rows [][]string
	for _, r := range results {
		rows = append(rows, []string{r.Name, strings.ToLower(r.Kind), upgradeVersion(r), upgradeStatus(r)})
	}
	return mirrorTable(opts, []string{"ENTRY", "KIND", "VERSION", "RESULT"}, rows)
}

// renderUpgradeResultsMarkdown writes the apply results as a summary: one
// section per entry, ready for a job summary without post-processing.
func renderUpgradeResultsMarkdown(opts *Options, results []mirror.UpgradeResult) error {
	md := &markdownBuilder{}
	for _, r := range results {
		md.Section(r.Name)
		if r.Err != "" {
			md.Linef("**error:** %s", r.Err)
			continue
		}
		md.Linef("- `%s` %s", upgradeVersion(r), upgradeStatus(r))
	}
	_, err := fmt.Fprint(opts.Out, md.String())
	return err
}

// upgradeStatus summarizes one result for the human formats.
func upgradeStatus(r mirror.UpgradeResult) string {
	switch {
	case r.Err != "":
		return "failed: " + r.Err
	case len(r.Changed) > 0:
		return strconv.Itoa(len(r.Changed)) + " file(s) changed"
	}
	return "unchanged"
}

// upgradeVersion renders a result's pin movement.
func upgradeVersion(r mirror.UpgradeResult) string {
	if r.To != r.From {
		return r.From + " -> " + r.To
	}
	return r.From
}

// plural picks a suffix by count.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// mirrorEntryCompletion completes entry names from the store.
func mirrorEntryCompletion(
	f *mirrorFlags) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		root, _, err := mirrorRoot(cmd, &Options{Out: io.Discard, ErrOut: io.Discard}, f)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		entries, err := spec.Discover(root)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name)
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	}
}
