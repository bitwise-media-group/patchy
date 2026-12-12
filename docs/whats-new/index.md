---
version: 0.16.4 # x-release-please-version
title: "What's new in Patchy 0.16.4" # x-release-please-version
---

<!--
  The current release's page. Its version and title (the page heading) live in the front matter, and release-please
  rewrites both marked lines when it opens a release PR (release-please-config.json, extra-files). Keep every other
  version string, image paths included, off those lines. After each release, the What's New workflow freezes this
  page into <version>.md and starts it again (hack/whats-new-freeze.sh; AGENTS.md, "What's new").
-->

This release makes **image scans see CVEs in the apk packages Alpine did not build**. An Alpine image that runs
nginx.org's own nginx package no longer scans clean of the nginx CVEs it has. The full list of changes is in the
[release notes](https://github.com/bitwise-media-group/patchy/releases) and the
[changelog](https://github.com/bitwise-media-group/patchy/blob/main/CHANGELOG.md).

## Vendor apk packages are judged against upstream advisories

Some images install packages on an Alpine base that a vendor built rather than Alpine. nginx.org's `nginx` is the usual
case. Scanners file such a package as Alpine's own nginx and judge it against Alpine's advisory data. When Alpine
records a CVE as fixed in an earlier version of its own build, that record wins over the upstream advisory, and grype
drops the match it found in the nginx binary because the apk package owns that file. So `patchy mirror` and
`patchy build` passed images whose nginx had Critical CVEs, and reported nothing for them.

Now, when grype reports an image as Alpine, patchy picks out the apk packages with no Alpine build commit, scans them a
second time as upstream software (by CPE, at their upstream version), and reports those findings against the package the
image ships in place of the Alpine-judged ones. Findings for Alpine's own packages are unchanged, and images that are
not Alpine skip the second pass. If the second pass fails, the whole scan fails: patchy never reports the first pass
alone as complete.

It runs with grype and is on by default. Set `scan.scanners.grype.upstreamMatch: false` to turn it off. osv-scanner has
no way to match a package by CPE, so a setup that runs only osv still misses these. See
[Vendor apk packages](../supply-chain/scanning.md#vendor-apk-packages).

## Upgrading

- An image that passed before can now fail its scan, if it carries a vendor apk package with blocking CVEs. Update the
  package, or accept the risk in the entry's allowlist as for any other finding.
