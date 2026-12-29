// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/spf13/cobra"

	"github.com/bitwise-media-group/patchy/internal/mirror/helmchart"
	"github.com/bitwise-media-group/patchy/internal/mirror/imageref"
	"github.com/bitwise-media-group/patchy/internal/mirror/ocireg"
	"github.com/bitwise-media-group/patchy/internal/mirror/semverpick"
	"github.com/bitwise-media-group/patchy/internal/mirror/spec"
)

// newMirrorAddCmd scaffolds a new entry: detect what the URL points at,
// pin the newest stable version, and write the entry directory. The first
// upgrade vendors it; add itself never pulls the archive and never commits.
func newMirrorAddCmd(opts *Options, f *mirrorFlags) *cobra.Command {
	var (
		url        string
		entryType  string
		version    string
		constraint string
		lockstep   string
		tagPrefix  string
		strip      bool
	)
	cmd := &cobra.Command{
		Use:   "add [name]",
		Short: "Scaffold a new chart or artifact entry",
		Long: "Create the entry directory for a new mirrored chart or OCI artifact. The\n" +
			"command works out what --url points at (an https:// helm repository, an oci://\n" +
			"chart repository, or a bare artifact reference). It pins the newest stable\n" +
			"version, sets the constraint to stay within that major version, and writes a\n" +
			"starter manifest.yaml.\n\n" +
			"--tag-prefix is for tags with fixed text before the version, such as\n" +
			"distroless-v1.40.2. Only tags that carry the prefix are considered, and\n" +
			"versions compare without it. --strip-tag-prefix publishes without the prefix.\n\n" +
			"The name defaults to the URL's last path segment. When the working directory\n" +
			"has no patchy config yet, add also writes a starter patchy.yaml with\n" +
			"commented defaults (registries, signing, scan, mirror and a build example).\n" +
			"Nothing is vendored and nothing is committed. Review the new files, then run\n" +
			"`patchy mirror upgrade <name>` to vendor and lock the entry.",
		Example: "  patchy mirror add --url oci://ghcr.io/open-telemetry/" +
			"opentelemetry-helm-charts/opentelemetry-collector\n" +
			"  patchy mirror add dex --url https://charts.dexidp.io\n" +
			"  patchy mirror add runner-bundle --url ghcr.io/example/bundle --type artifact\n" +
			"  patchy mirror add envoy --url docker.io/envoyproxy/envoy --tag-prefix distroless-",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if url == "" {
				return errUsage(errors.New("--url is required"))
			}
			if strip && tagPrefix == "" {
				return errUsage(errors.New("--strip-tag-prefix needs --tag-prefix"))
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			return runMirrorAdd(cmd.Context(), cmd, opts, f, addSpec{
				name: name, url: url, entryType: entryType,
				version: version, constraint: constraint, lockstep: lockstep,
				tagPrefix: tagPrefix, stripTagPrefix: strip,
			})
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&url, "url", "", "upstream location: https:// helm repo, oci:// chart repo, or artifact ref")
	fl.StringVar(&entryType, "type", "", "force the entry type: chart or artifact (default: detect)")
	fl.StringVar(&version, "version", "", "pin this version instead of the newest stable")
	fl.StringVar(&constraint, "constraint", "", "version constraint (default: stay within the pinned major)")
	fl.StringVar(&lockstep, "lockstep", "", "lockstep group this entry bumps with")
	fl.StringVar(&tagPrefix, "tag-prefix", "", "fixed text before the version in upstream tags (e.g. distroless-)")
	fl.BoolVar(&strip, "strip-tag-prefix", false, "publish without the tag prefix")
	_ = cmd.RegisterFlagCompletionFunc("tag-prefix", noFileCompletion)
	_ = cmd.RegisterFlagCompletionFunc("type", fixedCompletion([]string{"chart", "artifact"}))
	return cmd
}

// addSpec carries one add invocation.
type addSpec struct {
	name, url, entryType, version, constraint, lockstep, tagPrefix string

	stripTagPrefix bool
}

// runMirrorAdd detects, pins and scaffolds.
func runMirrorAdd(ctx context.Context, cmd *cobra.Command, opts *Options, f *mirrorFlags, a addSpec) error {
	root, created, err := mirrorRootOrInit(cmd, opts, f)
	if err != nil {
		return err
	}
	if created != "" {
		notef(opts.ErrOut, "patchy: created %s with commented defaults. Review it before publishing.\n", created)
	}

	kind, chartRepo, chartName, artifactRef, err := detectAddTarget(ctx, a)
	if err != nil {
		return err
	}
	if kind == spec.KindArtifact {
		// The manifest records the repository. Any tag in the URL is
		// dropped, because versions pin explicitly.
		ref, err := imageref.Parse(artifactRef)
		if err != nil {
			return err
		}
		artifactRef = ref.Repository
	}
	name := a.name
	if name == "" {
		if kind == spec.KindChart {
			name = chartName
		} else {
			name = artifactRef[strings.LastIndex(artifactRef, "/")+1:]
		}
	}

	version, constraint, err := resolveAddPin(ctx, opts, a, kind, chartRepo, chartName, artifactRef)
	if err != nil {
		return err
	}

	dir := filepath.Join(root, "charts", name)
	if kind == spec.KindArtifact {
		dir = filepath.Join(root, "artifacts", name)
	}
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("entry %s already exists at %s", name, dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var manifest []byte
	if kind == spec.KindChart {
		manifest = scaffoldChartManifest(name, chartRepo, chartName, version, constraint, a)
		if err := os.MkdirAll(filepath.Join(dir, "values"), 0o755); err != nil {
			return err
		}
		values := "# Values used to render the chart for review and image discovery.\n" +
			"# Keep this the closest thing to how the platform actually deploys it.\n{}\n"
		if err := os.WriteFile(filepath.Join(dir, "values", "discovery.yaml"), []byte(values), 0o644); err != nil {
			return err
		}
	} else {
		manifest = scaffoldArtifactManifest(name, artifactRef, version, constraint, a)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.yaml"), manifest, 0o644); err != nil {
		return err
	}
	notef(opts.ErrOut, "patchy: scaffolded %s (%s %s)\n", dir, strings.ToLower(kind), version)
	notef(opts.ErrOut, "patchy: review the manifest (verifyUpstream, discovery values), "+
		"then run: patchy mirror upgrade %s\n", name)
	_, _ = fmt.Fprintln(opts.Out, name)
	return nil
}

// resolveAddPin returns the tag to pin (--version, or the newest stable one)
// and the constraint to write beside it.
func resolveAddPin(ctx context.Context, opts *Options, a addSpec,
	kind, chartRepo, chartName, artifactRef string) (version, constraint string, err error) {
	version = a.version
	if version == "" {
		version, err = newestStable(ctx, kind, chartRepo, chartName, artifactRef, a.tagPrefix)
		if err != nil {
			return "", "", err
		}
		notef(opts.ErrOut, "patchy: pinning newest stable version %s\n", version)
	}
	release := version
	if a.tagPrefix != "" {
		// --version may name the full tag or the version alone.
		if !strings.HasPrefix(version, a.tagPrefix) {
			version = a.tagPrefix + version
		}
		if release, err = spec.ReleaseOf(version, a.tagPrefix); err != nil {
			return "", "", err
		}
	}
	if a.constraint != "" {
		return version, a.constraint, nil
	}
	constraint, err = stayInMajor(release)
	return version, constraint, err
}

// mirrorRootOrInit resolves the store root, first scaffolding patchy.yaml in
// the working directory when no layer of the patchy config lives there
// yet. A broken config returns an error: only a missing project config gets
// a scaffold. It returns the scaffolded path, empty when nothing was written.
func mirrorRootOrInit(cmd *cobra.Command, opts *Options, f *mirrorFlags) (string, string, error) {
	loaded, err := loadPatchyConfig()
	if err != nil {
		return "", "", err
	}
	created := ""
	if !loaded.HasProjectLayer() {
		created = filepath.Join(loaded.Workdir, "patchy.yaml")
		if err := os.WriteFile(created, scaffoldConfig(), 0o644); err != nil {
			return "", "", fmt.Errorf("no patchy config found and could not create one: %w", err)
		}
	}
	root, _, err := mirrorRoot(cmd, opts, f)
	if err != nil {
		return "", "", err
	}
	return root, created, nil
}

// detectAddTarget classifies the URL.
func detectAddTarget(ctx context.Context, a addSpec) (kind, chartRepo, chartName, artifactRef string, err error) {
	switch {
	case strings.HasPrefix(a.url, "https://"), strings.HasPrefix(a.url, "http://"):
		// A helm repository. The entry name doubles as the chart name.
		if a.entryType == "artifact" {
			return "", "", "", "", errUsage(errors.New(
				"an https:// URL is a helm repository; artifacts need a registry reference"))
		}
		if a.name == "" {
			return "", "", "", "", errUsage(errors.New("an https:// repo does not name the chart; pass the entry name argument"))
		}
		return spec.KindChart, a.url, a.name, "", nil
	case strings.HasPrefix(a.url, "oci://"):
		path := strings.TrimPrefix(a.url, "oci://")
		repo, last := splitLast(path)
		switch a.entryType {
		case "chart":
			return spec.KindChart, "oci://" + repo, last, "", nil
		case "artifact":
			return spec.KindArtifact, "", "", path, nil
		case "":
			isChart, err := ociPathIsChart(ctx, path, a.tagPrefix)
			if err != nil {
				return "", "", "", "", err
			}
			if isChart {
				return spec.KindChart, "oci://" + repo, last, "", nil
			}
			return spec.KindArtifact, "", "", path, nil
		default:
			return "", "", "", "", errUsage(fmt.Errorf("unknown --type %q (want chart or artifact)", a.entryType))
		}
	default:
		// A bare reference is an artifact.
		if a.entryType == "chart" {
			return "", "", "", "", errUsage(errors.New("a chart needs an oci:// or https:// URL"))
		}
		return spec.KindArtifact, "", "", a.url, nil
	}
}

// ociPathIsChart probes the newest release tag's config media type.
func ociPathIsChart(ctx context.Context, path, tagPrefix string) (bool, error) {
	reg := ocireg.New(nil)
	tags, err := reg.Tags(ctx, path)
	if err != nil {
		return false, fmt.Errorf("cannot detect what %s is (pass --type): %w", path, err)
	}
	releases := semverpick.Releases(semverpick.TrimPrefix(tags, tagPrefix))
	if len(releases) == 0 {
		return false, fmt.Errorf("%s has no release tags%s; pass --type and --version", path, withPrefix(tagPrefix))
	}
	mt, err := reg.ConfigMediaType(ctx, path+":"+tagPrefix+releases[0])
	if err != nil {
		return false, fmt.Errorf("cannot detect what %s is (pass --type): %w", path, err)
	}
	return mt == helmchart.ChartConfigMediaType, nil
}

// withPrefix qualifies a no-tags error when a tag prefix narrowed the search.
func withPrefix(tagPrefix string) string {
	if tagPrefix == "" {
		return ""
	}
	return fmt.Sprintf(" with the prefix %q", tagPrefix)
}

// newestStable resolves the target's newest release tag among those that
// carry tagPrefix.
func newestStable(ctx context.Context, kind, chartRepo, chartName, artifactRef, tagPrefix string) (string, error) {
	var candidates []string
	var err error
	switch {
	case kind == spec.KindChart && strings.HasPrefix(chartRepo, "oci://"):
		candidates, err = ocireg.New(nil).Tags(ctx, strings.TrimPrefix(chartRepo, "oci://")+"/"+chartName)
	case kind == spec.KindChart:
		p := &helmchart.Puller{Registry: ocireg.New(nil)}
		candidates, err = p.Versions(ctx, chartRepo, chartName)
	default:
		candidates, err = ocireg.New(nil).Tags(ctx, artifactRef)
	}
	if err != nil {
		return "", err
	}
	releases := semverpick.Releases(semverpick.TrimPrefix(candidates, tagPrefix))
	if len(releases) == 0 {
		return "", fmt.Errorf("no stable versions found%s; pass --version", withPrefix(tagPrefix))
	}
	return tagPrefix + releases[0], nil
}

// stayInMajor derives the default constraint from the pinned version.
func stayInMajor(version string) (string, error) {
	v, err := semver.NewVersion(version)
	if err != nil {
		return "", fmt.Errorf("parse version %q (pass --tag-prefix if the tag has text before its version): %w",
			version, err)
	}
	return fmt.Sprintf(">=%s <%d.0.0", strings.TrimPrefix(version, "v"), v.Major()+1), nil
}

// splitLast splits a path at its last segment.
func splitLast(path string) (parent, last string) {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return "", path
	}
	return path[:i], path[i+1:]
}
