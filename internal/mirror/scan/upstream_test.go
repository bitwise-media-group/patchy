// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package scan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// firstPassJSON is grype's report on an Alpine image: the vendor nginx
// judged against Alpine's data (one Medium), and an Alpine-built musl.
const firstPassJSON = `{
  "distro": {"name": "alpine", "version": "3.21.3"},
  "matches": [
    {
      "vulnerability": {"id": "CVE-2025-0001", "severity": "Medium", "fix": {"versions": ["1.31.6-r0"]}},
      "artifact": {"name": "nginx", "version": "1.31.5-r1", "type": "apk",
        "locations": [{"path": "/lib/apk/db/installed"}]}
    },
    {
      "vulnerability": {"id": "CVE-2026-9000", "severity": "High", "fix": {"versions": ["1.2.5-r2"]}},
      "artifact": {"name": "musl", "version": "1.2.5-r1", "type": "apk",
        "locations": [{"path": "/lib/apk/db/installed"}]}
    }
  ]
}`

// upstreamPassJSON is grype's report on the vendor SBOM: nginx matched by
// CPE against upstream advisories.
const upstreamPassJSON = `{
  "distro": {"name": ""},
  "matches": [
    {
      "vulnerability": {"id": "CVE-2026-1001", "severity": "Critical", "fix": {"versions": ["1.31.9"]}},
      "relatedVulnerabilities": [{"id": "GHSA-ngnx-0001"}],
      "artifact": {"name": "nginx", "version": "1.31.5", "type": "UnknownPackage"}
    },
    {
      "vulnerability": {"id": "CVE-2026-1002", "severity": "High", "fix": {"versions": ["1.31.9"]}},
      "artifact": {"name": "nginx", "version": "1.31.5", "type": "UnknownPackage"}
    }
  ]
}`

// apkImage builds a one-layer image whose filesystem holds the apk
// database.
func apkImage(t *testing.T, db string) v1.Image {
	t.Helper()
	files := map[string][]byte{"etc/alpine-release": []byte("3.21.3\n")}
	if db != "" {
		files["lib/apk/db/installed"] = []byte(db)
	}
	img, err := crane.Image(files)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// pushImage pushes img to an in-memory registry and returns its reference.
func pushImage(t *testing.T, img v1.Image) string {
	t.Helper()
	s := httptest.NewServer(registry.New())
	t.Cleanup(s.Close)
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	ref := u.Host + "/apps/ui:1.0.0"
	if err := crane.Push(img, ref); err != nil {
		t.Fatal(err)
	}
	return ref
}

// saveImage writes img as a docker archive and returns its path.
func saveImage(t *testing.T, img v1.Image) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "image.tar")
	if err := crane.Save(img, "example.test/apps/ui:1.0.0", path); err != nil {
		t.Fatal(err)
	}
	return path
}

// checkSBOMCall asserts the second run's flags and the SBOM it names,
// while the file still exists.
func checkSBOMCall(t *testing.T, call int, args []string) {
	t.Helper()
	if call != 1 {
		return
	}
	if !slices.Contains(args, "--add-cpes-if-none") {
		t.Errorf("upstream args = %q, want --add-cpes-if-none", args)
	}
	src := args[len(args)-1]
	if !strings.HasPrefix(src, "sbom:") {
		t.Fatalf("upstream source = %q, want sbom:<file>", src)
	}
	b, err := os.ReadFile(strings.TrimPrefix(src, "sbom:"))
	if err != nil {
		t.Fatalf("read SBOM: %v", err)
	}
	var bom cycloneDX
	if err := json.Unmarshal(b, &bom); err != nil {
		t.Fatalf("parse SBOM: %v", err)
	}
	want := []cycloneDXComponent{{Type: "application", Name: "nginx", Version: "1.31.5", PURL: "pkg:generic/nginx@1.31.5"}}
	if bom.BOMFormat != "CycloneDX" || bom.SpecVersion != "1.5" || !reflect.DeepEqual(bom.Components, want) {
		t.Errorf("SBOM = %s, want the vendor nginx alone at its upstream version", b)
	}
}

func TestGrypeUpstreamPass(t *testing.T) {
	img := apkImage(t, installedDB)
	scanners := []struct {
		name string
		scan func(g *Grype) ([]Finding, error)
	}{
		{"image", func(g *Grype) ([]Finding, error) {
			return g.ScanImage(context.Background(), pushImage(t, img))
		}},
		{"archive", func(g *Grype) ([]Finding, error) {
			return g.ScanArchive(context.Background(), saveImage(t, img))
		}},
	}
	for _, s := range scanners {
		t.Run(s.name, func(t *testing.T) {
			runner := &scriptedRunner{t: t, inspect: checkSBOMCall, runs: []scriptedRun{
				{stdout: firstPassJSON}, {stdout: upstreamPassJSON},
			}}
			findings, err := s.scan(&Grype{Runner: runner, UpstreamMatch: true})
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if len(runner.calls) != 2 {
				t.Fatalf("calls = %q, want the first pass and the upstream pass", runner.calls)
			}
			got := map[string]Finding{}
			for _, f := range findings {
				got[f.ID] = f
			}
			if _, ok := got["CVE-2025-0001"]; ok {
				t.Error("the Alpine-judged nginx finding survived the upstream pass")
			}
			if f, ok := got["CVE-2026-9000"]; !ok || f.Package != "musl" || f.Installed != "1.2.5-r1" {
				t.Errorf("Alpine-built musl finding = %+v, want it kept as the first pass reported it", f)
			}
			want := Finding{
				ID: "CVE-2026-1001", Aliases: []string{"GHSA-ngnx-0001"}, Severity: "CRITICAL",
				Package: "nginx", Installed: "1.31.5-r1", FixedIn: []string{"1.31.9"}, Scanner: "grype",
				Locations: []string{"/lib/apk/db/installed"},
			}
			if !reflect.DeepEqual(got["CVE-2026-1001"], want) {
				t.Errorf("upstream finding =\n%+v\nwant\n%+v", got["CVE-2026-1001"], want)
			}
			if f := got["CVE-2026-1002"]; f.Severity != "HIGH" || f.Installed != "1.31.5-r1" {
				t.Errorf("second upstream finding = %+v", f)
			}
			if len(findings) != 3 {
				t.Errorf("findings = %+v, want musl's and nginx's two upstream ones", findings)
			}
		})
	}
}

func TestGrypeUpstreamPassSkipped(t *testing.T) {
	debian := strings.Replace(firstPassJSON, `"alpine"`, `"debian"`, 1)
	alpineOnly := "P:musl\nV:1.2.5-r1\nc:7f2b\nR:ld-musl-x86_64.so.1\n"
	tests := []struct {
		name          string
		db            string
		first         string
		upstreamMatch bool
	}{
		{"non-alpine distro", installedDB, debian, true},
		{"wolfi", installedDB, strings.Replace(firstPassJSON, `"alpine"`, `"wolfi"`, 1), true},
		{"upstreamMatch off", installedDB, firstPassJSON, false},
		{"no vendor packages", alpineOnly, firstPassJSON, true},
		{"no apk database", "", firstPassJSON, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref := pushImage(t, apkImage(t, tt.db))
			runner := &scriptedRunner{t: t, runs: []scriptedRun{{stdout: tt.first}}}
			findings, err := (&Grype{Runner: runner, UpstreamMatch: tt.upstreamMatch}).ScanImage(context.Background(), ref)
			if err != nil {
				t.Fatalf("ScanImage: %v", err)
			}
			if len(runner.calls) != 1 {
				t.Errorf("calls = %q, want the first pass alone", runner.calls)
			}
			if len(findings) != 2 || findings[0].ID != "CVE-2025-0001" {
				t.Errorf("findings = %+v, want the first pass unchanged", findings)
			}
		})
	}
}

func TestGrypeUpstreamPassFailsClosed(t *testing.T) {
	ref := pushImage(t, apkImage(t, installedDB))
	tests := []struct {
		name   string
		ref    string
		second scriptedRun
		calls  int
	}{
		{"second run fails", ref, scriptedRun{err: errors.New("grype: db update failed")}, 2},
		{"second run unparseable", ref, scriptedRun{stdout: "not json"}, 2},
		{"export fails", ref[:strings.LastIndex(ref, ":")] + ":missing", scriptedRun{}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &scriptedRunner{t: t, runs: []scriptedRun{{stdout: firstPassJSON}, tt.second}}
			findings, err := (&Grype{Runner: runner, UpstreamMatch: true}).ScanImage(context.Background(), tt.ref)
			if err == nil || !strings.Contains(err.Error(), "grype upstream pass for") {
				t.Errorf("ScanImage error = %v, want the upstream pass's failure", err)
			}
			if findings != nil {
				t.Errorf("findings = %+v, want none: the first pass alone is not authoritative", findings)
			}
			if len(runner.calls) != tt.calls {
				t.Errorf("calls = %d, want %d", len(runner.calls), tt.calls)
			}
		})
	}
}
