# Finding lifecycle

The `Finding` custom resource is the authoritative state machine for one security finding. `api/v1alpha1` defines the
phases and the table of legal transitions (`transitions.go`). `SetPhase` refuses an illegal move, so a controller cannot
invent a transition by accident. This page is the one reference for phases, verdict routing, retry, recheck and
expedite. Other pages link here instead of repeating it. Labels on the tracking issue are a one-way projection of this
state. See [Issue labels](issue-labels.md).

## Phases

On the happy path, `Finding.status.phase` moves through
`Opened → Enhanced → Investigating → Queued → Remediating → InReview → Remediated`. `AwaitingApproval` comes before
`Queued` when a human must approve. `Dismissed`, `HandedOff` and `Failed` are the other terminal phases. `Queued` is a
real phase. Remediation runs in priority order with a limit on how many run at once, so you can see findings waiting for
a slot. The colours match the status page: amber needs a person, red has failed, and soil marks a new finding or one
closed without a change.

| Phase                                                        | Meaning                                                                                                      |
| ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------ |
| <span class="pt-pill pt-pill--soil">Opened</span>            | Ingested from the first alert; accumulating, awaiting enhancement                                            |
| <span class="pt-pill pt-pill--seedling">Enhanced</span>      | The enhancer chain ran; ownership and infrastructure context recorded                                        |
| <span class="pt-pill pt-pill--seedling">Investigating</span> | An `Investigation` child exists (creating the child is the lease); the analysis Job runs                     |
| <span class="pt-pill pt-pill--amber">AwaitingApproval</span> | Verdict is `remediate` but below the confidence threshold, held for a breaking change, or a leaked secret    |
| <span class="pt-pill pt-pill--seedling">Queued</span>        | Admitted to the remediation queue; waiting for a priority-ordered slot                                       |
| <span class="pt-pill pt-pill--seedling">Remediating</span>   | A `Remediation` child holds a slot; the remediation Job runs                                                 |
| <span class="pt-pill pt-pill--seedling">InReview</span>      | Branch pushed, pull request open; humans review                                                              |
| <span class="pt-pill">Remediated</span>                      | Pull request merged. **Terminal**                                                                            |
| <span class="pt-pill pt-pill--red">Failed</span>             | Attempts exhausted, a fatal stage outcome, or the PR closed unmerged. **Terminal**, retryable                |
| <span class="pt-pill pt-pill--soil">Dismissed</span>         | Verdict `ignore`: alerts dismissed, issue closed. **Terminal**, revivable                                    |
| <span class="pt-pill pt-pill--amber">HandedOff</span>        | Verdict `manual`, no repository, an unsafe remediation, or a human closed the issue. **Terminal**, revivable |

Entering a terminal phase sets `status.completedAt`, which starts the
[finding TTL](../configuration/remediation-controller.md). The TTL is 14 days by default, and the `FindingRollup`
objects keep the statistics after deletion. A finding can leave every terminal phase except `Remediated`. Leaving clears
`completedAt` and cancels the TTL:

- **Dismissed → HandedOff** when someone reopens the tracking issue.
- **HandedOff → Queued** on an approval newer than the finding's completion.
- **HandedOff → Enhanced** on a human [recheck](#recheck) of a finding handed off for want of a repository.
- **Failed → Enhanced** or **Failed → Queued** on a human [retry](#retry).

## Verdict routing

When the analysis Job completes, the investigation-controller writes the summary to `Finding.status.investigation`. It
works out the 0–100 scheduling priority from the ratings, and routes the finding by its verdict:

| Verdict                                                           | Finding moves to                                                        |
| ----------------------------------------------------------------- | ----------------------------------------------------------------------- |
| `ignore` (false positive)                                         | `Dismissed`: the accumulated alerts are dismissed and the issue closed  |
| `manual`                                                          | `HandedOff`: the repository owners take over; an approval can revive it |
| `remediate`, confidence below the threshold, or a breaking change | `AwaitingApproval`                                                      |
| `remediate`, confidence at or above the threshold (0.75)          | `Queued`                                                                |
| Stage outcome not `ok`                                            | `Enhanced` to retry while attempts remain, then `Failed`                |

A leaked secret (a finding with `spec.category: secret`, from
[GitHub secret scanning](../integrations/sources/github.md#secret-scanning)) routes more cautiously, because its real
fix is rotating the credential, which no pull request can do:

| Secret verdict                      | Finding moves to                                                               |
| ----------------------------------- | ------------------------------------------------------------------------------ |
| `ignore`, at or above the threshold | `Dismissed`: the alerts are resolved with the agent's `dismiss_reason`         |
| `ignore`, below the threshold       | `HandedOff`: a human decides whether the credential is live                    |
| `remediate`, however confident      | `AwaitingApproval` with the `secretRotation` hold; approval opens a cleanup PR |
| `manual`                            | `HandedOff`                                                                    |

A partial report is never trusted. The outcomes other than `ok` (`runtime_error`, `timeout`, `budget_exceeded`,
`report_missing`, `report_invalid`) always retry or fail. They never route on whatever frontmatter survived. The
threshold and attempt count are investigation-controller flags. See
[investigation-controller](../configuration/investigation-controller.md).

## Legal transitions

A move to the same phase is always legal and does nothing. `SetPhase` refuses every move not shown below.

```mermaid
stateDiagram-v2
    [*] --> Opened : integration
    Opened --> Enhanced : context
    Enhanced --> Investigating : investigation (lease)
    Enhanced --> HandedOff : no repository
    Investigating --> Enhanced : retry revert
    Investigating --> Queued : verdict remediate, confident
    Investigating --> AwaitingApproval : low confidence / breaking hold
    Investigating --> Dismissed : verdict ignore
    Investigating --> HandedOff : verdict manual
    Investigating --> Failed : attempts exhausted
    AwaitingApproval --> Queued : approval
    Queued --> Remediating : scheduler grant
    Remediating --> Queued : retry re-queue
    Remediating --> InReview : branch pushed, PR open
    Remediating --> HandedOff : not safely fixable
    Remediating --> Failed : attempts exhausted
    InReview --> Remediated : PR merged
    InReview --> Failed : PR closed unmerged
    Dismissed --> HandedOff : issue reopened
    HandedOff --> Queued : approval revival
    HandedOff --> Enhanced : recheck
    Failed --> Enhanced : retry (investigation)
    Failed --> Queued : retry (remediation)
    Remediated --> [*]
```

Every non-terminal phase also has an edge to `HandedOff`, written by the integration-controller when a human closes the
tracking issue. A person can always take a finding out of the machine's hands.

Each controller owns its own edges. Grouped by writer:

### integration-controller

| From             | To           | Trigger                                            |
| ---------------- | ------------ | -------------------------------------------------- |
| _(new)_          | `Opened`     | First alert of an advisory family for a repository |
| `InReview`       | `Remediated` | `pull_request` webhook: merged                     |
| `InReview`       | `Failed`     | `pull_request` webhook: closed unmerged            |
| `Dismissed`      | `HandedOff`  | A human reopened the tracking issue                |
| any non-terminal | `HandedOff`  | A human closed the tracking issue                  |

### context-controller

| From        | To         | Trigger                                                                |
| ----------- | ---------- | ---------------------------------------------------------------------- |
| `Opened`    | `Enhanced` | The enhancer chain completed                                           |
| `HandedOff` | `Enhanced` | `spec.recheck` newer than the completion; the enhancer chain ran again |

### investigation-controller

| From            | To                 | Trigger                                                                     |
| --------------- | ------------------ | --------------------------------------------------------------------------- |
| `Enhanced`      | `Investigating`    | The gate admits it (accumulation closed, minimum age); `Investigation` made |
| `Enhanced`      | `HandedOff`        | The gate finds no repository (`ForgeResolved: False`, `NoRepository`)       |
| `Investigating` | `Enhanced`         | Recoverable Job failure with attempts left                                  |
| `Investigating` | `Queued`           | Verdict `remediate`, confident                                              |
| `Investigating` | `AwaitingApproval` | Verdict `remediate`, below the threshold, a breaking change, or a secret    |
| `Investigating` | `Dismissed`        | Verdict `ignore` (for a secret, only at or above the threshold)             |
| `Investigating` | `HandedOff`        | Verdict `manual`, or a secret's `ignore` below the threshold                |
| `Investigating` | `Failed`           | Attempts exhausted                                                          |
| `Failed`        | `Enhanced`         | Human retry of a failed investigation                                       |

### remediation-controller

| From               | To            | Trigger                                       |
| ------------------ | ------------- | --------------------------------------------- |
| `AwaitingApproval` | `Queued`      | `spec.approval` accepted                      |
| `HandedOff`        | `Queued`      | `spec.approval` newer than the completion     |
| `Failed`           | `Queued`      | Human retry of a failed remediation or review |
| `Queued`           | `Remediating` | The priority scheduler grants a slot          |
| `Remediating`      | `Queued`      | Recoverable failure, re-queued                |
| `Remediating`      | `InReview`    | Branch pushed, pull request opened            |
| `Remediating`      | `HandedOff`   | The agent reports no safe fix                 |
| `Remediating`      | `Failed`      | Attempts exhausted                            |

Each trigger has one writer. `HandedOff` is the only phase with several writers. A stage's own verdict moves a finding
there from the controller that ran the stage. A human closing the issue moves it there from the integration-controller.

## Human actions

People act on a finding by writing its **spec**, never its status. The controller that owns the matching edge sees the
change and makes the transition. So the edge keeps its one writer, whichever tool the human used: the `/approve` issue
comment, the [status page](../operate/status-page.md), or the [patchy CLI](../operate/cli.md). Each action is a custom
RBAC verb on `findings.patchy.bitwisemedia.uk`.

| Action   | Spec field      | Available when                    | Effect                                                                |
| -------- | --------------- | --------------------------------- | --------------------------------------------------------------------- |
| Approve  | `spec.approval` | `AwaitingApproval` or `HandedOff` | Releases the hold, or revives a handed-off finding into the queue     |
| Retry    | `spec.retry`    | `Failed`, or any phase `Stalled`  | Recovers the finding, or resumes the forge step that stopped          |
| Recheck  | `spec.recheck`  | `HandedOff` with no repository    | Looks for the repository again, or takes one a human names            |
| Expedite | `spec.expedite` | any phase up to `Queued`          | Skips the waiting stages and jumps both queues for the finding's life |
| Suspend  | `spec.suspend`  | any non-terminal phase            | Pauses pipeline progress until cleared                                |
| Resume   | `spec.suspend`  | a suspended finding               | Lifts the pause                                                       |

### Approve

An `/approve` comment on the tracking issue, the status page's **Approve** button and `patchy approve` all write the
same `spec.approval` record (who, when, an optional note). The remediation-controller's spawner then drives
`AwaitingApproval → Queued`, or `HandedOff → Queued` when the approval is newer than the finding's completion. The first
approval wins, with one exception. On a handed-off finding, an approval recorded before the finding completed can never
revive it, so a new approval replaces it.

Reviving a handed-off finding re-queues its remediation, which needs a repository and an investigation to work from.
Approve is therefore only offered on a hand-off that has both. A finding handed off because no repository was identified
takes a [recheck](#recheck) instead.

### Retry

A retry recovers a `Failed` finding to the recoverable state immediately before the failure. A failed investigation
reverts to `Enhanced`, and the investigation gate opens the next attempt. A failed remediation, or a pull request closed
without merging, re-queues to `Queued`, and the remediation spawner creates the next attempt. The recovery uses up the
retry and sets the `Retried` condition. If the finding fails again, it needs another retry.

A retry also resumes a [forge operation patchy stopped retrying](../operate/forge-errors.md): fetching the repository,
writing the tracking issue or the alert verdict, or pushing the fix and opening its pull request. Such a finding keeps
its phase with `Stalled=True` rather than failing, and the retry runs only the step that stopped. A retry made after the
stall resumes it; the step stalling again stamps a later `stalledAt`, which the same retry cannot resume.

### Recheck

A finding with no repository can never be investigated, so the investigation gate hands it off (`ForgeResolved: False`,
reason `NoRepository`). That is usually a cloud finding whose resource carries no ownership labels for an enhancer to
resolve a repository from. Recheck is for that hand-off alone. The status page's **Recheck** button and
`patchy recheck finding` write `spec.recheck` (who, when, and optionally a repository). The context-controller then:

1. Writes the repository the human named, if any, onto `spec.repository`. It takes precedence over anything an enhancer
   resolves. `spec.repository` is still set at most once: a user can reach it only through a recheck, and only while it
   is unset.
2. Runs the enhancer chain again, which may resolve a repository if none was named. A resource labelled since the
   hand-off will now resolve.
3. Moves the finding `HandedOff → Enhanced` and sets the `Rechecked` condition.

From `Enhanced` the gate decides as it always does. A finding with a repository goes on to Forge resolution and a fresh
investigation. A named repository that no `Forge` covers parks the finding at `Enhanced` with `NoForgeMatch` until one
does. A finding still without a repository is handed off again, and can be rechecked again later.

### Expedite

Expedite marks the finding urgent for the rest of its life. The investigation gate skips the accumulation window and the
minimum-age wait. Both schedulers rank the finding's runs ahead of all work that is not expedited. Expedite does not
bypass an `AwaitingApproval` hold, which still needs Approve. A run already in progress gains nothing from it, so it is
not offered from `Remediating` onwards.

## Suspending patchy as a whole

Suspend and Resume above pause one finding. To pause everything in the namespace at once, before an upgrade, while a
forge is having an incident, or when a spending limit is reached, suspend the **Pipeline** instead. The status page's
configuration view, `patchy suspend all` and `patchy resume all` all write the same switch: a namespaced `Pipeline`
resource named `patchy`, which they create the first time someone suspends. A namespace without one runs normally.

While `spec.suspend` is set:

- **Still happening.** Scanner deliveries are recorded as findings, so nothing is missed. A GitHub code-scanning or
  secret-scanning delivery would normally be fetched from GitHub first. Instead its repository is filed for a recovery
  backfill, which lists the alert once patchy resumes. Human actions and issue or pull-request signals are recorded as
  usual. Agent Jobs that were already running finish, and their transcripts are collected and archived.
- **Waiting.** No phase moves forward: no enrichment, no investigation gate, no grants from either scheduler, no new
  agent Jobs and no remediation admission. Nothing calls a forge or a model provider: no repository downloads, no pushes
  or pull requests, no issue projection, no alert write-back, no delivery sweeps and no demo reset. A run that finishes
  during the suspension keeps its verdict on the run (the `ResultHeld` condition) and applies it on resume. Its push and
  pull request wait too.
- **On resume.** Every held object is woken at once, and the queues keep their order and priorities. The waiting periods
  leave out the paused time. These are the accumulation window, the minimum age, queue aging, and the forge retry window
  and backoff. So a long suspension neither closes windows early nor stalls a forge step that was still being retried.
  GitHub's own rate-limit deadlines are real clocks and are not shifted.

Suspending needs the `suspend` verb on `pipelines.patchy.bitwisemedia.uk` and resuming needs `resume`. Those are
separate grants from the same verbs on findings. The admission policy enforces both for every client, including deleting
a suspended Pipeline, which also resumes. The remediation-controller records each suspension in `status.pauses` and
emits an Event. It also exports `patchy_pipeline_suspended` (1 while suspended) and `patchy_pipeline_suspended_seconds`,
so a suspension left on can be alerted on.

## Conditions

Facts that are not phases are stored in `status.conditions`. Accumulation is the important one. Alerts keep folding into
a Finding **while** enhancement runs, so the close of the window cannot be a phase.

| Condition              | On                                                     | Meaning                                                                                                      |
| ---------------------- | ------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------ |
| `Ready`                | every kind                                             | The summary condition                                                                                        |
| `Stalled`              | every kind                                             | Cannot progress without operator action: an oversized artifact, or a forge operation waiting for a retry     |
| `AccumulationComplete` | Finding                                                | The accumulation window closed; the gate may admit                                                           |
| `ContextEnhanced`      | Finding                                                | The enhancer chain ran                                                                                       |
| `Investigated`         | Finding                                                | Analysis completed; the reason carries the verdict                                                           |
| `Approved`             | Finding                                                | A `spec.approval` was accepted                                                                               |
| `Retried`              | Finding                                                | A `spec.retry` was consumed; the message names the requester                                                 |
| `Rechecked`            | Finding                                                | A `spec.recheck` was consumed; the message names the requester and any repository they named                 |
| `ForgeResolved`        | Finding                                                | The repository resolved to exactly one Forge (`False` reasons: `NoRepository`, `NoForgeMatch`, `Ambiguous`)  |
| `RolledUp<Scope>`      | Finding                                                | Rollup accounting, one per scope (`Total`, `Repository`, `Harness`, `Model`): exactly-once, finalizer-backed |
| `Complete`             | Investigation, Remediation, Evaluation, EvaluationUnit | The stage or unit settled; the reason carries the outcome                                                    |
| `UnitsCreated`         | Evaluation                                             | Every child `EvaluationUnit` exists                                                                          |

Findings parked with `ForgeResolved: False` are re-queued automatically when `Forge` resources change. The
[Evaluation](evaluation.md) kinds have their own local phases and are never part of the Finding transition table.

## Watching it

```sh
kubectl get findings -n patchy -w                   # phase, severity, priority, verdict, live
kubectl get investigations                          # per-attempt analysis children (short name: inv)
kubectl get remediations                            # per-attempt remediation children (rem)
kubectl get findingrollups                          # the all-time statistics (fr)
kubectl describe finding <name>                     # conditions, phase log, enrichments, attempts
kubectl get patchy -n patchy                        # every patchy kind, one shot
```

Machine metadata that used to live on issue labels (alert numbers, accumulation state, confidence, budgets, attempt
counts, per-stage token and cost accounting) lives on these resources and nowhere else.
