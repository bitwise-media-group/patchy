// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package mirror

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitwise-media-group/patchy/internal/mirror/helmchart"
	"github.com/bitwise-media-group/patchy/internal/mirror/scan"
	"github.com/bitwise-media-group/patchy/internal/mirror/sign"
	"github.com/bitwise-media-group/patchy/internal/mirror/spec"
	"github.com/bitwise-media-group/patchy/internal/mirror/verify"
)

// keyPair generates a cosign keypair on disk for offline sign/verify,
// shelling out to the same binary sign and verify exec, so no private-key
// fixture is committed.
func keyPair(t *testing.T) (keyPath, pubPath string, password []byte) {
	t.Helper()
	if _, err := exec.LookPath("cosign"); err != nil {
		t.Skipf("cosign binary not on PATH (mise install): %v", err)
	}
	password = []byte("test-password")
	dir := t.TempDir()
	prefix := filepath.Join(dir, "cosign")
	// Write through --output-key-prefix rather than cmd.Dir: cosign is a lazy
	// mise tool, and its shim resolves the repo's config from the working
	// directory, so run from outside the repo it cannot find a cosign to install.
	cmd := exec.Command("cosign", "generate-key-pair", "--output-key-prefix", prefix)
	cmd.Env = append(cmd.Environ(), "COSIGN_PASSWORD="+string(password))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cosign generate-key-pair: %v (%s)", err, out)
	}
	return prefix + ".key", prefix + ".pub", password
}

// keyedEngine rebuilds the fixture's engine with key-based sign/verify
// hooks: the same real cosign code paths, minus the keyless trust
// services.
func keyedEngine(f *fixture, keyPath, pubPath string, password []byte) *Engine {
	f.t.Helper()
	global := f.global()
	eng := New(Config{
		Root:   f.root,
		Global: global,
		Now:    func() time.Time { return testNow },
		Verify: func(ctx context.Context, s verify.Subject) error {
			return verify.Verify(ctx, scan.ExecRunner{}, verify.Subject{
				Ref:               s.Ref,
				KeyRef:            pubPath,
				IgnoreTlog:        true,
				AllowHTTPRegistry: true,
				AttestationType:   s.AttestationType,
			})
		},
		NewSigner: func(*spec.Signing) (ArtifactSigner, error) {
			return sign.NewWithKeyFile(keyPath, password, scan.ExecRunner{}), nil
		},
	})
	f.eng = eng
	return eng
}

func TestEngineSync(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	keyPath, pubPath, password := keyPair(t)

	app := appCanonical
	f.pushImage(f.host+"/apps/app:1.0.0", testNow.AddDate(0, -1, 0))
	f.pushChart(f.host+"/upstream", "demo", "1.0.0", f.chartTgz("demo", "1.0.0", "1.0.0", app+":1.0.0"))
	f.chartManifest("demo", "")
	f.write("charts/demo/values/discovery.yaml", "{}\n")

	eng := keyedEngine(f, keyPath, pubPath, password)
	entry, err := eng.Entry("demo")
	if err != nil {
		t.Fatal(err)
	}
	// Converge the tree first (vendor/render/lock).
	if _, err := eng.Upgrade(ctx, entry, ""); err != nil {
		t.Fatalf("Upgrade: %v", err)
	}

	t.Run("dry run plans the work", func(t *testing.T) {
		res, err := eng.Sync(ctx, entry, SyncOptions{DryRun: true})
		if err != nil {
			t.Fatalf("Sync dry-run: %v", err)
		}
		if len(res.Records) != 2 {
			t.Fatalf("records = %+v", res.Records)
		}
		for _, r := range res.Records {
			if r.Action != ActionPushed {
				t.Errorf("dry-run action for %s = %s", r.Ref, r.Action)
			}
		}
		// Dry run must not have published anything.
		if _, exists, _ := f.eng.reg.Exists(ctx, f.host+"/mirror/charts/demo:1.0.0"); exists {
			t.Error("dry run pushed the chart")
		}
	})

	t.Run("first sync publishes and signs", func(t *testing.T) {
		res, err := eng.Sync(ctx, entry, SyncOptions{})
		if err != nil {
			t.Fatalf("Sync: %v", err)
		}
		assertFirstSync(ctx, t, f, res, pubPath)
	})

	t.Run("second sync is a clean skip", func(t *testing.T) {
		res, err := eng.Sync(ctx, entry, SyncOptions{})
		if err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if res.Records[0].Action != ActionSkippedTagExists || res.Records[0].Signed {
			t.Errorf("chart record = %+v", res.Records[0])
		}
		if res.Records[1].Action != ActionSkippedCurrent || res.Records[1].Signed {
			t.Errorf("image record = %+v", res.Records[1])
		}
	})

	t.Run("upstream mutation trips the wire", func(t *testing.T) {
		// Upstream re-releases 1.0.0 with different bytes.
		f.pushChart(f.host+"/upstream", "demo", "1.0.0",
			f.chartTgz("demo", "1.0.0", "mutated", app+":1.0.0"))
		_, err := eng.Sync(ctx, entry, SyncOptions{})
		if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
			t.Errorf("want tripwire error, got %v", err)
		}
	})
}

// TestEngineSyncGuarantees pins the two sync behaviors the first-publish
// path never reaches: the committed-vendor-tree tripwire (distinct from
// the upstream tgz digest check, it catches the committed copy being
// tampered with while upstream is unchanged) and the dry run staying
// read-only over an already-published tag.
func TestEngineSyncGuarantees(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	keyPath, pubPath, password := keyPair(t)

	app := appCanonical
	f.pushImage(f.host+"/apps/app:1.0.0", testNow.AddDate(0, -1, 0))
	f.pushChart(f.host+"/upstream", "demo", "1.0.0", f.chartTgz("demo", "1.0.0", "1.0.0", app+":1.0.0"))
	f.chartManifest("demo", "")
	f.write("charts/demo/values/discovery.yaml", "{}\n")

	eng := keyedEngine(f, keyPath, pubPath, password)
	entry, err := eng.Entry("demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Upgrade(ctx, entry, ""); err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	if _, err := eng.Sync(ctx, entry, SyncOptions{}); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	t.Run("dry run over a published tag stays read-only", func(t *testing.T) {
		res, err := eng.Sync(ctx, entry, SyncOptions{DryRun: true})
		if err != nil {
			t.Fatalf("Sync dry-run: %v", err)
		}
		for _, r := range res.Records {
			if r.Action == ActionPushed || r.Signed {
				t.Errorf("dry run after publish acted: %+v", r)
			}
		}
	})

	t.Run("tampered vendor tree trips the wire", func(t *testing.T) {
		// Upstream still serves the locked bytes; the committed vendor
		// copy (what the PR review approved) was edited.
		f.write("charts/demo/vendor/demo/values.yaml", "image: attacker.example.test/app:1.0.0\n")
		_, err := eng.Sync(ctx, entry, SyncOptions{})
		if err == nil || !strings.Contains(err.Error(), "vendor tree differs") {
			t.Errorf("want vendor tripwire error, got %v", err)
		}
	})
}

// fakeSigner records the refs it signed.
type fakeSigner struct{ signed []string }

func (s *fakeSigner) Sign(_ context.Context, ref string, _ bool) error {
	s.signed = append(s.signed, ref)
	return nil
}

// twoRegistryEngine rebuilds the fixture over mirror-a/mirror-b path
// prefixes of the same in-memory registry (b carrying a kms signing
// override) with fake sign/verify hooks: Verify always reports unsigned,
// so every converged ref gets a signer built for its registry's effective
// signing config.
func twoRegistryEngine(f *fixture) (*Engine, *[]*spec.Signing) {
	f.t.Helper()
	f.setRegistries(fmt.Sprintf(`  - name: a
    url: %[1]s/mirror-a
  - name: b
    url: %[1]s/mirror-b
    signing:
      provider: kms
      kms:
        key: awskms://alias/registry-override
`, f.host))
	global := f.global()
	var resolved []*spec.Signing
	signer := &fakeSigner{}
	eng := New(Config{
		Root:   f.root,
		Global: global,
		Now:    func() time.Time { return testNow },
		Verify: func(context.Context, verify.Subject) error {
			return errors.New("no mirror signature")
		},
		NewSigner: func(s *spec.Signing) (ArtifactSigner, error) {
			resolved = append(resolved, s)
			return signer, nil
		},
	})
	f.eng = eng
	return eng, &resolved
}

// TestEngineSyncPerRegistrySigning pins per-registry signing: a registry
// carrying its own signing block must have its pushes signed with that
// config, while the others use the global default, with one record per
// (artifact, registry).
func TestEngineSyncPerRegistrySigning(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.pushImage(f.host+"/bundles/bundle:1.0.0", testNow.AddDate(0, -1, 0))
	f.artifactManifest("example.test/bundles/bundle", "")
	eng, resolved := twoRegistryEngine(f)

	entry, err := eng.Entry("bundle")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Upgrade(ctx, entry, ""); err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	res, err := eng.Sync(ctx, entry, SyncOptions{})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(res.Records) != 2 || res.Records[0].Registry != "a" || res.Records[1].Registry != "b" {
		t.Fatalf("records = %+v", res.Records)
	}
	for _, rec := range res.Records {
		if rec.Action != ActionPushed || !rec.Signed {
			t.Errorf("record = %+v", rec)
		}
	}
	if len(*resolved) != 2 {
		t.Fatalf("NewSigner called %d time(s), want one per registry", len(*resolved))
	}
	if s := (*resolved)[0]; s.Provider != "keyless" {
		t.Errorf("registry a signer built with %+v, want the global keyless default", s)
	}
	if s := (*resolved)[1]; s.Provider != "kms" || s.KMS == nil || s.KMS.Key != "awskms://alias/registry-override" {
		t.Errorf("registry b signer built with %+v, want its own kms override", s)
	}
}

// TestEngineSyncRegistryFilter pins --registry: a filtered sync converges
// only the named registries and an unknown name is refused before any work.
func TestEngineSyncRegistryFilter(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.pushImage(f.host+"/bundles/bundle:1.0.0", testNow.AddDate(0, -1, 0))
	f.artifactManifest("example.test/bundles/bundle", "")
	eng, _ := twoRegistryEngine(f)

	entry, err := eng.Entry("bundle")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Upgrade(ctx, entry, ""); err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	if _, err := eng.Sync(ctx, entry, SyncOptions{Registries: []string{"nope"}}); err == nil ||
		!strings.Contains(err.Error(), `unknown registry "nope"`) {
		t.Errorf("unknown registry error = %v", err)
	}
	res, err := eng.Sync(ctx, entry, SyncOptions{Registries: []string{"b"}})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(res.Records) != 1 || res.Records[0].Registry != "b" ||
		!strings.HasPrefix(res.Records[0].Ref, f.host+"/mirror-b/") {
		t.Fatalf("records = %+v", res.Records)
	}
	// The excluded registry must be untouched.
	if _, exists, _ := eng.reg.Exists(ctx, f.host+"/mirror-a/artifacts/example.test/bundles/bundle:1.0.0"); exists {
		t.Error("filtered sync wrote to registry a")
	}
	if _, exists, _ := eng.reg.Exists(ctx, f.host+"/mirror-b/artifacts/example.test/bundles/bundle:1.0.0"); !exists {
		t.Error("filtered sync did not write to registry b")
	}
}

// TestEngineSyncTwoRegistryKeys is the real-cosign variant: two registries
// signed with two different keypairs, each self-verifying with its own key,
// and a second sync skipping per registry.
func TestEngineSyncTwoRegistryKeys(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	keyA, pubA, passA := keyPair(t)
	keyB, pubB, passB := keyPair(t)

	f.pushImage(f.host+"/bundles/bundle:1.0.0", testNow.AddDate(0, -1, 0))
	f.artifactManifest("example.test/bundles/bundle", "")
	f.setRegistries(fmt.Sprintf(`  - name: a
    url: %[1]s/mirror-a
  - name: b
    url: %[1]s/mirror-b
    signing:
      provider: kms
      kms:
        key: awskms://alias/registry-override
`, f.host))

	// Key selection follows the resolved signing config: the kms override
	// (registry b) signs and verifies with keypair B, the global default
	// with keypair A. A cross-signed ref must not verify.
	global := f.global()
	eng := New(Config{
		Root:   f.root,
		Global: global,
		Now:    func() time.Time { return testNow },
		Verify: func(ctx context.Context, s verify.Subject) error {
			pub := pubA
			if strings.Contains(s.Ref, "/mirror-b/") {
				pub = pubB
			}
			return verify.Verify(ctx, scan.ExecRunner{}, verify.Subject{
				Ref: s.Ref, KeyRef: pub, IgnoreTlog: true, AllowHTTPRegistry: true,
			})
		},
		NewSigner: func(s *spec.Signing) (ArtifactSigner, error) {
			if s.Provider == "kms" {
				return sign.NewWithKeyFile(keyB, passB, scan.ExecRunner{}), nil
			}
			return sign.NewWithKeyFile(keyA, passA, scan.ExecRunner{}), nil
		},
	})
	f.eng = eng
	entry, err := eng.Entry("bundle")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Upgrade(ctx, entry, ""); err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	res, err := eng.Sync(ctx, entry, SyncOptions{})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(res.Records) != 2 || !res.Records[0].Signed || !res.Records[1].Signed {
		t.Fatalf("records = %+v", res.Records)
	}
	// Each registry's copy verifies with its own key and no other.
	refA := repoOf(res.Records[0].Ref) + "@" + res.Records[0].Digest
	refB := repoOf(res.Records[1].Ref) + "@" + res.Records[1].Digest
	if err := verify.Verify(ctx, scan.ExecRunner{}, verify.Subject{
		Ref: refA, KeyRef: pubA, IgnoreTlog: true, AllowHTTPRegistry: true,
	}); err != nil {
		t.Errorf("registry a signature does not verify with key A: %v", err)
	}
	if err := verify.Verify(ctx, scan.ExecRunner{}, verify.Subject{
		Ref: refB, KeyRef: pubB, IgnoreTlog: true, AllowHTTPRegistry: true,
	}); err != nil {
		t.Errorf("registry b signature does not verify with key B: %v", err)
	}
	if err := verify.Verify(ctx, scan.ExecRunner{}, verify.Subject{
		Ref: refB, KeyRef: pubA, IgnoreTlog: true, AllowHTTPRegistry: true,
	}); err == nil {
		t.Error("registry b signature verifies with key A — the override did not bind")
	}

	// Second sync: both registries current and signed, one skip each.
	res, err = eng.Sync(ctx, entry, SyncOptions{})
	if err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	for _, rec := range res.Records {
		if rec.Action != ActionSkippedCurrent || rec.Signed {
			t.Errorf("second sync record = %+v", rec)
		}
	}
}

// assertFirstSync checks the records and the real signature a first sync
// produces.
func assertFirstSync(ctx context.Context, t *testing.T, f *fixture, res *SyncResult, pubPath string) {
	t.Helper()
	if len(res.Records) != 2 {
		t.Fatalf("records = %+v", res.Records)
	}
	chart, image := res.Records[0], res.Records[1]
	if chart.Action != ActionPushed || !chart.Signed || chart.Digest == "" {
		t.Errorf("chart record = %+v", chart)
	}
	if image.Action != ActionPushed || !image.Signed {
		t.Errorf("image record = %+v", image)
	}
	if !strings.HasPrefix(image.Ref, f.host+"/mirror/images/") {
		t.Errorf("image target = %s", image.Ref)
	}
	// The mirrored image must resolve to the locked digest, and its
	// signature must verify with the real verifier.
	got, err := f.eng.reg.Digest(ctx, image.Ref)
	if err != nil || got != image.Digest {
		t.Errorf("mirror digest = %s, %v", got, err)
	}
	err = verify.Verify(ctx, scan.ExecRunner{}, verify.Subject{
		Ref:               repoOf(image.Ref) + "@" + image.Digest,
		KeyRef:            pubPath,
		IgnoreTlog:        true,
		AllowHTTPRegistry: true,
	})
	if err != nil {
		t.Errorf("mirror signature does not verify: %v", err)
	}
}

func TestEngineVerifyUpstream(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	keyPath, pubPath, password := keyPair(t)

	app := appCanonical
	f.pushImage(f.host+"/apps/app:1.0.0", testNow.AddDate(0, -1, 0))
	f.pushChart(f.host+"/upstream", "demo", "1.0.0", f.chartTgz("demo", "1.0.0", "1.0.0", app+":1.0.0"))

	// The manifest declares key verification for the app image and a
	// documented gap for the chart.
	f.write("charts/demo/manifest.yaml", `apiVersion: mirror.patchy.bitwisemedia.uk/v1alpha1
kind: Chart
name: demo
chart:
  repo: oci://`+f.host+`/upstream
  name: demo
  version: "1.0.0"
  verifyUpstream:
    provider: none
discovery:
  valuesFiles: [values/discovery.yaml]
images:
  verifyUpstream:
    - match: "example.test/apps/*"
      provider: cosign-key
      key: `+pubPath+`
    - match: "**"
      provider: none
publish:
  chartRepo: charts/demo
`)
	f.write("charts/demo/values/discovery.yaml", "{}\n")
	eng := keyedEngine(f, keyPath, pubPath, password)

	entry, err := eng.Entry("demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Upgrade(ctx, entry, ""); err != nil {
		t.Fatalf("Upgrade: %v", err)
	}

	t.Run("unsigned upstream image fails", func(t *testing.T) {
		if _, err := eng.VerifyUpstream(ctx, entry); err == nil {
			t.Error("want verification failure for unsigned upstream image")
		}
	})

	t.Run("signed upstream image verifies", func(t *testing.T) {
		lock, err := spec.LoadImagesLock(entry.LockPath())
		if err != nil {
			t.Fatal(err)
		}
		signer := sign.NewWithKeyFile(keyPath, password, scan.ExecRunner{})
		// The signature lands where pulls actually happen (the rewrite
		// target), exactly where verification will look.
		if err := signer.Sign(ctx, f.host+"/apps/app@"+lock.Images[0].Digest, false); err != nil {
			t.Fatalf("sign upstream: %v", err)
		}
		report, err := eng.VerifyUpstream(ctx, entry)
		if err != nil {
			t.Fatalf("VerifyUpstream: %v", err)
		}
		if len(report.Verified) != 1 || len(report.Gaps) != 1 {
			t.Errorf("report = %+v", report)
		}
		if !strings.Contains(report.Gaps[0], "chart demo") {
			t.Errorf("gap = %q", report.Gaps[0])
		}
	})
}

// attestWithKey attaches a key-signed in-toto attestation of predicateType
// to ref through the real cosign CLI, with no trust services (the same
// empty signing config key-based Sign uses).
func attestWithKey(t *testing.T, ref, keyPath string, password []byte, predicateType string) {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "signing-config.json")
	predicate := filepath.Join(dir, "predicate.json")
	if err := os.WriteFile(cfg,
		[]byte(`{"mediaType":"application/vnd.dev.sigstore.signingconfig.v0.2+json"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(predicate, []byte(`{"builder":{"id":"https://ci.example.test"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("cosign", "attest", "--yes", "--signing-config="+cfg, "--key", keyPath,
		"--type="+predicateType, "--predicate="+predicate, "--allow-insecure-registry", ref)
	cmd.Env = append(cmd.Environ(), "COSIGN_PASSWORD="+string(password))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cosign attest: %v (%s)", err, out)
	}
}

// TestEngineVerifyUpstreamAttestation pins attestationType end to end
// through the real cosign CLI: the rule demands a signed attestation of
// exactly that predicate type. A plain image signature does not satisfy
// it, and neither does an attestation of another type.
func TestEngineVerifyUpstreamAttestation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	keyPath, pubPath, password := keyPair(t)

	app := appCanonical
	f.pushImage(f.host+"/apps/app:1.0.0", testNow.AddDate(0, -1, 0))
	f.pushChart(f.host+"/upstream", "demo", "1.0.0", f.chartTgz("demo", "1.0.0", "1.0.0", app+":1.0.0"))
	f.write("charts/demo/manifest.yaml", `apiVersion: mirror.patchy.bitwisemedia.uk/v1alpha1
kind: Chart
name: demo
chart:
  repo: oci://`+f.host+`/upstream
  name: demo
  version: "1.0.0"
  verifyUpstream:
    provider: none
discovery:
  valuesFiles: [values/discovery.yaml]
images:
  verifyUpstream:
    - match: "example.test/apps/*"
      provider: cosign-key
      key: `+pubPath+`
      attestationType: https://slsa.dev/provenance/v1
    - match: "**"
      provider: none
publish:
  chartRepo: charts/demo
`)
	f.write("charts/demo/values/discovery.yaml", "{}\n")
	eng := keyedEngine(f, keyPath, pubPath, password)

	entry, err := eng.Entry("demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Upgrade(ctx, entry, ""); err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	lock, err := spec.LoadImagesLock(entry.LockPath())
	if err != nil {
		t.Fatal(err)
	}
	ref := f.host + "/apps/app@" + lock.Images[0].Digest

	t.Run("a signature is not an attestation", func(t *testing.T) {
		signer := sign.NewWithKeyFile(keyPath, password, scan.ExecRunner{})
		if err := signer.Sign(ctx, ref, false); err != nil {
			t.Fatalf("sign upstream: %v", err)
		}
		_, err := eng.VerifyUpstream(ctx, entry)
		if err == nil || !strings.Contains(err.Error(), "upstream attestation verification failed") {
			t.Errorf("VerifyUpstream error = %v, want the attestation failure", err)
		}
	})

	t.Run("an attestation of another type fails", func(t *testing.T) {
		attestWithKey(t, ref, keyPath, password, "https://example.test/other/v1")
		if _, err := eng.VerifyUpstream(ctx, entry); err == nil {
			t.Error("want verification failure for a mismatched predicate type")
		}
	})

	t.Run("the declared attestation verifies", func(t *testing.T) {
		attestWithKey(t, ref, keyPath, password, "https://slsa.dev/provenance/v1")
		report, err := eng.VerifyUpstream(ctx, entry)
		if err != nil {
			t.Fatalf("VerifyUpstream: %v", err)
		}
		if len(report.Verified) != 1 || report.Verified[0] != app+":1.0.0" {
			t.Errorf("report = %+v", report)
		}
	})
}

// TestEngineChartVersionSpelling pins the pin/Chart.yaml agreement the
// mirror relies on: the chart is published tagged with the pin, and helm
// push rejects a tag that differs from the chart's own version. A pin of
// 1.0.0 over a chart versioned v1.0.0 (cert-manager's spelling) must fail
// regeneration, so validate and upgrade catch it before merge. Sync must
// also refuse it before pushing anything, for a tree committed past that
// gate.
func TestEngineChartVersionSpelling(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tgz := f.chartTgz("demo", "v1.0.0", "v1.0.0", appCanonical+":1.0.0")
	f.pushChart(f.host+"/upstream", "demo", "1.0.0", tgz)
	f.chartManifest("demo", "")
	f.write("charts/demo/values/discovery.yaml", "{}\n")
	eng := f.engine()
	entry, err := eng.Entry("demo")
	if err != nil {
		t.Fatal(err)
	}
	const want = `chart.version "1.0.0" does not match the chart's own version "v1.0.0"`

	t.Run("regeneration rejects the pin", func(t *testing.T) {
		_, err := eng.Regenerate(ctx, entry, t.TempDir(), false)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want spelling error, got %v", err)
		}
	})

	t.Run("sync refuses before pushing", func(t *testing.T) {
		// Commit the tree by hand, as if it had bypassed the gate.
		if err := helmchart.Extract(tgz, filepath.Join(entry.Dir, "vendor")); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(tgz)
		f.write("charts/demo/images.lock.yaml", fmt.Sprintf(
			"chart:\n  name: demo\n  version: 1.0.0\n  upstreamTgzSha256: %s\nimages: []\n",
			hex.EncodeToString(sum[:])))
		_, err := eng.Sync(ctx, entry, SyncOptions{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want spelling error, got %v", err)
		}
		if _, exists, _ := eng.reg.Exists(ctx, f.host+"/mirror/charts/demo:1.0.0"); exists {
			t.Error("sync pushed a chart helm push would reject")
		}
	})
}
