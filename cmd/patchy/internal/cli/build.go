// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/config"
	"github.com/bitwise-media-group/patchy/cmd/patchy/internal/printer"
	"github.com/bitwise-media-group/patchy/internal/build"
	"github.com/bitwise-media-group/patchy/internal/mirror/spec"
)

// buildKeys maps the build command's flags onto the build: config block.
var buildKeys = map[string]string{
	"parallel": "build.parallel",
}

// buildEngineHook adjusts the engine config before the engine is built. Tests
// use it to inject fakes (builder, scanners, signer). It is nil in production.
var buildEngineHook func(*build.Config)

// newBuildCmd builds, scans, publishes and signs first-party artifacts. Like
// mirror, it needs no cluster: the persistent kubeconfig flags are inert here.
func newBuildCmd(opts *Options) *cobra.Command {
	var (
		all              bool
		dryRun           bool
		updateAllowlists bool
		registries       []string
		tags             []string
		cacheFrom        []string
		cacheTo          []string
	)
	cmd := &cobra.Command{
		Use:   "build [name]...",
		Short: "Build, scan, publish and sign first-party images and Flux manifests",
		Long: "Build the artifacts listed in the patchy config's build: block. These are\n" +
			"Dockerfile images (build.images) and Flux manifest directories (build.manifests).\n" +
			"The command scans them before anything is pushed, publishes them to every\n" +
			"configured registry as <registry.url>/<repository>:<tag>, and signs them with\n" +
			"that registry's signing block (or the global one). It is the counterpart of\n" +
			"`patchy mirror` for code you write, and it shares the registries, signing and\n" +
			"scan blocks.\n\n" +
			"Images build with `docker buildx` into an OCI layout. Every platform image is\n" +
			"scanned (osv-scanner, grype, or both) under the entry's resolved scan policy and\n" +
			"its allowlist, security/allowlists/<name>.yaml. Any blocking finding the\n" +
			"allowlist does not accept fails the entry, and nothing is pushed. A lapsed\n" +
			"allowlist entry is reported and accepts nothing. Manifests directories are\n" +
			"staged (ignore patterns applied, symlinks refused), scanned by kubescape, and\n" +
			"published as-is as a Flux OCI artifact.\n\n" +
			"Tags come from ${ENV} templates: ${VAR}, ${VAR:-default}, ${VAR:offset:length}\n" +
			"and $$, plus the built-in ${PATCHY_TIMESTAMP}. That is UTC yyyymmddhhmmss, fixed\n" +
			"once per run. It comes from SOURCE_DATE_EPOCH when that is set, and a real\n" +
			"PATCHY_TIMESTAMP variable overrides it. Tags never move. A missing tag is pushed,\n" +
			"a tag already at the build's digest is skipped, and a tag at another digest is\n" +
			"left alone with a warning. With SOURCE_DATE_EPOCH set, rebuilding one commit\n" +
			"gives the same digest.\n\n" +
			"Entries build one at a time unless --parallel (PATCHY_BUILD_PARALLEL,\n" +
			"build.parallel) says otherwise; 0 builds every selected entry at once. Each\n" +
			"entry still runs its own build, scan, publish and sign, and fails on its own.\n" +
			"Narration interleaves (each line names its entry), and results print in the\n" +
			"order the entries were given. Without --all, a failure stops new entries from\n" +
			"starting, and the ones already running finish.\n\n" +
			"Image builds can import and export a buildx cache. build.cache {from, to} is\n" +
			"the default, an image's own cache block replaces it (cache: {} turns it off),\n" +
			"and --cache-from / --cache-to replace either list for the run (an empty value\n" +
			"turns that list off). The values are raw buildx cache specs, ${ENV}-expanded,\n" +
			"plus the built-in ${PATCHY_ENTRY}, the entry's name, so one spec gives every\n" +
			"image its own scope. Exporting needs a docker-container builder. Never put a\n" +
			"credential in a cache spec.\n\n" +
			"--dry-run builds and scans but never contacts a registry, so it is safe in PR CI\n" +
			"with no push credentials. It needs no registries configured: without any, it\n" +
			"reports each build's digest. --update-allowlists rebuilds and rescans each image\n" +
			"entry whose scan.allowlist.generate is true, and regenerates its allowlist. It\n" +
			"never pushes, signs, or fails on findings. Reviewers accept the risk when they\n" +
			"review the allowlist diff in the PR. Both import a configured cache but never\n" +
			"export one.\n\n" +
			"Needs docker with buildx (multi-platform builds need a docker-container\n" +
			"builder or the containerd image store), cosign (>= v3) for signing, and the\n" +
			"enabled scanners on PATH.\n\n" + configHelp,
		Example: "  patchy build --all --dry-run                      # PR CI: build and scan only\n" +
			"  patchy build --all -o markdown                    # publish, summary ready to paste\n" +
			"  patchy build controller --registry ghcr\n" +
			"  patchy build --all --tag 'v${VERSION}'            # replace the configured tags\n" +
			"  patchy build --all --update-allowlists            # regenerate security/allowlists/\n" +
			"  patchy build --all --parallel 4                   # four entries at once\n" +
			"  patchy build --all --cache-from 'type=gha,scope=${PATCHY_ENTRY}' \\\n" +
			"    --cache-to 'type=gha,scope=${PATCHY_ENTRY},mode=max'",
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: buildEntryCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			v, loaded, err := loadCLIConfig(cmd, buildKeys)
			if err != nil {
				return err
			}
			noteConfigSources(opts, loaded)
			parallel, err := buildParallel(v.Get("build.parallel"))
			if err != nil {
				return errUsage(err)
			}
			global, spec, err := resolveBuildConfig(loaded.File, dryRun || updateAllowlists)
			if err != nil {
				return err
			}
			if len(global.Registries) == 0 && dryRun {
				notef(opts.ErrOut, "patchy: no registries configured; reporting each build's digest only\n")
			}
			format, err := printer.ParseFormat(opts.Output)
			if err != nil {
				return errUsage(err)
			}
			cfg := build.Config{
				Workdir: loaded.Workdir,
				Global:  global,
				Spec:    spec,
				OnEvent: func(e build.Event) { renderEvent(opts, e.Kind, e.Entry, e.Message) },
			}
			if buildEngineHook != nil {
				buildEngineHook(&cfg)
			}
			eng, err := build.New(cfg)
			if err != nil {
				return err
			}
			if _, err := eng.SelectRegistries(registries); err != nil {
				return errUsage(err)
			}
			names, err := selectBuildEntries(eng, args, all)
			if err != nil {
				return err
			}
			if len(names) == 0 {
				// --all over an empty `build:` block. Nothing to do is a
				// success, so a shared task (`mise run build`) can run it in
				// a repo that only mirrors.
				notef(opts.ErrOut, "patchy: the patchy config has no build entries "+
					"(build.images, build.manifests); nothing to build\n")
			}
			run := build.Options{
				DryRun: dryRun, Registries: registries, Tags: tags,
				CacheFrom: cacheOverride(cmd, "cache-from", cacheFrom),
				CacheTo:   cacheOverride(cmd, "cache-to", cacheTo),
				Parallel:  parallel, KeepGoing: all,
			}
			if parallel != 1 && len(names) > 1 {
				at := len(names)
				if parallel > 0 && parallel < at {
					at = parallel
				}
				notef(opts.ErrOut, "patchy: building %d entries, %d at a time\n", len(names), at)
			}
			if updateAllowlists {
				return runUpdateAllowlists(cmd, opts, eng, names, run, format)
			}

			results, failed := eng.BuildEach(cmd.Context(), names, run)
			if err := renderBuildResults(opts, results, format); err != nil {
				return err
			}
			if failed > 0 {
				return fmt.Errorf("%d entr%s failed to build", failed, plural(failed, "y", "ies"))
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&all, "all", false,
		"build every configured entry, continuing past failures (none configured is a no-op)")
	fl.BoolVar(&dryRun, "dry-run", false, "build and scan, but never contact a registry")
	fl.BoolVar(&updateAllowlists, "update-allowlists", false,
		"rebuild, rescan and regenerate security/allowlists/<name>.yaml; never publishes")
	fl.StringSliceVar(&registries, "registry", nil,
		"restrict publishing to the named registries (repeatable or comma-separated; default all)")
	fl.StringSliceVar(&tags, "tag", nil,
		"replace the configured tag templates for this run (repeatable; still ${ENV}-expanded)")
	fl.Int("parallel", 1, "entries to build at once (0: every selected entry)")
	// StringArray, not StringSlice: a cache spec is itself comma-separated.
	fl.StringArrayVar(&cacheFrom, "cache-from", nil,
		"buildx cache import spec replacing the configured ones (repeatable; ${ENV} and ${PATCHY_ENTRY} "+
			"expanded; '' imports none)")
	fl.StringArrayVar(&cacheTo, "cache-to", nil,
		"buildx cache export spec replacing the configured ones (repeatable; ${ENV} and ${PATCHY_ENTRY} "+
			"expanded; '' exports none; dropped by --dry-run and --update-allowlists)")
	cmd.MarkFlagsMutuallyExclusive("dry-run", "update-allowlists")
	cmd.AddCommand(newBuildPromoteCmd(opts))
	_ = cmd.RegisterFlagCompletionFunc("registry", registryCompletion)
	_ = cmd.RegisterFlagCompletionFunc("tag", noFileCompletion)
	_ = cmd.RegisterFlagCompletionFunc("parallel", noFileCompletion)
	_ = cmd.RegisterFlagCompletionFunc("cache-from", noFileCompletion)
	_ = cmd.RegisterFlagCompletionFunc("cache-to", noFileCompletion)
	return cmd
}

// buildParallel parses the resolved parallelism (an int from the flag or a
// config file, a string from PATCHY_BUILD_PARALLEL) strictly: a typo must
// not quietly mean 0, every entry at once.
func buildParallel(raw any) (int, error) {
	const from = "--parallel, PATCHY_BUILD_PARALLEL or build.parallel"
	n, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(raw)))
	switch {
	case err != nil:
		return 0, fmt.Errorf("parallel %q is not a whole number (from %s)", raw, from)
	case n < 0:
		return 0, fmt.Errorf("parallel must be 0 (every entry at once) or more (got %d, from %s)", n, from)
	}
	return n, nil
}

// cacheOverride turns a cache flag into the engine's override: nil when the
// flag was not given (the config applies), else its non-empty values, so
// an empty --cache-to value turns exporting off.
func cacheOverride(cmd *cobra.Command, flag string, values []string) []string {
	if !cmd.Flags().Changed(flag) {
		return nil
	}
	out := []string{}
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

// selectBuildEntries resolves the entries a run covers: explicit names (in
// the order given) or every entry.
func selectBuildEntries(eng *build.Engine, names []string, all bool) ([]string, error) {
	switch {
	case all && len(names) > 0:
		return nil, errUsage(errors.New("--all cannot be combined with entry names"))
	case all:
		// Every entry, which may be none: the caller narrates an empty run.
		var out []string
		for _, e := range eng.Entries() {
			out = append(out, e.Name)
		}
		return out, nil
	case len(names) > 0:
		for _, n := range names {
			if _, err := eng.Entry(n); err != nil {
				return nil, errUsage(err)
			}
		}
		return names, nil
	default:
		return nil, errUsage(errors.New("name one or more build entries, or pass --all"))
	}
}

// resolveBuildConfig resolves the build config, demanding registries only
// when the run can publish. A plan (--dry-run) and an allowlist refresh
// (--update-allowlists) build and scan locally and never publish or sign, so
// they need no registries configured. CI and workstations can build, scan
// and regenerate allowlists with no registry URLs anywhere.
func resolveBuildConfig(f *config.File, local bool) (*spec.Config, *build.Spec, error) {
	if local {
		return f.BuildPlanConfig()
	}
	return f.BuildConfig()
}

// runUpdateAllowlists regenerates each selected entry's allowlist.
func runUpdateAllowlists(cmd *cobra.Command, opts *Options, eng *build.Engine, names []string, run build.Options,
	format printer.Format) error {
	results, failed := eng.UpdateAllowlists(cmd.Context(), names, run)
	if err := renderAllowlistResults(opts, results, format); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("%d allowlist update%s failed", failed, plural(failed, "", "s"))
	}
	return nil
}

// buildEntryCompletion completes entry names from the loaded config.
func buildEntryCompletion(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	loaded, err := loadPatchyConfig()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var names []string
	for _, e := range loaded.File.Build.Entries() {
		names = append(names, e.Name)
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

// renderBuildResults writes the publish outcome to stdout.
func renderBuildResults(opts *Options, results []build.Result, format printer.Format) error {
	switch format {
	case printer.FormatJSON:
		return mirrorJSON(opts, results)
	case printer.FormatMarkdown:
		return renderBuildMarkdown(opts, results)
	}
	var rows [][]string
	for _, r := range results {
		if r.Err != "" {
			rows = append(rows, []string{r.Name, "", "", "failed: " + r.Err, ""})
			continue
		}
		if len(r.Records) == 0 && r.Digest != "" {
			// A dry run with no registries configured: the build itself.
			rows = append(rows, []string{r.Name, "", r.Digest, "built", ""})
			continue
		}
		for _, rec := range r.Records {
			signed := ""
			if rec.Signed {
				signed = "signed"
			}
			rows = append(rows, []string{r.Name, rec.Registry, rec.Ref, rec.Action, signed})
		}
	}
	return mirrorTable(opts, []string{"ENTRY", "REGISTRY", "REF", "ACTION", "SIGNED"}, rows)
}

// renderBuildMarkdown writes the outcome as a publish summary: one section
// per entry with its digest, scan line and one bullet per (registry, tag).
func renderBuildMarkdown(opts *Options, results []build.Result) error {
	md := &markdownBuilder{}
	for _, r := range results {
		md.Section(r.Name)
		if r.Digest != "" {
			md.Linef("`%s` %s", r.Kind, r.Digest)
			md.Linef("")
		}
		if line := scanSummary(r.Scan); line != "" {
			md.Linef("%s", line)
			md.Linef("")
		}
		if r.Err != "" {
			md.Linef("**error:** %s", r.Err)
			if r.Scan != nil && len(r.Scan.Blocking) > 0 {
				items := make([]string, 0, len(r.Scan.Blocking))
				for _, f := range r.Scan.Blocking {
					items = append(items, fmt.Sprintf("%s %s %s %s (fixed in %s)",
						f.ID, f.Severity, f.Package, f.Installed, strings.Join(f.FixedIn, ", ")))
				}
				md.Linef("")
				md.Fenced("Blocking findings:", items)
			}
			continue
		}
		for _, rec := range r.Records {
			line := fmt.Sprintf("- `%s` [%s] %s", rec.Action, rec.Registry, rec.Ref)
			if rec.Signed {
				line += " (signed)"
			}
			md.Linef("%s", line)
		}
	}
	_, err := fmt.Fprint(opts.Out, md.String())
	return err
}

// scanSummary renders one result's scan report as a sentence.
func scanSummary(s *build.ScanReport) string {
	switch {
	case s == nil:
		return ""
	case s.Skipped != "":
		return "Scan: " + s.Skipped + "."
	case s.ConfigScan != "":
		return "Configuration scan: " + s.ConfigScan + "."
	case len(s.Scanned) == 0:
		return ""
	}
	line := fmt.Sprintf("Scanned %s: %d blocking, %d accepted by the allowlist.",
		strings.Join(s.Scanned, ", "), len(s.Blocking), s.Suppressed)
	if len(s.Expired) > 0 {
		line += " Lapsed allowlist entries: " + strings.Join(s.Expired, ", ") + "."
	}
	return line
}

// renderAllowlistResults writes the --update-allowlists outcome.
func renderAllowlistResults(opts *Options, results []build.AllowlistResult, format printer.Format) error {
	switch format {
	case printer.FormatJSON:
		return mirrorJSON(opts, results)
	case printer.FormatMarkdown:
		md := &markdownBuilder{}
		for _, r := range results {
			md.Section(r.Name)
			md.Linef("- %s", allowlistStatus(r))
		}
		_, err := fmt.Fprint(opts.Out, md.String())
		return err
	}
	var rows [][]string
	for _, r := range results {
		rows = append(rows, []string{r.Name, r.Path, allowlistStatus(r)})
	}
	return mirrorTable(opts, []string{"ENTRY", "ALLOWLIST", "RESULT"}, rows)
}

// allowlistStatus summarizes one regeneration.
func allowlistStatus(r build.AllowlistResult) string {
	switch {
	case r.Err != "":
		return "failed: " + r.Err
	case !r.Generated:
		return "skipped: " + r.Note
	}
	return strconv.Itoa(r.Kept) + " kept, " + strconv.Itoa(len(r.Renewed)) + " renewed, " +
		strconv.Itoa(r.Added) + " new, " + strconv.Itoa(len(r.Dropped)) + " dropped"
}
