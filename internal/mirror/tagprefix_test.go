// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package mirror

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bitwise-media-group/patchy/internal/mirror/spec"
)

// prefixedArtifact writes an artifact entry pinned at distroless-v1.40.2,
// whose upstream also tags other variants at higher versions.
func prefixedArtifact(t *testing.T, name, artifactFields, publish string) *fixture {
	t.Helper()
	f := newFixture(t)
	repo := f.host + "/envoyproxy/envoy"
	f.pushImage(repo+":distroless-v1.40.2", testNow.AddDate(0, 0, -40))
	f.pushImage(repo+":distroless-v1.40.3", testNow.AddDate(0, 0, -10))
	f.pushImage(repo+":distroless-v1.40.4", testNow.AddDate(0, 0, -1)) // inside the cooldown
	f.pushImage(repo+":v1.41.0", testNow.AddDate(0, 0, -10))
	f.pushImage(repo+":contrib-v1.42.0", testNow.AddDate(0, 0, -10))
	f.writePrefixedArtifact(name, "distroless-v1.40.2", artifactFields, publish)
	return f
}

func (f *fixture) writePrefixedArtifact(name, version, artifactFields, publish string) {
	f.write("artifacts/"+name+"/manifest.yaml", fmt.Sprintf(`apiVersion: mirror.patchy.bitwisemedia.uk/v1alpha1
kind: Artifact
name: %s
artifact:
  ref: example.test/envoyproxy/envoy
  version: %q
  versionConstraint: ">=1.40.2 <2.0.0"
%s%s`, name, version, artifactFields, publish))
}

func mustEntry(t *testing.T, eng *Engine, name string) spec.Entry {
	t.Helper()
	entry, err := eng.Entry(name)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

// TestArtifactTagPrefix drives issue #914 through check, upgrade, pinned
// upgrade and sync: the version is compared without the prefix, other
// variants never become the pick, and publishing keeps or strips the prefix.
func TestArtifactTagPrefix(t *testing.T) {
	const prefix = "  tagPrefix: distroless-\n"
	for _, tt := range []struct{ name, extra, publish, wantTag string }{
		{"kept, with a cooldown", prefix, "", "distroless-v1.40.3"},
		{"stripped, with a cooldown", prefix, "publish:\n  stripTagPrefix: true\n", "v1.40.3"},
		{"stripped, without a cooldown", prefix + "  cooldownDays: 0\n", "publish:\n  stripTagPrefix: true\n", "v1.40.4"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := prefixedArtifact(t, "envoy", tt.extra, tt.publish)
			keyPath, pubPath, password := keyPair(t)
			eng := keyedEngine(f, keyPath, pubPath, password)
			entry := mustEntry(t, eng, "envoy")
			if _, err := eng.UpgradePinned(ctx, entry); err != nil {
				t.Fatalf("UpgradePinned on the current pin: %v", err)
			}

			plan, err := eng.CheckUpdates(ctx, []spec.Entry{entry})
			if err != nil {
				t.Fatalf("CheckUpdates: %v", err)
			}
			release := "v" + strings.SplitN(tt.wantTag, "v", 2)[1]
			pin := "distroless-" + release
			if len(plan.Groups) != 1 || plan.Groups[0].Target != release || plan.Groups[0].Members[0].Target != pin {
				t.Fatalf("plan = %+v, want group target %s and member target %s", plan.Groups, release, pin)
			}

			// The CI recipe passes the group's target, which has no prefix.
			res, err := eng.Upgrade(ctx, entry, plan.Groups[0].Target)
			if err != nil {
				t.Fatalf("Upgrade: %v", err)
			}
			if res.To != pin {
				t.Errorf("upgraded to %s, want %s", res.To, pin)
			}
			entry = mustEntry(t, eng, "envoy")
			lock, err := spec.LoadArtifactLock(entry.LockPath())
			if err != nil {
				t.Fatal(err)
			}
			target := f.host + "/mirror/artifacts/example.test/envoyproxy/envoy:" + tt.wantTag
			if lock.Artifact.Version != pin || lock.Artifact.Targets["primary"] != target {
				t.Errorf("lock = %+v, want version %s at %s", lock.Artifact, pin, target)
			}

			if _, err := eng.Sync(ctx, entry, SyncOptions{}); err != nil {
				t.Fatalf("Sync: %v", err)
			}
			if got, err := eng.reg.Digest(ctx, target); err != nil || got != lock.Artifact.Digest {
				t.Errorf("published digest = %s, %v, want %s", got, err, lock.Artifact.Digest)
			}
			val, err := eng.Validate(ctx, entry, []string{StageRegen, StageLint})
			if err != nil || val.Failed() {
				t.Errorf("Validate = %+v, %v", val, err)
			}
		})
	}
}

func TestArtifactTagPrefixRejects(t *testing.T) {
	ctx := context.Background()
	t.Run("prefixed pin without tagPrefix", func(t *testing.T) {
		eng := prefixedArtifact(t, "envoy", "", "").engine()
		entry := mustEntry(t, eng, "envoy")
		if _, err := eng.UpgradePinned(ctx, entry); err == nil || !strings.Contains(err.Error(), "set tagPrefix") {
			t.Errorf("UpgradePinned error = %v, want the tagPrefix hint", err)
		}
		if _, err := eng.CheckUpdates(ctx, []spec.Entry{entry}); err == nil ||
			!strings.Contains(err.Error(), "set tagPrefix") {
			t.Errorf("CheckUpdates error = %v, want the tagPrefix hint", err)
		}
	})
	t.Run("target of another variant", func(t *testing.T) {
		f := prefixedArtifact(t, "envoy", "  tagPrefix: distroless-\n", "")
		eng := f.engine()
		before := f.read("artifacts/envoy/manifest.yaml")
		if _, err := eng.Upgrade(ctx, mustEntry(t, eng, "envoy"), "contrib-v1.42.0"); err == nil {
			t.Error("Upgrade accepted another variant's tag")
		}
		if f.read("artifacts/envoy/manifest.yaml") != before {
			t.Error("a refused target rewrote the manifest")
		}
	})
}

// TestLockstepAcrossTagPrefixes pins one group whose members spell the same
// version behind different prefixes.
func TestLockstepAcrossTagPrefixes(t *testing.T) {
	ctx := context.Background()
	f := prefixedArtifact(t, "envoy", "  tagPrefix: distroless-\n  cooldownDays: 0\n  lockstep: envoy\n", "")
	f.pushImage(f.host+"/envoyproxy/envoy:contrib-v1.40.2", testNow.AddDate(0, 0, -40))
	f.pushImage(f.host+"/envoyproxy/envoy:contrib-v1.40.3", testNow.AddDate(0, 0, -10))
	f.writePrefixedArtifact("contrib", "contrib-v1.40.2",
		"  tagPrefix: contrib-\n  cooldownDays: 0\n  lockstep: envoy\n", "")
	eng := f.engine()
	entries, err := eng.Entries()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := eng.ValidatePins(entry); err != nil {
			t.Errorf("ValidatePins(%s): %v", entry.Name, err)
		}
	}
	plan, err := eng.CheckUpdates(ctx, entries)
	if err != nil {
		t.Fatal(err)
	}
	// distroless reaches 1.40.4 and contrib 1.42.0: the group holds at the
	// lower one, each member behind its own prefix.
	if len(plan.Groups) != 1 || plan.Groups[0].Target != "v1.40.4" {
		t.Fatalf("plan = %+v, want one group at v1.40.4", plan.Groups)
	}
	targets := make([]string, 0, len(plan.Groups[0].Members))
	for _, m := range plan.Groups[0].Members {
		targets = append(targets, m.Target)
	}
	if want := []string{"contrib-v1.40.4", "distroless-v1.40.4"}; !slices.Equal(targets, want) {
		t.Errorf("member targets = %v, want %v", targets, want)
	}

	f.writePrefixedArtifact("contrib", "contrib-v1.40.3", "  tagPrefix: contrib-\n  lockstep: envoy\n", "")
	if err := eng.ValidatePins(mustEntry(t, eng, "envoy")); err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Errorf("error = %v, want the group reported as diverged", err)
	}
}

// TestChartTagPrefix covers a chart whose registry tag has text its own
// version lacks. helm push requires the tag to equal the chart version, so
// it publishes only with the prefix stripped.
func TestChartTagPrefix(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, publish string) (*fixture, *Engine) {
		f := newFixture(t)
		f.pushImage(f.host+"/apps/app:1.0.0", testNow.AddDate(0, -1, 0))
		for _, v := range []string{"1.0.0", "1.1.0"} {
			f.pushChart(f.host+"/upstream", "demo", "chart-"+v, f.chartTgz("demo", v, v, appCanonical+":1.0.0"))
		}
		f.pushChart(f.host+"/upstream", "demo", "1.9.0", f.chartTgz("demo", "1.9.0", "1.9.0", appCanonical+":1.0.0"))
		f.chartManifest("demo", "  tagPrefix: chart-\n")
		m := f.read("charts/demo/manifest.yaml")
		m = strings.Replace(m, `version: "1.0.0"`, `version: "chart-1.0.0"`, 1)
		f.write("charts/demo/manifest.yaml", m+publish)
		f.write("charts/demo/values/discovery.yaml", "{}\n")
		keyPath, pubPath, password := keyPair(t)
		return f, keyedEngine(f, keyPath, pubPath, password)
	}

	t.Run("stripped", func(t *testing.T) {
		f, eng := setup(t, "  stripTagPrefix: true\n")
		entry := mustEntry(t, eng, "demo")
		plan, err := eng.CheckUpdates(ctx, []spec.Entry{entry})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Groups) != 1 || plan.Groups[0].Members[0].Target != "chart-1.1.0" {
			t.Fatalf("plan = %+v, want chart-1.1.0", plan.Groups)
		}
		if _, err := eng.Upgrade(ctx, entry, plan.Groups[0].Members[0].Target); err != nil {
			t.Fatalf("Upgrade: %v", err)
		}
		if _, err := eng.Sync(ctx, mustEntry(t, eng, "demo"), SyncOptions{}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if _, err := eng.reg.Digest(ctx, f.host+"/mirror/charts/demo:1.1.0"); err != nil {
			t.Errorf("chart not published under its own version: %v", err)
		}
	})
	t.Run("kept", func(t *testing.T) {
		_, eng := setup(t, "")
		_, err := eng.Upgrade(ctx, mustEntry(t, eng, "demo"), "")
		if err == nil || !strings.Contains(err.Error(), "publish.stripTagPrefix") {
			t.Errorf("Upgrade error = %v, want the stripTagPrefix hint", err)
		}
	})
}

// prefixedImageChart writes a chart that renders one tracked image pinned
// at distroless-v1.40.2, plus the given images.extra reference.
func prefixedImageChart(t *testing.T, f *fixture, name, extra, rules string) {
	t.Helper()
	f.pushChart(f.host+"/upstream", name, "1.0.0", f.chartTgz(name, "1.0.0", "1.0.0", "example.test/x:0.0.0"))
	if extra != "" {
		extra = "  extra:\n    - image: " + extra + "\n      reason: test\n"
	}
	f.write("charts/"+name+"/manifest.yaml", fmt.Sprintf(`apiVersion: mirror.patchy.bitwisemedia.uk/v1alpha1
kind: Chart
name: %[1]s
chart:
  repo: oci://%[2]s/upstream
  name: %[1]s
  version: "1.0.0"
discovery:
  valuesFiles: [values/discovery.yaml]
images:
  track:
    - image: example.test/envoyproxy/envoy
      valuesPath: .image
  verifyUpstream:
    - match: "**"
      provider: none
%[3]s%[4]s`, name, f.host, extra, rules))
	f.write("charts/"+name+"/values/discovery.yaml", "image: example.test/envoyproxy/envoy:distroless-v1.40.2\n")
}

// tagPrefixRules is an images.tagPrefixes block for the envoy image.
func tagPrefixRules(strip bool) string {
	return fmt.Sprintf("  tagPrefixes:\n    - match: \"example.test/envoyproxy/*\"\n"+
		"      prefix: distroless-\n      strip: %t\n", strip)
}

// TestImageTagPrefix covers chart images: a tracked image is re-picked
// within its variant, and tracked and untracked images publish with or
// without the prefix.
func TestImageTagPrefix(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		strip bool
		want  []string
	}{
		{false, []string{"distroless-v1.40.2", "distroless-v1.40.3"}},
		{true, []string{"v1.40.2", "v1.40.3"}},
	} {
		t.Run(fmt.Sprintf("strip=%t", tt.strip), func(t *testing.T) {
			f := prefixedArtifact(t, "unused", "", "")
			prefixedImageChart(t, f, "demo", "example.test/envoyproxy/envoy:distroless-v1.40.2", tagPrefixRules(tt.strip))
			eng := f.engine()
			res, err := eng.Upgrade(ctx, mustEntry(t, eng, "demo"), "")
			if err != nil {
				t.Fatalf("Upgrade: %v", err)
			}
			if len(res.Tracked) != 1 || res.Tracked[0].Selected != "distroless-v1.40.3" {
				t.Errorf("tracked = %+v, want distroless-v1.40.3", res.Tracked)
			}
			entry := mustEntry(t, eng, "demo")
			lock, err := spec.LoadImagesLock(entry.LockPath())
			if err != nil {
				t.Fatal(err)
			}
			repo := f.host + "/mirror/images/example.test/envoyproxy/envoy:"
			got := make([]string, 0, len(lock.Images))
			for _, img := range lock.Images {
				got = append(got, strings.TrimPrefix(img.Targets["primary"], repo))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("published tags = %v, want %v", got, tt.want)
			}
			if err := eng.ValidatePins(entry); err != nil {
				t.Errorf("ValidatePins: %v", err)
			}
		})
	}

	t.Run("no rule", func(t *testing.T) {
		f := prefixedArtifact(t, "unused", "", "")
		prefixedImageChart(t, f, "demo", "", "")
		eng := f.engine()
		_, err := eng.Upgrade(ctx, mustEntry(t, eng, "demo"), "")
		if err == nil || !strings.Contains(err.Error(), "images.tagPrefixes") {
			t.Errorf("Upgrade error = %v, want the images.tagPrefixes hint", err)
		}
	})
}

// TestStrippedTagCollision pins the guard against two variants publishing
// to one mirror tag, within an entry and across entries.
func TestStrippedTagCollision(t *testing.T) {
	ctx := context.Background()
	plain := "example.test/envoyproxy/envoy:v1.40.3"

	t.Run("within an entry", func(t *testing.T) {
		f := prefixedArtifact(t, "unused", "", "")
		f.pushImage(f.host+"/envoyproxy/envoy:v1.40.3", testNow.AddDate(0, 0, -10))
		prefixedImageChart(t, f, "demo", plain, tagPrefixRules(true))
		eng := f.engine()
		_, err := eng.Upgrade(ctx, mustEntry(t, eng, "demo"), "")
		if err == nil || !strings.Contains(err.Error(), "would both publish to") {
			t.Errorf("Upgrade error = %v, want the collision", err)
		}
	})
	t.Run("across entries", func(t *testing.T) {
		f := prefixedArtifact(t, "envoy", "  tagPrefix: distroless-\n", "publish:\n  stripTagPrefix: true\n")
		f.pushImage(f.host+"/envoyproxy/envoy:v1.40.2", testNow.AddDate(0, 0, -10))
		f.writePrefixedArtifact("plain", "v1.40.2", "", "")
		eng := f.engine()
		for _, name := range []string{"envoy", "plain"} {
			if _, err := eng.UpgradePinned(ctx, mustEntry(t, eng, name)); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{"envoy", "plain"} {
			issues, err := eng.Lint(mustEntry(t, eng, name))
			if err != nil {
				t.Fatal(err)
			}
			if len(issues) != 1 || !strings.Contains(issues[0], "publishes to") {
				t.Errorf("%s: issues = %v, want the collision", name, issues)
			}
		}
	})
}

func TestLintTagPrefix(t *testing.T) {
	for _, tt := range []struct{ name, extra, publish, want string }{
		{"matches the pin", "  tagPrefix: distroless-\n", "", ""},
		{"does not match the pin", "  tagPrefix: slim-\n", "", "does not start with tagPrefix"},
		{"strip without a prefix", "", "publish:\n  stripTagPrefix: true\n", "needs a tagPrefix"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			eng := prefixedArtifact(t, "envoy", tt.extra, tt.publish).engine()
			issues, err := eng.Lint(mustEntry(t, eng, "envoy"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(issues, "; "); (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
				t.Errorf("issues = %q, want %q", got, tt.want)
			}
		})
	}

	var issues []string
	lintTagPrefixRules([]spec.TagPrefixRule{{Match: "**", Prefix: "a-"}, {Match: "*", Prefix: "a-"}, {}},
		func(format string, args ...any) { issues = append(issues, fmt.Sprintf(format, args...)) })
	if len(issues) != 3 {
		t.Errorf("rule issues = %v, want the \"*\" pattern, the missing match and the missing prefix", issues)
	}
}
