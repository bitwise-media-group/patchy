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
  # A remediation that ran out of attempts: the failure note under the
  # header, on the Overview tab, linking to the Remediation tab.
  - name: finding-failed
    hash: "#/finding/gh-cs-evolve-b8e3d6"
  # A remediation whose push a repository ruleset blocks: GitHub's reason,
  # what to change, and the Retry that pushes the kept fix.
  - name: forge-error-stalled
    hash: "#/finding/gh-cs-toolchain-2b7e91"
  # An Integration whose latest backfill skipped the repositories the App
  # may not list: the note on its card, and the health summary above it.
  - name: integration-problems
    hash: "#/config"
---

<!--
  The current release's page. Its version and title (the page heading) live in the front matter, and release-please
  rewrites both marked lines when it opens a release PR (release-please-config.json, extra-files). Keep every other
  version string, image paths included, off those lines. After each release, the What's New workflow freezes this
  page into <version>.md and starts it again (hack/whats-new-freeze.sh; AGENTS.md, "What's new").
-->

This release makes patchy **a good citizen of GitHub's rate limits**. A bulk import no longer opens a burst of tracking
issues that gets the GitHub App blocked for an hour, and when GitHub does report a limit, patchy waits for exactly as
long as GitHub asks and then carries on. And when GitHub refuses a request outright, patchy now **says why and stops**,
instead of retrying forever behind a misleading error. The full list of changes is in the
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

Many repositories track a few files that also match a broad `.gitignore` rule, such as a checked-in `index.js` under a
root `*.js` rule. Git ignores those rules for files it already tracks, but patchy's agent workspace did not. The
workspace was rebuilt from the repository tarball with a plain `git add -A`, which left such files out of its base
commit. The agent could read and fix them, but its commit was refused, and every attempt failed with `commit_failed`.

Now the workspace's base commit holds every file in the tarball, so it matches the pinned commit exactly, and a fix to a
tracked file stages and commits like it would in a clone. A new file that `.gitignore` excludes still stays out of the
fix: the remediation prompt tells the agent not to force-add one. See [Isolation](../concepts/isolation.md).

## See why a finding failed without hunting for it

The reason a finding failed used to appear only in the Remediation tab's attempts, even when the investigation was what
failed. Now a finding that stopped says why under its header, on every tab:

- **Which stage failed**: the investigation, the remediation, the pull request's review (closed without merging), or the
  gate, when no repository could be resolved.
- **Which attempt**, the **outcome code** (`commit_failed`, `timeout`, `changeset_too_large`, …) and the message, with a
  link to the tab that holds the failed run.
- **Only when it is current.** The note comes from the edge that ended the finding, so a finding handed off by its
  verdict or by a closed tracking issue never shows an earlier attempt's failure as the reason.

The findings list shows the outcome code under a failed finding's phase, with the full reason on hover, so failures can
be triaged from the list. The tracking issue's "needs human attention" comment now names the stage and outcome code too.
It leaves out the message, which can quote agent or commit output. See
[Finding detail](../operate/status-page.md#finding-detail).

![A failed remediation's reason under the finding header](../assets/images/whats-new/0.16.2/finding-failed.jpg#only-dark)
![A failed remediation's reason under the finding header](../assets/images/whats-new/0.16.2/finding-failed-light.jpg#only-light)

## Forge errors say what to fix, and stop until you have

A repository ruleset that restricts branch creation used to stall the whole remediation queue. GitHub rejected the
`patchy/*` branch, but the error was swallowed and replaced with `Reference does not exist`, and the push was retried
for an hour while it held the only remediation slot. Then the run failed as `agent job vanished before reporting`, and
the next attempt paid for a new agent run only to fail the same way. Other GitHub errors behaved much the same: a
missing App permission, an archived repository or issues turned off were retried without end, and showed up only in
controller logs.

Now every GitHub call the pipeline makes (fetching the repository, the tracking issue and alert write-back, the push and
the pull request) handles failures the same way:

- **The real reason, where you look.** GitHub's own error, the rule a ruleset violation broke among it, is classified
  (`RuleViolation`, `Forbidden`, `NotInstalled`, `Archived` and so on) and recorded on the finding with a hint saying
  what to change. The status page shows it on the finding, in the same note as a failed finding's reason, the findings
  list marks the finding **Stalled**, `patchy describe finding` prints it in the same words, and the tracking issue gets
  a comment when a fetch, push or pull request stops.
- **No endless retries.** A temporary failure (a `5xx`, a timeout) is retried with backoff for an hour
  (`config.forgeRetryWindow`). A permanent one stops at once. Either way patchy then makes no more requests for that
  step.
- **Retry once it is fixed.** **Retry** on the status page, or `patchy retry finding`, resumes only the step that
  stopped. For a blocked push, that means pushing the fix the agent already made, reusing its commit, without running
  the agent again.
- **One blocked repository no longer stops the queue.** Once its agent has finished, a remediation gives up its
  `maxConcurrentRemediations` slot, and its push and pull request no longer depend on the agent Job outliving its TTL.

See [Forge errors](../operate/forge-errors.md) for the classification, where each error shows and the common fixes.

![A remediation whose push a ruleset blocks](../assets/images/whats-new/0.16.2/forge-error-stalled.jpg#only-dark)
![A remediation whose push a ruleset blocks](../assets/images/whats-new/0.16.2/forge-error-stalled-light.jpg#only-light)

## Integrations and backfills say what went wrong too

Some of patchy's GitHub work happens where there is no finding to show an error on: the Integration's sweep for failed
webhook deliveries, a backfill walking a repository's alerts, the demo reset. Their failures used to be a line of text
in a corner of the configuration view, or only a controller log line.

Now they are reported like a finding's problems, in the same note and the same words:

- **On the configuration view.** The Integration's card carries a note for each problem (GitHub's message, what to
  change, and what patchy does next), and the health summary at the top lists it.
- **In the CLI.** `patchy describe integration` is new: it shows the credential's state, the last sweep and the
  Integration's problems. `patchy describe backfillrequest` shows its walk's problems the same way.
- **Bounded at any size.** When a request fails for many objects at once, status keeps one summary per kind of failure
  (how many, the first message, and up to ten of the names), never one entry per object, so it stays small at fifteen
  thousand repositories.
- **One repository no longer stops a backfill.** A repository GitHub would not list (a missing App permission, a deleted
  repository) used to fail the whole walk, and the retries spent their attempts on the same refusal. Now the backfill
  skips it, lists the rest, and reports what it skipped on the request, the Integration's card and the repository's row.
  A rate limit is waited out without spending an attempt.
- **A webhook alert that cannot be fetched is recovered.** The receiver fetches each delivered alert after it has
  accepted the delivery, so a failed fetch used to lose the alert for good: GitHub counted the delivery as a success and
  never sent it again. Now the fetch is retried, and an alert still out of reach is recovered by a backfill of its
  repository that patchy files itself, shown on the status page as **automatic recovery**.
- **A demo reset finishes.** A tracking issue the reset could not delete used to keep it retrying forever, with nothing
  on the Integration's status and the findings never wiped. Now a temporary failure is retried for the forge retry
  window, the reset then finishes either way, and what it could not clean up is listed on the Integration and under
  **Reset all data** in the user menu.

See [Forge errors](../operate/forge-errors.md#outside-a-finding).

![An Integration whose backfill skipped repositories](../assets/images/whats-new/0.16.2/integration-problems.jpg#only-dark)
![An Integration whose backfill skipped repositories](../assets/images/whats-new/0.16.2/integration-problems-light.jpg#only-light)

## Upgrading

- The integration-controller now records events through the `events.k8s.io` API, as the job controllers already do. The
  Helm chart and the kustomize base grant it `create` and `patch` on `events.k8s.io` `events`. If you manage the
  controllers' RBAC yourself, add that rule to the integration-controller's Role.
- The remediation-controller deletes the ConfigMap that keeps a run's change once the run settles, and the
  investigation-controller patches a Repository to hand a retry on to it. The chart and the kustomize base grant
  `delete` on `configmaps` to the remediation-controller and `patch` on `repositories` to the investigation-controller.
  If you manage the RBAC yourself, add both.
- The Finding, Remediation and Repository CRDs gain the `forgeErrors` / `forgeError` status fields, and Remediation
  gains `commit`. The BackfillRequest CRD gains `status.skipped`, `status.skippedRepositories`, `status.rateLimit` and
  the `recovery` value of `spec.via`, and the Integration CRD gains `status.reset`. Upgrade the CRDs with the chart (or
  apply the kustomize base) before the controllers.
- The integration-controller now creates `BackfillRequest`s (the recovery requests). The chart and the kustomize base
  grant it `create` on `backfillrequests`, and the `patchy-backfill-requests` admission policy refuses a `recovery`
  request from anyone else. If you manage the RBAC or the policy yourself, add both.
