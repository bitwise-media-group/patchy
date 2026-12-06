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

This release makes **upgrading patchy with a full queue a non-event**. Restarting the source-controller no longer
strands the findings that were waiting for an agent run, and a run whose agent cannot start now fails and retries on its
own instead of hanging until someone deletes its Job. The full list of changes is in the
[release notes](https://github.com/bitwise-media-group/patchy/releases) and the
[changelog](https://github.com/bitwise-media-group/patchy/blob/main/CHANGELOG.md).

## Rollouts no longer strand queued runs

The source-controller keeps repository tarballs on its pod's disk, so a restart loses them, and it downloads them again.
Before this release, nothing told the other controllers that. Every Repository still said `Ready` with its old URL, so
agent Jobs created during or after a rollout fetched a URL that no longer existed, failed with a 404, and stayed
`Running` until someone deleted them by hand. The download itself could take a very long time to happen: Repositories
that had nothing to do kept rewriting their own status and requeueing themselves, and they crowded out the ones that did
need a download. In the upgrade that exposed it, 25 minutes after the restart, 19 of 236 Repositories were still
rewriting their status about 600 times a minute between them, and 141 had not been looked at once.

Now:

- **Status tells the truth.** A Repository whose tarball the store no longer holds says so at once (`Ready=False`,
  reason `ArtifactMissing`) and stops advertising the URL until the new download is published. On start, the
  source-controller withdraws every lost tarball in one pass before it downloads anything, so no Repository waiting its
  turn still looks ready.
- **Runs wait for the artifact.** The investigation and remediation controllers create an agent Job only once its
  Repository is `Ready`. A Repository that has stalled for a human (a forge error, or a repository over the size cap)
  fails the run instead of holding its slot.
- **No more write loop.** The source-controller writes a Repository's status only when something changed, so a settled
  Repository is never reconciled again on its own.
- **Only what can run is downloaded.** A tarball is kept only while its finding can start a run without a human first
  (`Enhanced`, `Investigating`, `Queued` or `Remediating`). Everything else drops its tarball and reports `Ready=False`
  with reason `Inactive`, and gets it back when it is approved, revived or retried. In the incident above that would
  have been 14 downloads instead of 236.
- **One download per commit.** Findings on the same repository at the same commit share one stored tarball.

See [source-controller](../configuration/source-controller.md#behavior) for the details.

## Findings on one repository share one Repository

Every finding used to get its own `Repository`, with its own pinned SHA and its own download, even when a scanner
reported dozens of alerts on one repository in the same hour. Now the investigation gate puts every finding on one
repository and branch admitted within `--repository-share-window` (an hour by default) into one shared Repository. They
are investigated and remediated on the same pinned commit, the tarball is downloaded once, and there is one object to
look at instead of dozens. Each finding is an owner of the Repository, so it is deleted with the last of them.

A finding keeps the Repository it joined for every attempt and for its remediation, so they always see one tree. A
finding admitted in a later window gets a new Repository, pinned to the branch head of that moment, so the tree a
finding is investigated on is never more than one window behind its branch. Set
`investigationController.config.repositoryShareWindow` in the chart to change it. See
[investigation-controller](../configuration/investigation-controller.md).

## A run whose agent never starts fails and retries

When an agent Job's pod ends before the agent container runs (its `prepare` step could not fetch the repository, or the
pod was evicted), the Job can never report a result. The controllers used to retry reading it with growing backoff,
forever, leaving the finding `Remediating` or `Investigating` with only `suspend` to offer. Now the run fails with the
new outcome `prepare_failed`, naming the init container and its exit code, and the finding re-queues within its attempt
budget like any other failed run.

## Upgrading

- The source-controller now reads Findings. The Helm chart and the kustomize base grant it `get`, `list` and `watch` on
  `findings`. If you manage the controllers' RBAC yourself, add that rule to the source-controller's Role.
- The Investigation and Remediation CRDs document the new `prepare_failed` outcome, and the Repository CRD documents
  shared ownership. Upgrade the CRDs with the chart (or apply the kustomize base) along with the controllers.
- Findings already in flight keep the one-per-finding Repository (`<finding>-src`) they have; only findings admitted
  after the upgrade join shared ones. Nothing needs migrating, and the old Repositories are deleted with their findings
  as before.
