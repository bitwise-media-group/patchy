// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package scan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/bitwise-media-group/patchy/internal/mirror/ocireg"
)

// Grype shells out to grype, for stores that want its vulnerability
// database alongside (or instead of) the built-in scanner. The binary
// must be on PATH when the scanner is enabled.
type Grype struct {
	// Registry pulls the image for the upstream pass (nil: ambient
	// keychain).
	Registry *ocireg.Client
	// Runner executes the binary (nil: the real PATH).
	Runner ToolRunner
	// UpstreamMatch runs the upstream pass on Alpine images: the apk
	// packages Alpine did not build are rescanned as upstream software,
	// and their findings replace the Alpine-judged ones (see upstream).
	UpstreamMatch bool
}

// Name implements ImageScanner and ArchiveScanner.
func (*Grype) Name() string { return "grype" }

// grypeOutput is the subset of grype's JSON report the mirror reads.
type grypeOutput struct {
	Matches []grypeMatch `json:"matches"`
	// Distro is the distribution grype detected in the image; its name is
	// empty for an SBOM or an image without one.
	Distro struct {
		Name string `json:"name"`
	} `json:"distro"`
}

// grypeMatch is one vulnerability matched against one package.
type grypeMatch struct {
	Vulnerability struct {
		ID       string `json:"id"`
		Severity string `json:"severity"`
		Fix      struct {
			Versions []string `json:"versions"`
		} `json:"fix"`
	} `json:"vulnerability"`
	RelatedVulnerabilities []struct {
		ID string `json:"id"`
	} `json:"relatedVulnerabilities"`
	Artifact struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		// Type is the package type grype catalogued (apk, binary,
		// go-module, ...).
		Type      string `json:"type"`
		Locations []struct {
			Path string `json:"path"`
		} `json:"locations"`
	} `json:"artifact"`
}

// ScanImage implements ImageScanner: grype -o json over the registry
// reference. The engine owns the severity gate, so grype never gates here;
// only its JSON report is used.
func (g *Grype) ScanImage(ctx context.Context, ref string) ([]Finding, error) {
	export := func(w io.Writer) error {
		reg := g.Registry
		if reg == nil {
			reg = ocireg.New(nil)
		}
		return reg.Export(ctx, ref, w)
	}
	return g.scan(ctx, "registry:"+ref, ref, export)
}

// ScanArchive implements ArchiveScanner: grype -o json over a local docker
// archive.
func (g *Grype) ScanArchive(ctx context.Context, archive string) ([]Finding, error) {
	export := func(w io.Writer) error { return ocireg.ExportTarball(archive, w) }
	return g.scan(ctx, "docker-archive:"+archive, archive, export)
}

// scan runs grype over one source and, on an Alpine image with the
// upstream pass on, corrects the vendor apk packages' findings. export
// streams the image's flattened filesystem; only the upstream pass calls
// it.
func (g *Grype) scan(ctx context.Context, source, label string, export func(io.Writer) error) ([]Finding, error) {
	runner := g.Runner
	if runner == nil {
		runner = ExecRunner{}
	}
	if !runner.Look("grype") {
		return nil, fmt.Errorf("grype is enabled but not on PATH")
	}
	out, err := runGrype(ctx, runner, label, source)
	if err != nil {
		return nil, err
	}
	// grype's own distro detection gates the pass, so an image that is not
	// Alpine (Wolfi included, which reports wolfi) costs no extra pull.
	if !g.UpstreamMatch || out.Distro.Name != "alpine" {
		return findingsOf(out), nil
	}
	findings, err := upstream(ctx, runner, export, out)
	if err != nil {
		// Fail closed: the first pass alone is the report this pass exists
		// to correct, so it is never reported as complete.
		return nil, fmt.Errorf("grype upstream pass for %s: %w", label, err)
	}
	return findings, nil
}

// runGrype runs grype -o json over source (with any extra flags before
// it) and parses the report.
func runGrype(ctx context.Context, runner ToolRunner, label, source string,
	flags ...string,
) (grypeOutput, error) {
	args := append([]string{"--quiet"}, flags...)
	args = append(args, "-o", "json", source)
	var out grypeOutput
	stdout, err := runner.Run(ctx, "grype", args, nil)
	if err != nil && len(stdout) == 0 {
		return out, fmt.Errorf("grype scan of %s: %w", label, err)
	}
	if err := json.Unmarshal(stdout, &out); err != nil {
		return out, fmt.Errorf("parse grype output for %s: %w", label, err)
	}
	return out, nil
}

// findingsOf flattens a grype report to the neutral shape.
func findingsOf(out grypeOutput) []Finding {
	findings := make([]Finding, 0, len(out.Matches))
	for _, m := range out.Matches {
		findings = append(findings, findingOf(m))
	}
	return findings
}

// findingOf converts one match.
func findingOf(m grypeMatch) Finding {
	f := Finding{
		ID:        m.Vulnerability.ID,
		Severity:  NormalizeSeverity(m.Vulnerability.Severity),
		Package:   m.Artifact.Name,
		Installed: m.Artifact.Version,
		FixedIn:   append([]string(nil), m.Vulnerability.Fix.Versions...),
		Scanner:   "grype",
	}
	for _, loc := range m.Artifact.Locations {
		f.Locations = append(f.Locations, loc.Path)
	}
	f.Locations = sortedUnique(f.Locations)
	for _, rel := range m.RelatedVulnerabilities {
		if rel.ID != "" && rel.ID != f.ID {
			f.Aliases = append(f.Aliases, rel.ID)
		}
	}
	return f
}
