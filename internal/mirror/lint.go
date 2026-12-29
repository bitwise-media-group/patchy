// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package mirror

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/bitwise-media-group/patchy/internal/mirror/allowlist"
	"github.com/bitwise-media-group/patchy/internal/mirror/imageref"
	"github.com/bitwise-media-group/patchy/internal/mirror/spec"
	"github.com/bitwise-media-group/patchy/internal/mirror/yamledit"
)

// Lint checks one entry's manifest and allowlist against store policy.
// Schema-level validity (kinds, name/dir match, unknown fields) is already
// enforced at load time; lint covers the rules a well-formed file can
// still break.
func (e *Engine) Lint(entry spec.Entry) ([]string, error) {
	var issues []string
	fail := func(format string, args ...any) {
		issues = append(issues, fmt.Sprintf(format, args...))
	}

	if entry.Kind == spec.KindChart {
		e.lintChart(entry, fail)
	} else {
		e.lintArtifact(entry, fail)
	}
	lintTagPrefix(entry, fail)
	if err := e.lintTargetCollisions(entry, fail); err != nil {
		return nil, err
	}
	e.lintSourcePolicy(entry, fail)
	policy := e.lintScan(entry, fail)
	if err := lintAllowlist(entry, policy, e.now(), fail); err != nil {
		return nil, err
	}
	return issues, nil
}

// lintSourcePolicy checks every committed source against the config's
// source policy offline: blocking violations are lint issues, warn-mode
// ones narrate.
func (e *Engine) lintSourcePolicy(entry spec.Entry, fail func(string, ...any)) {
	for _, v := range e.policyViolations(committedSources(entry)) {
		if v.Blocking() {
			fail("%s", v)
		} else {
			e.warnPolicy(entry.Name, StageLint, v)
		}
	}
}

// lintScan validates the entry's scan block (the same shape for both
// kinds) and returns its resolved policy.
func (e *Engine) lintScan(entry spec.Entry, fail func(string, ...any)) spec.ScanPolicy {
	o := scanOverride(entry)
	if !o.Enabled.Valid() {
		fail("scan.enabled must be auto, true or false (got %q)", o.Enabled)
	}
	policy := spec.EffectiveScanPolicy(e.global.Scan, o)
	if err := policy.Allowlist.Validate(); err != nil {
		fail("%v", err)
	}
	return policy
}

// lintChart covers chart-specific policy.
func (e *Engine) lintChart(entry spec.Entry, fail func(string, ...any)) {
	m := entry.Chart
	if m.Chart.Repo == "" || m.Chart.Name == "" || m.Chart.Version == "" {
		fail("chart.repo, chart.name and chart.version are required")
	}
	if m.Chart.Repo != "" && !strings.HasPrefix(m.Chart.Repo, "oci://") &&
		!strings.HasPrefix(m.Chart.Repo, "https://") {
		fail("chart.repo must be an oci:// or https:// URL (got %q)", m.Chart.Repo)
	}
	lintProvider("chart.verifyUpstream", m.Chart.VerifyUpstream, fail)

	// Tracked images: the tag is machine-picked into a values file, so
	// the rule must name both an image and a path that already resolves
	// there. The pick replaces a value; it never invents one.
	for i, rule := range m.Images.Track {
		prefix := fmt.Sprintf("images.track[%d]", i)
		if rule.Image == "" {
			fail("%s missing image", prefix)
		}
		if rule.ValuesPath == "" {
			fail("%s missing valuesPath", prefix)
			continue
		}
		if rule.CooldownDays != nil && *rule.CooldownDays < 0 {
			fail("%s cooldownDays must be non-negative", prefix)
		}
		valuesFile := rule.ValuesFile
		if valuesFile == "" && len(m.Discovery.ValuesFiles) > 0 {
			valuesFile = m.Discovery.ValuesFiles[0]
		}
		if valuesFile == "" {
			fail("%s has no valuesFile and the chart declares no discovery.valuesFiles", prefix)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(entry.Dir, valuesFile))
		if err != nil {
			fail("%s valuesFile %q not found", prefix, valuesFile)
			continue
		}
		if _, err := yamledit.Get(raw, rule.ValuesPath); err != nil {
			fail("%s valuesPath %q does not resolve in %s", prefix, rule.ValuesPath, valuesFile)
		}
	}

	lintTagPrefixRules(m.Images.TagPrefixes, fail)
	lintImageVerifyRules(m.Images.VerifyUpstream, fail)
	e.lintOCIRefs(entry, fail)
}

// lintTagPrefix checks that the entry's own tag prefix fits its pin.
func lintTagPrefix(entry spec.Entry, fail func(string, ...any)) {
	if entry.TagPrefix() == "" {
		if entry.StripsTagPrefix() {
			fail("publish.stripTagPrefix needs a tagPrefix to strip")
		}
		return
	}
	if _, err := entry.Release(); err != nil {
		fail("%v", err)
	}
}

// lintTagPrefixRules checks that every images.tagPrefixes rule can apply.
func lintTagPrefixRules(rules []spec.TagPrefixRule, fail func(string, ...any)) {
	for i, rule := range rules {
		prefix := fmt.Sprintf("images.tagPrefixes[%d]", i)
		switch rule.Match {
		case "":
			fail("%s missing match pattern", prefix)
		case "*":
			fail("%s match \"*\" matches a single path segment and so no image; use \"**\" for a catch-all", prefix)
		}
		if rule.Prefix == "" {
			fail("%s missing prefix", prefix)
		}
	}
}

// lintTargetCollisions checks the entry's committed publish targets against
// every other entry's: two upstream tags must not share one mirror tag. It
// reads only lock files, so another entry's broken manifest does not fail
// this one, and it leaves unreadable locks to the regen stage.
func (e *Engine) lintTargetCollisions(entry spec.Entry, fail func(string, ...any)) error {
	own := map[string]spec.LockImage{}
	for _, img := range lockedTargets(entry.LockPath()) {
		for _, target := range img.Targets {
			own[target] = img
		}
	}
	if len(own) == 0 {
		return nil
	}
	locks, err := spec.LockPaths(e.root)
	if err != nil {
		return err
	}
	for _, path := range locks {
		if path == entry.LockPath() {
			continue
		}
		for _, img := range lockedTargets(path) {
			for _, name := range slices.Sorted(maps.Keys(img.Targets)) {
				target := img.Targets[name]
				if mine, ok := own[target]; ok && collide(mine, img) {
					fail("%s publishes to %s, which entry %s uses for %s; keep the tag prefix or publish to another repository",
						mine.Source, target, filepath.Base(filepath.Dir(path)), img.Source)
				}
			}
		}
	}
	return nil
}

// lockedTargets lists what a chart or artifact lock publishes by digest, or
// nothing when the lock is missing or unreadable.
func lockedTargets(path string) []spec.LockImage {
	if filepath.Base(path) == spec.ArtifactLockFile {
		lock, err := spec.LoadArtifactLock(path)
		if err != nil {
			return nil
		}
		a := lock.Artifact
		return []spec.LockImage{{Source: a.Ref + ":" + a.Version, Digest: a.Digest, Targets: a.Targets}}
	}
	lock, err := spec.LoadImagesLock(path)
	if err != nil {
		return nil
	}
	return lock.Images
}

// lintImageVerifyRules checks that every locked image is coverable: at
// least one rule, each with a pattern that can match and a valid provider.
func lintImageVerifyRules(rules []spec.ImageVerifyRule, fail func(string, ...any)) {
	if len(rules) == 0 {
		fail("images.verifyUpstream must declare at least one rule (use provider: none to document a gap)")
	}
	for i, rule := range rules {
		prefix := fmt.Sprintf("images.verifyUpstream[%d]", i)
		switch rule.Match {
		case "":
			fail("%s missing match pattern", prefix)
		case "*":
			fail("%s match \"*\" matches a single path segment and so no image; use \"**\" for a catch-all", prefix)
		}
		lintProvider(prefix, rule.VerifyRule, fail)
	}
}

// lintProvider validates one verifyUpstream rule's provider shape.
func lintProvider(prefix string, rule spec.VerifyRule, fail func(string, ...any)) {
	switch rule.EffectiveProvider() {
	case "none":
		if rule.AttestationType != "" {
			fail("%s: attestationType has no effect with provider none", prefix)
		}
	case "cosign-keyless":
		if rule.CertificateIdentityRegexp == "" {
			fail("%s: cosign-keyless requires certificateIdentityRegexp", prefix)
		}
	case "cosign-key":
		if rule.Key == "" {
			fail("%s: cosign-key requires key", prefix)
		}
		if rule.AttestationType != "" && rule.SignatureDigestAlgorithm != "" && rule.SignatureDigestAlgorithm != "sha256" {
			fail("%s: signatureDigestAlgorithm applies to signatures, not attestationType", prefix)
		}
	default:
		fail("%s: unknown provider %q", prefix, rule.Provider)
	}
}

// lintArtifact covers artifact-specific policy.
func (e *Engine) lintArtifact(entry spec.Entry, fail func(string, ...any)) {
	a := entry.Artifact
	if a.Artifact.Ref == "" || a.Artifact.Version == "" {
		fail("artifact.ref and artifact.version are required")
	}
	lintProvider("artifact.verifyUpstream", a.Artifact.VerifyUpstream, fail)
}

// lintOCIRefs enforces the mirror boundary on rendered output: an oci://
// scalar in the rendered manifests is a registry pull the platform will
// make at runtime, and anything outside the mirror bypasses the review
// gate this store exists to be. Escapes need a reasoned allowance.
func (e *Engine) lintOCIRefs(entry spec.Entry, fail func(string, ...any)) {
	raw, err := os.ReadFile(renderedPath(entry))
	if err != nil {
		// Not rendered yet; the regen stage owns that complaint.
		return
	}
	allow := entry.Chart.OCIRefs.Allow
	for i, a := range allow {
		switch {
		case a.Pattern == "":
			fail("ociRefs.allow[%d] missing pattern", i)
		case a.Pattern == "*":
			fail("ociRefs.allow[%d] pattern \"*\" matches a single path segment and so nothing; use \"**\"", i)
		case !strings.HasPrefix(a.Pattern, "oci://") && strings.Trim(a.Pattern, "*") != "":
			fail("ociRefs.allow[%d] pattern %q must start with oci:// (it matches the whole reference)", i, a.Pattern)
		}
		if a.Reason == "" {
			fail("ociRefs.allow[%d] missing reason (why may this bypass the mirror?)", i)
		}
	}
	for _, ref := range ociRefsIn(raw) {
		if e.insideMirror(ref) {
			continue
		}
		allowed := false
		for _, a := range allow {
			if a.Pattern != "" && imageref.PathMatch(a.Pattern, ref) {
				allowed = true
				break
			}
		}
		if !allowed {
			fail("rendered manifests reference %q outside the mirror "+
				"(allow via ociRefs.allow with a reason, or fix the values)", ref)
		}
	}
}

// insideMirror reports whether an oci:// ref lives under any configured
// registry: the registry URL must end at a path boundary, so a registry at
// host/mirror does not vouch for host/mirror-evil/x.
func (e *Engine) insideMirror(ref string) bool {
	for _, reg := range e.global.Registries {
		rest, ok := strings.CutPrefix(ref, "oci://"+strings.TrimSuffix(reg.URL, "/"))
		if ok && (rest == "" || strings.ContainsRune("/:@", rune(rest[0]))) {
			return true
		}
	}
	return false
}

// ociRefsIn collects whole string scalars starting with oci:// across all
// documents. Matching only whole scalars skips prose mentions in CRD
// descriptions.
func ociRefsIn(rendered []byte) []string {
	var refs []string
	seen := map[string]bool{}
	dec := yaml.NewDecoder(strings.NewReader(string(rendered)))
	for {
		var doc any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// Rendered output that does not parse is regen's problem.
			return refs
		}
		walkStrings(doc, func(s string) {
			if strings.HasPrefix(s, "oci://") && !seen[s] {
				seen[s] = true
				refs = append(refs, s)
			}
		})
	}
	return refs
}

// walkStrings visits every string scalar in a decoded YAML value.
func walkStrings(node any, visit func(string)) {
	switch n := node.(type) {
	case string:
		visit(n)
	case map[string]any:
		for _, v := range n {
			walkStrings(v, visit)
		}
	case []any:
		for _, v := range n {
			walkStrings(v, visit)
		}
	}
}

// lintAllowlist enforces the accepted-risk policy (allowlist.Lint) against
// the entry's resolved horizon.
func lintAllowlist(entry spec.Entry, policy spec.ScanPolicy, today time.Time, fail func(string, ...any)) error {
	allow, err := spec.LoadAllowlist(entry.Dir)
	if err != nil {
		return err
	}
	for _, issue := range allowlist.Lint(allow, today, policy.Allowlist.MaxDays) {
		fail("%s", issue)
	}
	return nil
}
