// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package semverpick

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

// releaseRE admits exactly the versions the mirror ships: X.Y.Z with an
// optional leading v. Pre-releases, build metadata, moving aliases like
// "latest", and cosign's sha256-* referrer tags all fail it.
var releaseRE = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

// maxCooldownCandidates bounds the newest-first cooldown walk. Walking every
// tag of a busy repository would be a lot of manifest fetches; a tag old
// enough to clear the cooldown is always within the first few.
const maxCooldownCandidates = 25

// Releases filters candidates down to release versions and returns them
// sorted newest first. The returned strings are the original tags (any v
// prefix intact); ordering compares the parsed versions.
func Releases(candidates []string) []string {
	var out []string
	for _, c := range candidates {
		if releaseRE.MatchString(c) {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return semver.MustParse(out[i]).GreaterThan(semver.MustParse(out[j]))
	})
	return out
}

// TrimPrefix keeps the candidates that start with prefix and returns them
// without it, so the version inside a tag such as distroless-v1.40.2 can be
// compared. Tags of other variants of the same repository (v1.40.2,
// contrib-v1.40.2) are dropped. An empty prefix returns candidates as is.
func TrimPrefix(candidates []string, prefix string) []string {
	if prefix == "" {
		return candidates
	}
	var out []string
	for _, c := range candidates {
		if rest, ok := strings.CutPrefix(c, prefix); ok {
			out = append(out, rest)
		}
	}
	return out
}

// IsVersion reports whether s parses as a semantic version.
func IsVersion(s string) bool {
	_, err := semver.NewVersion(s)
	return err == nil
}

// Satisfies reports whether version (a release, optionally v-prefixed)
// satisfies constraint. An empty constraint admits everything.
func Satisfies(version, constraint string) (bool, error) {
	v, err := semver.NewVersion(version)
	if err != nil {
		return false, fmt.Errorf("parse version %q: %w", version, err)
	}
	if constraint == "" {
		return true, nil
	}
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return false, fmt.Errorf("parse constraint %q: %w", constraint, err)
	}
	return c.Check(v), nil
}

// Newest returns the newest release among candidates that satisfies
// constraint and is strictly newer than current, or ("", false) when the
// current pin is already the best available. Non-release candidates are
// skipped; current must itself parse as a version.
//
// Registries often publish one release under both spellings (cert-manager
// tags every chart as 1.21.3 and v1.21.3). Semver ranks those equal, so
// among same-version candidates the one spelled like current wins.
// Otherwise a v-prefixed pin would flip to the bare tag whenever the
// registry happened to list that spelling first, and the bare tag no
// longer matches the version inside the artifact.
func Newest(current string, candidates []string, constraint string) (string, bool, error) {
	best, err := semver.NewVersion(current)
	if err != nil {
		return "", false, fmt.Errorf("parse current version %q: %w", current, err)
	}
	var c *semver.Constraints
	if constraint != "" {
		if c, err = semver.NewConstraint(constraint); err != nil {
			return "", false, fmt.Errorf("parse constraint %q: %w", constraint, err)
		}
	}
	found := ""
	for _, cand := range candidates {
		if !releaseRE.MatchString(cand) {
			continue
		}
		v := semver.MustParse(cand)
		if c != nil && !c.Check(v) {
			continue
		}
		switch {
		case v.GreaterThan(best):
			best, found = v, cand
		case found != "" && v.Equal(best) && sameSpelling(cand, current) && !sameSpelling(found, current):
			found = cand
		}
	}
	return found, found != "", nil
}

// sameSpelling reports whether a and b agree on the optional leading v.
func sameSpelling(a, b string) bool {
	return strings.HasPrefix(a, "v") == strings.HasPrefix(b, "v")
}

// DefaultConstraint derives the allowed range from a pinned version: the
// pin's own release train, ">=<pin> <<major+1>.0.0". A tracked image with
// no explicit constraint follows its current major forward. Crossing a
// major boundary takes a hand edit of the pin, never a machine pick.
func DefaultConstraint(pin string) (string, error) {
	v, err := semver.NewVersion(pin)
	if err != nil {
		return "", fmt.Errorf("parse pinned version %q: %w", pin, err)
	}
	return fmt.Sprintf(">=%d.%d.%d <%d.0.0", v.Major(), v.Minor(), v.Patch(), v.Major()+1), nil
}

// CreatedFunc reports when a tag was published. ok=false means the registry
// records no creation timestamp for the tag; the walk skips it with a
// warning rather than failing.
type CreatedFunc func(tag string) (created time.Time, ok bool, err error)

// CooldownPick walks release candidates newest-first and returns the first
// tag published at least cooldown before now, so a release yanked or
// hot-fixed within its soak period is never the one the mirror adopts.
// Tags failing constraint are skipped without counting against the
// candidate cap; skipped-inside-cooldown tags are reported through onSkip
// (nil is fine). A cooldown of zero picks the newest satisfying tag.
func CooldownPick(candidates []string, constraint string, cooldown time.Duration,
	now time.Time, created CreatedFunc, onSkip func(tag, reason string)) (string, error) {
	if onSkip == nil {
		onSkip = func(string, string) {}
	}
	var c *semver.Constraints
	if constraint != "" {
		var err error
		if c, err = semver.NewConstraint(constraint); err != nil {
			return "", fmt.Errorf("parse constraint %q: %w", constraint, err)
		}
	}
	cutoff := now.Add(-cooldown)
	examined := 0
	for _, tag := range Releases(candidates) {
		if c != nil && !c.Check(semver.MustParse(tag)) {
			continue
		}
		examined++
		if examined > maxCooldownCandidates {
			return "", fmt.Errorf("no tag cleared the %s cooldown within the newest %d in-constraint tags",
				cooldown, maxCooldownCandidates)
		}
		ts, ok, err := created(tag)
		if err != nil {
			return "", fmt.Errorf("resolve creation time of tag %q: %w", tag, err)
		}
		if !ok {
			onSkip(tag, "no creation timestamp")
			continue
		}
		if !ts.After(cutoff) {
			return tag, nil
		}
		onSkip(tag, fmt.Sprintf("published %s, inside the cooldown", ts.UTC().Format("2006-01-02")))
	}
	return "", fmt.Errorf("no tag satisfies the constraint and the %s cooldown", cooldown)
}
