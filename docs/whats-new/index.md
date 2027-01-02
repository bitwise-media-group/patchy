---
version: 0.16.6 # x-release-please-version
title: "What's new in Patchy 0.16.6" # x-release-please-version
---

<!--
  The current release's page. Its version and title (the page heading) live in the front matter, and release-please
  rewrites both marked lines when it opens a release PR (release-please-config.json, extra-files). Keep every other
  version string, image paths included, off those lines. After each release, the What's New workflow freezes this
  page into <version>.md and starts it again (hack/whats-new-freeze.sh; AGENTS.md, "What's new").
-->

This is a maintenance release: dependency updates and fixes, with no new features. The
[changelog](https://github.com/bitwise-media-group/patchy/blob/main/CHANGELOG.md) lists every change.

## See why a mirror entry failed in CI logs

`patchy mirror upgrade`, `sync` and `validate` now print the reason an entry failed to stderr. Before, stderr said only
`1 entry failed to upgrade`, and the reason was in the results on stdout. Tools that report just stderr, such as
Renovate's artifact errors, now show the cause:

```text
patchy: error: [kyverno] pinned version 4.0.0 does not satisfy versionConstraint ">=3.8.0 <4.0.0"
error: 1 entry failed to upgrade
```
