// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package scan

import (
	"archive/tar"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
)

// apkDBPaths are where apk keeps its installed database, relative to the
// image root: the classic location first, then the usr-merged one newer
// Alpine releases use.
var apkDBPaths = []string{"lib/apk/db/installed", "usr/lib/apk/db/installed"}

// apkPackage is one stanza of the apk installed database, reduced to the
// fields the upstream pass needs.
type apkPackage struct {
	// Name is the package name (P:).
	Name string
	// Version is the full apk version, release included (V:, 1.31.5-r1).
	Version string
	// Commit is the aports commit the package was built from (c:). Alpine's
	// builders always stamp it; a vendor's own build usually does not.
	Commit string
	// Files reports whether the package installs any file (R:). A virtual
	// package (apk add --virtual) installs none, so it carries no code.
	Files bool
}

// readApkDB returns the apk installed database from a flattened image
// filesystem tar stream, with its absolute in-image path, or nil when the
// image has none. It always reads the stream to its end, so the goroutine
// writing it finishes.
func readApkDB(r io.Reader) ([]byte, string, error) {
	tr := tar.NewReader(r)
	found := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("read image filesystem: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
		for _, p := range apkDBPaths {
			if name == p {
				b, err := io.ReadAll(tr)
				if err != nil {
					return nil, "", fmt.Errorf("read %s: %w", p, err)
				}
				found[p] = b
			}
		}
	}
	// Drain what follows the end-of-archive marker (padding).
	if _, err := io.Copy(io.Discard, r); err != nil {
		return nil, "", fmt.Errorf("read image filesystem: %w", err)
	}
	for _, p := range apkDBPaths {
		if b, ok := found[p]; ok {
			return b, "/" + p, nil
		}
	}
	return nil, "", nil
}

// parseApkInstalled reads the apk installed database: one stanza per
// package, separated by blank lines, each line a one-letter key, a colon
// and the value.
func parseApkInstalled(b []byte) []apkPackage {
	var (
		pkgs []apkPackage
		cur  apkPackage
	)
	flush := func() {
		if cur.Name != "" {
			pkgs = append(pkgs, cur)
		}
		cur = apkPackage{}
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			flush()
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch key {
		case "P":
			cur.Name = value
		case "V":
			cur.Version = value
		case "c":
			cur.Commit = value
		case "R":
			cur.Files = true
		}
	}
	flush()
	return pkgs
}

// vendorPackages keeps the packages Alpine did not build: no aports commit,
// but files installed (a virtual package has neither, and nothing to scan).
func vendorPackages(pkgs []apkPackage) []apkPackage {
	var out []apkPackage
	for _, p := range pkgs {
		if p.Commit == "" && p.Files && p.Version != "" {
			out = append(out, p)
		}
	}
	return out
}

// apkRelease matches the -r<n> package release apk appends to the
// upstream version.
var apkRelease = regexp.MustCompile(`-r[0-9]+$`)

// upstreamVersion strips the apk package release (1.31.5-r1 gives 1.31.5),
// leaving the version upstream advisories are written against.
func upstreamVersion(v string) string {
	return apkRelease.ReplaceAllString(v, "")
}
