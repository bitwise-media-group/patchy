---
version: 0.16.2 # x-release-please-version
title: "What's new in Patchy 0.16.2" # x-release-please-version
# Shot into docs/assets/images/whats-new/<version>/ by the release PR's
# workflow (release-screenshots.yaml, running internal/web/ui/screenshot.ts):
# name, the demo route to load, and optionally text to type into the
# findings filter. Preview locally with `mise run ui-screenshots`.
screenshots:
  # A remediation whose pull request is held by a GitHub rate limit: its
  # cost and report already showing, and the hold's retry time.
  - name: remediation-rate-limited
    hash: "#/finding/gh-cs-evolve-5c18f4/remediation"
---

<!--
  The current release's page. Its version and title (the page heading) live in the front matter, and release-please
  rewrites both marked lines when it opens a release PR (release-please-config.json, extra-files). Keep every other
  version string, image paths included, off those lines. After each release, the What's New workflow freezes this
  page into <version>.md and starts it again (hack/whats-new-freeze.sh; AGENTS.md, "What's new").
-->

This release makes patchy **a good citizen of GitHub's rate limits**. A bulk import no longer opens a burst of tracking
issues that gets the GitHub App blocked for an hour, and when GitHub does report a limit, patchy waits for exactly as
long as GitHub asks and then carries on. The full list of changes is in the
[release notes](https://github.com/bitwise-media-group/patchy/releases) and the
[changelog](https://github.com/bitwise-media-group/patchy/blob/main/CHANGELOG.md).

## Bulk imports no longer lock out the GitHub App

GitHub's secondary rate limits allow about 80 content-creating requests a minute, and 500 an hour, for one App
installation. Before this release patchy did not pace them. A bulk import of a hundred or so findings reached the end of
its accumulation window all at once, opened tracking issues faster than one a second, and tripped the limit. GitHub then
blocked the installation for up to an hour, which also held up unrelated work such as remediation pull requests. When
the block lifted, the retries that had piled up fired together and tripped it again.

Now:

- **Writes are paced.** Every App installation or token shares one pace across the controller: at least a second between
  two writes and at most 450 in any hour, below GitHub's guidance. Reads are not paced. A bulk import becomes a steady
  trickle of issues instead of a burst.
- **A limit is waited out, not hammered.** When GitHub reports a limit, patchy records its deadline for the
  installation. Until then the installation's requests stop inside the controller without reaching GitHub, and each
  waiting finding or remediation is requeued for the moment the limit lifts, plus a little jitter, so they do not all
  retry at once. Before, a held finding retried every few seconds during the block and could then sit idle for up to 16
  minutes after it lifted.
- **A wait is visible.** A finding or remediation that is waiting says so on the status page: what is held, by which
  limit, and when patchy will try again. The same wait is in the object's `status.rateLimit` and in a `RateLimited`
  event, so a remediation whose pull request is held no longer looks like a hung `Running` run.

Both limits can be tuned, or turned off, with the chart's `config.githubWriteInterval` and `config.githubWritesPerHour`
(`--github-write-interval` and `--github-writes-per-hour`). See
[GitHub rate limits](../configuration/integration-controller.md#github-rate-limits).

## See a remediation's cost before its pull request opens

A remediation's cost, tokens, report and conversation used to appear only once its pull request had opened, even though
all of it was known the moment the agent finished. Now they are recorded as soon as the run is collected, before the
push, and the Remediation tab shows them straight away, marked **Opening pull request** until the PR exists. When the
archive is configured, the patch can be downloaded from that moment too. A pull request held for an hour by a rate limit
no longer hides what the run did and what it cost.

![A remediation waiting for a GitHub rate limit](../assets/images/whats-new/0.16.2/remediation-rate-limited.jpg#only-dark)
![A remediation waiting for a GitHub rate limit](../assets/images/whats-new/0.16.2/remediation-rate-limited-light.jpg#only-light)

## Fixes to files your .gitignore matches reach the pull request

Many repositories track a few files that also match a broad `.gitignore` rule, such as a checked-in `index.js` under
a root `*.js` rule. Git ignores those rules for files it already tracks, but patchy's agent workspace did not. The
workspace was rebuilt from the repository tarball with a plain `git add -A`, which left such files out of its base
commit. The agent could read and fix them, but its commit was refused, and every attempt failed with `commit_failed`.

Now the workspace's base commit holds every file in the tarball, so it matches the pinned commit exactly, and a fix to
a tracked file stages and commits like it would in a clone. A new file that `.gitignore` excludes still stays out of
the fix: the remediation prompt tells the agent not to force-add one. See [Isolation](../concepts/isolation.md).

## Upgrading

- The integration-controller now records events through the `events.k8s.io` API, as the job controllers already do. The
  Helm chart and the kustomize base grant it `create` and `patch` on `events.k8s.io` `events`. If you manage the
  controllers' RBAC yourself, add that rule to the integration-controller's Role.
