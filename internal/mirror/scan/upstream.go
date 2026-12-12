// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// errExportStopped closes the export pipe once the reader is done with it,
// so a writer still running sees an error instead of blocking.
var errExportStopped = errors.New("export stopped")

// upstream is grype's second pass over an Alpine image. Alpine's advisory
// data describes Alpine's own builds, so an apk package someone else
// built (nginx.org's nginx, say) is judged against fixed records that do
// not apply to it, and grype drops the binary cataloger's upstream match
// through its ownership overlap rule. The pass finds those packages (no
// aports commit in the apk database), rescans them as upstream software
// through a minimal CycloneDX SBOM with CPEs generated, and swaps their
// first-pass findings for the upstream ones. Every other finding is kept
// as the first pass reported it.
func upstream(ctx context.Context, runner ToolRunner, export func(io.Writer) error,
	first grypeOutput,
) ([]Finding, error) {
	db, dbPath, err := exportApkDB(export)
	if err != nil {
		return nil, err
	}
	vendor := map[string]apkPackage{}
	for _, p := range vendorPackages(parseApkInstalled(db)) {
		vendor[p.Name] = p
	}
	if len(vendor) == 0 {
		return findingsOf(first), nil
	}

	dir, err := os.MkdirTemp("", "patchy-mirror-grype-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sbom := filepath.Join(dir, "vendor-apk.cdx.json")
	if err := writeUpstreamSBOM(sbom, vendor); err != nil {
		return nil, err
	}
	second, err := runGrype(ctx, runner, "vendor apk packages", "sbom:"+sbom, "--add-cpes-if-none")
	if err != nil {
		return nil, err
	}

	var findings []Finding
	for _, m := range first.Matches {
		if p, ok := vendor[m.Artifact.Name]; ok && m.Artifact.Type == "apk" && m.Artifact.Version == p.Version {
			continue
		}
		findings = append(findings, findingOf(m))
	}
	for _, m := range second.Matches {
		f := findingOf(m)
		if p, ok := vendor[m.Artifact.Name]; ok {
			// Report it as the apk package the image ships, where the
			// first pass's apk findings point.
			f.Package = p.Name
			f.Installed = p.Version
			f.Locations = []string{dbPath}
		}
		findings = append(findings, f)
	}
	return findings, nil
}

// exportApkDB streams the image filesystem through a pipe (never wholly in
// memory or on disk) and returns its apk installed database and path.
func exportApkDB(export func(io.Writer) error) ([]byte, string, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := export(pw)
		_ = pw.CloseWithError(err)
		done <- err
	}()
	db, dbPath, readErr := readApkDB(pr)
	_ = pr.CloseWithError(errExportStopped)
	exportErr := <-done
	switch {
	case readErr != nil:
		return nil, "", readErr
	case exportErr != nil:
		return nil, "", exportErr
	}
	return db, dbPath, nil
}

// cycloneDX is the minimal CycloneDX 1.5 document the upstream pass hands
// grype: components with no distro and no apk purl, so grype matches them
// by generated CPEs against upstream advisories.
type cycloneDX struct {
	BOMFormat   string               `json:"bomFormat"`
	SpecVersion string               `json:"specVersion"`
	Version     int                  `json:"version"`
	Components  []cycloneDXComponent `json:"components"`
}

// cycloneDXComponent is one vendor package, at its upstream version.
type cycloneDXComponent struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Version string `json:"version"`
	PURL    string `json:"purl"`
}

// writeUpstreamSBOM writes the vendor packages as a CycloneDX SBOM at path,
// sorted by name so the file is deterministic.
func writeUpstreamSBOM(path string, vendor map[string]apkPackage) error {
	bom := cycloneDX{BOMFormat: "CycloneDX", SpecVersion: "1.5", Version: 1}
	for _, p := range vendor {
		v := upstreamVersion(p.Version)
		bom.Components = append(bom.Components, cycloneDXComponent{
			Type:    "application",
			Name:    p.Name,
			Version: v,
			PURL:    "pkg:generic/" + url.PathEscape(p.Name) + "@" + url.PathEscape(v),
		})
	}
	slices.SortFunc(bom.Components, func(a, b cycloneDXComponent) int { return strings.Compare(a.Name, b.Name) })
	b, err := json.MarshalIndent(bom, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return fmt.Errorf("write vendor SBOM: %w", err)
	}
	return nil
}
