# Forge errors

patchy calls the forge (GitHub) all through the pipeline. It fetches the repository the agents work on, opens and
updates the tracking issue, writes verdicts back to the scanner, pushes the fix and opens its pull request. Any of those
can fail. This page covers what patchy does when one fails, where it shows the error, and how to get the finding moving
again once you have fixed the cause.

Rate limits are not forge errors. They are known waits: patchy holds the write until the limit lifts and then carries on
by itself (`status.rateLimit`). See [GitHub rate limits](../configuration/integration-controller.md#github-rate-limits).

## Temporary and permanent failures

Every failure is classified from GitHub's answer:

| Reason          | What GitHub said                                                                                 | Kind      |
| --------------- | ------------------------------------------------------------------------------------------------ | --------- |
| `RuleViolation` | A repository ruleset or branch protection rejected the change (`patchy/*` branches restricted)   | permanent |
| `Forbidden`     | The App lacks a permission the request needs (`Resource not accessible by integration`)          | permanent |
| `NotInstalled`  | The App is not installed on the repository, or the installation does not include it              | permanent |
| `Unauthorized`  | The credential was rejected (a revoked App key, an expired token)                                | permanent |
| `NotFound`      | The repository, branch or object does not exist, or the App cannot see it                        | permanent |
| `Gone`          | It was deleted or the feature is turned off (issues disabled on the repository)                  | permanent |
| `Archived`      | The repository is archived, so read-only                                                         | permanent |
| `Invalid`       | The request was rejected for any other reason (a `422` with GitHub's explanation)                | permanent |
| `Unavailable`   | A `5xx`, a timeout or a refused connection: the forge or the network path to it is having issues | temporary |

A **temporary** failure is retried with backoff: 30 seconds, doubling each time up to 10 minutes. If it is still failing
when the retry window closes (`--forge-retry-window`, `1h` by default; `config.forgeRetryWindow` in the chart), patchy
stops. A **permanent** failure stops at once, because retrying cannot fix it.

Once patchy stops, it makes no more requests for that step until someone retries it. Nothing loops in the background,
and no work runs again just to hit the same error.

## Where the error shows

The finding keeps its phase. It does not fail or expire while it waits, and it gains:

- `status.forgeErrors`: one entry per failing operation, with GitHub's message (including the rule a ruleset violation
  broke), the reason, a hint saying what to change, the attempts so far, and either `retryAt` (patchy will try again by
  itself) or `stalledAt` (it waits for a retry);
- `Stalled=True` among its conditions, with the stopped operation's reason and hint;
- a `ForgeError` event on each failure (`kubectl describe finding <name>`, or the Remediation or Repository);
- on the [status page](status-page.md), a **Couldn't …** note under the finding's header with GitHub's words and the
  hint (red once patchy stops retrying), in the same layout as a failed finding's note, and a **Stalled** pill in the
  findings list;
- in [`patchy describe finding`](cli.md), a **Problem: Couldn't …** section with the same wording;
- on the tracking issue, a one-time comment when the fetch, the push or the pull request stops, with what to fix and how
  to retry. The tracking issue's own failures cannot be posted there; they show on the status page and in the CLI.

| Operation                                          | Recorded on                          | Finding waits in  |
| -------------------------------------------------- | ------------------------------------ | ----------------- |
| fetch the repository                               | the Repository, mirrored to Finding  | `Enhanced`        |
| open the tracking issue, update the tracking issue | the Finding                          | its current phase |
| resolve the alerts                                 | the Finding                          | `Dismissed`       |
| push the fix, open the pull request                | the Remediation, mirrored to Finding | `Remediating`     |

## Retrying

Fix the cause, then retry the finding: the **Retry** button on the status page, or

```sh
patchy retry finding <name>
```

Retry is the same action that recovers a `Failed` finding, and it needs the same `retry` RBAC verb. It is offered while
a forge operation has stopped, whatever the phase. It resumes only the step that stopped:

- **Push or pull request.** The agent already produced the fix. patchy keeps the change after the agent Job finishes (in
  the `<remediation>-publish` ConfigMap, or the [run archive](../deployment/archival.md) when the change is too large),
  and remembers the commit once GitHub has it. The retry points the branch at that commit, or uploads the change again
  if GitHub has dropped it, then opens the pull request. The agent does not run again. A run waiting to push does not
  hold one of the `maxConcurrentRemediations` slots, so it never blocks the queue.
- **Repository fetch.** The investigation gate hands the retry on to the Repository, which resolves and downloads it
  again; the gate then opens the investigation.
- **Tracking issue or alert write-back.** The integration-controller runs the step again on its next pass.

If the step fails again, a new run of attempts starts: a permanent failure stops at once, a temporary one gets a fresh
retry window.

Closing the tracking issue while a push waits hands the finding off as usual, and the waiting run is abandoned.

## Common causes

- **A ruleset blocks `patchy/*` branches.** GitHub answers the branch creation with `Repository rule violations found`.
  Add the patchy App to the ruleset's bypass list, or exclude `patchy/**` from its target branches.
- **The App lacks a permission.** Pushing needs `contents: write`, pull requests need `pull requests: write`, and
  tracking issues need `issues: write`. Change the App's permissions, then accept the new permissions on each
  installation.
- **The App is not installed on the repository.** Add the repository to the installation (or install the App on the
  organisation).
- **The repository is archived.** Unarchive it and retry, or close the tracking issue to hand the finding off.

## Outside a finding

Some forge requests run where there is no finding to record onto: the work of an Integration, or of a backfill. Those
report their problems on the object that did the work, in the same shape and the same words as a finding's:

- on the [status page](status-page.md#configuration), in a note on the Integration's card in the configuration view,
  which also feeds the health summary at the top;
- in [`patchy describe integration`](cli.md) and `patchy describe backfillrequest`, as **Problem: …** sections.

When a request fails for many objects at once (every repository a backfill could not list, say), patchy does not write
one record per object. Status holds a summary instead: one entry per operation and reason, with how many objects failed,
the first message, and up to ten of their names. It stays the same size at fifteen thousand repositories as at fifteen.
The controller still logs one line per object, and records one `ForgeError` warning event per kind of failure.

| Work                                                | Recorded on                                               | What happens                                                                                                                |
| --------------------------------------------------- | --------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------- |
| fetching the alert a webhook delivery names         | the Integration's events, then a recovery BackfillRequest | retried three times in the controller, then the repository is backfilled                                                    |
| the failed-delivery sweep                           | the Integration (`status.redelivery.error`)               | the sweep runs again at the Integration's next check                                                                        |
| a backfill listing a repository's alerts            | the BackfillRequest (`status.skipped`)                    | a permanent failure skips the repository and the walk goes on; a temporary one retries the walk                             |
| the demo reset deleting issues and reopening alerts | the Integration (`status.reset`)                          | a temporary failure retries the whole reset within the retry window; what is left is reported and needs cleaning up by hand |

### Webhook alert fetches

The receiver fetches each delivered alert from the API after it has accepted the delivery, so GitHub never sends one
whose fetch failed again. A temporary failure is retried three times, 30 seconds and a minute apart. After that, or at
once for a permanent failure, the controller records a `ForgeError` warning event on the Integration and files a
recovery backfill for the repository, which lists the lost alert and reports what it cannot list like any backfill. See
[When an alert cannot be fetched](../integrations/sources/github.md#when-an-alert-cannot-be-fetched). Nothing is written
to the Integration per delivery.

### Backfills

A backfill walks many repositories, and one it cannot list no longer stops the rest. When GitHub refuses a repository's
listing for a reason retrying cannot fix (the App lacks `security events: read` or `secret scanning alerts: read`, the
repository is gone, scanning is turned off), the walk skips it and carries on. The request completes with what it could
list, and `status.skipped` says what it skipped and why; the status page shows it amber. A request that names exact
repositories and could list none of them fails instead.

A temporary failure (a `5xx`, a timeout) ends the walk, which is retried whole with backoff, up to five walks. A rate
limit holds the request until it lifts without spending a walk. A refused credential (`Unauthorized`) fails the request
at once. Fix the cause, then request the backfill again.

### Demo reset

The [demo reset](../deployment/dev-fake.md#the-demo-loop-replay-and-reset) deletes every finding's tracking issue and
reopens the alerts patchy dismissed before it wipes the cluster. One issue it cannot delete no longer leaves the reset
retrying forever with nothing on its status.

- An issue or alert that is already gone (`404`) counts as cleaned up.
- A temporary failure keeps the findings and retries the whole cleanup with backoff (30 seconds, doubling up to 10
  minutes) until the retry window, counted from the first attempt, closes. `status.reset.retrying` holds the last
  attempt's failures and `status.reset.retryAt` the next attempt.
- A rate limit holds the reset until it lifts, without spending an attempt.
- A permanent failure (the credential may not delete or close the issue, say), and a temporary one still failing when
  the window closes, is left over: the reset finishes without it. `status.reset.leftOver` names up to ten of those
  objects per reason (`acme/api#12`, `acme/api alert 7`), the Integration gets a `ForgeError` warning event, and the
  user menu and the configuration view say what was left. The reset has removed the findings that pointed at them, so
  clean them up by hand.

`status.resetAt` echoes `spec.reset.at` once the reset has finished.
