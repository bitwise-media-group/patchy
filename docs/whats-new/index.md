---
version: 0.16.5 # x-release-please-version
title: "What's new in Patchy 0.16.5" # x-release-please-version
---

<!--
  The current release's page. Its version and title (the page heading) live in the front matter, and release-please
  rewrites both marked lines when it opens a release PR (release-please-config.json, extra-files). Keep every other
  version string, image paths included, off those lines. After each release, the What's New workflow freezes this
  page into <version>.md and starts it again (hack/whats-new-freeze.sh; AGENTS.md, "What's new").
-->

This release lets **`patchy mirror` follow tags with a prefix before the version**, such as `distroless-v1.40.2`, for
charts, artifacts and chart images. You choose whether the mirror publishes them with or without the prefix. It also
**scans multi-platform artifacts by default**, which it used to skip. The full list of changes is in the
[release notes](https://github.com/bitwise-media-group/patchy/releases) and the
[changelog](https://github.com/bitwise-media-group/patchy/blob/main/CHANGELOG.md).

## Mirror image variants that put a prefix before the version

Envoy publishes its distroless image as `distroless-v1.40.2`, next to `v1.40.2` and `contrib-v1.40.2`. That tag is not a
semantic version, so `patchy mirror upgrade` failed on it, even with `--pinned` and a pin that was already current.
Every bump needed a hand-picked `--to`, and Renovate could not manage the entry.

Now you name the prefix, and patchy compares only what follows it:

```yaml
artifact:
  ref: docker.io/envoyproxy/envoy
  version: "distroless-v1.40.2"
  tagPrefix: distroless-
  versionConstraint: ">=1.40.2 <2.0.0"
publish:
  stripTagPrefix: true # publish as v1.40.2
```

`upgrade` picks only from tags with that prefix, so the entry stays on its variant. The pin keeps the full upstream tag,
and so does the lock. The mirror publishes the full tag too, unless you set `stripTagPrefix`.

- **Charts** take the same two settings, for registries that tag a chart as `chart-1.4.0`.
- **Images inside a chart** use `images.tagPrefixes` rules, which cover discovered, extra and tracked images.
- **Lockstep groups** can mix prefixes: one `--to v1.41.0` moves every member, each behind its own prefix.
- **`patchy mirror add`** takes `--tag-prefix` and `--strip-tag-prefix`.

If stripping would make two different images claim one mirror tag, patchy reports it instead of letting them overwrite
each other. See [Tags with a prefix](../supply-chain/mirror.md#tags-with-a-prefix).

## Multi-platform artifacts are scanned by default

A mirrored artifact with `scan.enabled: auto`, the default, was never scanned when its tag pointed at a multi-platform
image. patchy printed `not a runnable image; skipping the vulnerability scan`, and `validate` passed. It now looks at
the images inside the index and scans the artifact like any other image.

**When you upgrade**, `patchy mirror validate` can report findings on these artifacts for the first time. Fix them, or
accept them in the entry's allowlist. If you set `scan.enabled: true` only to work around this, you can remove it. See
[Scanning and allowlists](../supply-chain/scanning.md#the-scan-block).
