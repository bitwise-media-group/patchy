// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package spec

import (
	"fmt"
	"strings"

	"github.com/bitwise-media-group/patchy/internal/mirror/imageref"
	"github.com/bitwise-media-group/patchy/internal/mirror/semverpick"
)

// TagPrefix returns the fixed text before the version in the entry's
// upstream tags, empty when they are plain versions.
func (e Entry) TagPrefix() string {
	if e.Chart != nil {
		return e.Chart.Chart.TagPrefix
	}
	return e.Artifact.Artifact.TagPrefix
}

// StripsTagPrefix reports whether the entry publishes without its prefix.
func (e Entry) StripsTagPrefix() bool {
	if e.Chart != nil {
		return e.Chart.Publish.StripTagPrefix
	}
	return e.Artifact.Publish.StripTagPrefix
}

// Release returns the semantic version inside the pinned tag: the pin
// without the entry's tag prefix.
func (e Entry) Release() (string, error) {
	return ReleaseOf(e.Version(), e.TagPrefix())
}

// ReleaseOf returns the semantic version that follows prefix in tag.
func ReleaseOf(tag, prefix string) (string, error) {
	release, ok := strings.CutPrefix(tag, prefix)
	if !ok {
		return "", fmt.Errorf("version %q does not start with tagPrefix %q", tag, prefix)
	}
	if semverpick.IsVersion(release) {
		return release, nil
	}
	if prefix != "" {
		return "", fmt.Errorf("version %q: %q after tagPrefix %q is not a semantic version", tag, release, prefix)
	}
	return "", fmt.Errorf("version %q is not a semantic version; "+
		"if the tag has a prefix before its version, set tagPrefix", tag)
}

// Pin returns the upstream tag for a target given either as the full tag or
// as the version alone. Lockstep members can then share one target although
// their tags carry different prefixes.
func (e Entry) Pin(target string) string {
	if prefix := e.TagPrefix(); !strings.HasPrefix(target, prefix) {
		return prefix + target
	}
	return target
}

// PublishTag returns the tag the entry publishes under: the pin, without
// its prefix when publish.stripTagPrefix is set.
func (e Entry) PublishTag() string {
	if e.StripsTagPrefix() {
		return strings.TrimPrefix(e.Version(), e.TagPrefix())
	}
	return e.Version()
}

// TagPrefixRule returns the first images.tagPrefixes rule that applies to a
// canonical, tagged reference, or the zero rule (no prefix) when none does.
func (i Images) TagPrefixRule(ref string) TagPrefixRule {
	parsed, err := imageref.Parse(ref)
	if err != nil {
		return TagPrefixRule{}
	}
	for _, r := range i.TagPrefixes {
		release, ok := strings.CutPrefix(parsed.Tag, r.Prefix)
		if ok && r.Match != "" && semverpick.IsVersion(release) && imageref.PathMatch(r.Match, ref) {
			return r
		}
	}
	return TagPrefixRule{}
}
