# integration-controller

The single internet-facing entry point, driven by `Integration` custom resources. It does two kinds of work.

Inbound, it validates provider webhooks and ingests scanner alerts into `Finding` resources, including accumulation and
duplicate merge. The webhook routes are:

- `POST /github/webhooks` (per-Integration HMAC secrets)
- `POST /google-cloud/webhooks` (Pub/Sub-signed OIDC tokens)
- `POST /wiz/webhooks` (per-Integration bearer tokens)
- `POST /generic/<name>/webhooks` (each generic Integration's own HMAC secret)

Outbound, it projects Findings to their tracking issues (body, labels, enrichment and report comments). It also applies
human signals back onto Findings: issue close and reopen, `/approve` comments, and PR merge or close. It holds no GitHub
credential itself. The credentials live in the Secrets your Integrations reference, and it reads them when it needs
them.

```sh
integration-controller serve --namespace patchy --accumulation-window 1h
```

## Flags

The [shared flags](index.md#shared-flags), plus:

| Flag                              | Env                                    | Default                | Purpose                                                                                                                                                                                 |
| --------------------------------- | -------------------------------------- | ---------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--accumulation-window`           | `PATCHY_ACCUMULATION_WINDOW`           | `1h`                   | How long alerts of one finding family accumulate into a single Finding                                                                                                                  |
| `--projection-concurrency`        | `PATCHY_PROJECTION_CONCURRENCY`        | `2`                    | Findings projected to tracking issues in parallel (each projection may spend GitHub requests)                                                                                           |
| `--github-write-interval`         | `PATCHY_GITHUB_WRITE_INTERVAL`         | `1s`                   | Least time between two GitHub requests that create content from one App installation or token; `0s` turns it off. See [GitHub rate limits](#github-rate-limits)                         |
| `--github-writes-per-hour`        | `PATCHY_GITHUB_WRITES_PER_HOUR`        | `450`                  | Most GitHub requests that create content from one App installation or token in any hour; `0` turns it off                                                                               |
| `--forge-retry-window`            | `PATCHY_FORGE_RETRY_WINDOW`            | `1h`                   | How long a tracking-issue or alert write-back failing for a temporary reason is retried before it waits for a human retry. See [Forge errors](../operate/forge-errors.md)               |
| `--internal-addr`                 | `PATCHY_INTERNAL_ADDR`                 | none (off)             | Listen address of the in-cluster [repository-access](#the-repository-access-endpoint) and [GitHub-user](#the-github-user-endpoints) endpoints; the deployments use `:9792`              |
| `--status-server-service-account` | `PATCHY_STATUS_SERVER_SERVICE_ACCOUNT` | `patchy-status-server` | The one ServiceAccount, in `--namespace`, whose token the internal endpoints accept                                                                                                     |
| `--backfill-request-ttl`          | `PATCHY_BACKFILL_REQUEST_TTL`          | `168h`                 | How long a finished or undecided [BackfillRequest](../integrations/sources/github.md#the-manual-backfill) is kept. It must outlast the status server's `--repository-backfill-cooldown` |

## The webhook receiver

There is one route per provider on `--listen-addr`. Each route authenticates the request on the provider's own terms
before it does anything else:

- `POST /github/webhooks` validates `X-Hub-Signature-256` (constant-time HMAC) against the `webhookSecret` of every
  configured github Integration.
- `POST /google-cloud/webhooks` validates the OIDC token that a Pub/Sub push signs, against the SCC Integration's
  audience and service account.
- `POST /wiz/webhooks` validates the bearer token against every wiz Integration's `webhookToken` (also constant-time).
- `POST /generic/{name}/webhooks` is the exception to one route per provider. This wildcard route serves every generic
  Integration. It validates `X-Patchy-Signature-256` against **only** the named Integration's `webhookSecret`, never
  against every candidate. So one integration's secret cannot admit a delivery addressed to another.

All of them answer the same way:

| Response | Meaning                                                        |
| -------- | -------------------------------------------------------------- |
| `202`    | Accepted and queued (duplicates by delivery ID also get `202`) |
| `204`    | `ping`                                                         |
| `401`    | No Integration's webhook secret matched the signature          |
| `503`    | The internal delivery queue is full; the delivery is dropped   |

GitHub does not retry a `503` (or any failed delivery) on its own. Enable
[`spec.github.redelivery`](../integrations/sources/github.md#the-failed-delivery-sweep) on the Integration to sweep the
delivery log for anything that never got a `2xx`. Other senders redeliver on their own terms.

Bodies are capped at 25 MiB (GitHub's own limit). Delivery IDs are deduplicated over a window of the last 1024 IDs, and
each is remembered for at most 5 minutes. A lost delivery never loses pipeline progress. The reconcile loops do the
retrying, and the webhook path only carries ingestion and human signals.

## The repository-access endpoint

The status page's [repositories view](../operate/status-page.md#my-repositories) needs to know whether patchy can read a
repository it has never seen. Only this controller holds the Integrations' GitHub credentials, so it answers the
question. `POST /internal/v1/repository-access` runs on its own listener, `--internal-addr`, and never on the
internet-facing webhook port. With `--internal-addr` empty the listener does not start.

Only the status server may call it:

- **The caller's token is checked.** The status server sends a projected ServiceAccount token in
  `X-Patchy-Caller-Token`. The controller checks it with a TokenReview: the audience must be
  `patchy-integration-controller`, and the identity must be `--status-server-service-account` in the controller's own
  namespace. Results are cached for about a minute, denials included. So the controller needs `create` on `tokenreviews`
  (a ClusterRole, because TokenReview is cluster-scoped).
- **A NetworkPolicy limits the sender.** Port 9792 accepts connections from the status server's pods only. See
  [Deploying](https://github.com/bitwise-media-group/patchy/blob/main/deploy/README.md).

For each repository it tries every github Integration that is not suspended and has code or secret scanning alerts
turned on. With an App credential it first looks up the App's installation on the repository; a `404` means the App is
not installed. It then lists one open code scanning alert
(`GET /repos/{owner}/{repo}/code-scanning/alerts?state=open&per_page=1`), and the secret scanning equivalent when that
capability is on. GitHub's answer tells it whether the permission is missing or Advanced Security is off. Each answer is
cached for five minutes per Integration and repository, whether it was good or bad, and for 30 seconds after a temporary
error. So a busy page costs GitHub at most one or two requests per repository every five minutes.

It also finds the `Forge` that covers the repository. For an App credential it reads the installation's `contents`
permission, so the page can warn when patchy could not push a remediation branch. A PAT reports `unknown`. This needs
read access to `forges`.

## The GitHub-user endpoints

The status page's optional [Connect GitHub](../integrations/sources/github.md#connect-github) link needs the GitHub
App's client secret, which only this controller reads. So every call behind the link comes here, on the same internal
listener, with the same caller token and the same NetworkPolicy as the repository-access endpoint:

| Route                                                | Does                                                                                               |
| ---------------------------------------------------- | -------------------------------------------------------------------------------------------------- |
| `POST /internal/v1/github-user/exchange`             | Exchanges the authorization code (with its PKCE verifier) for the user's token pair                |
| `POST /internal/v1/github-user/refresh`              | Refreshes an expired access token with the single-use refresh token                                |
| `POST /internal/v1/github-user/repositories`         | Lists the repositories the user is admin or maintain on, across the App installations they can see |
| `POST /internal/v1/github-user/authorize-repository` | Reports the user's role on one repository, together with the Integration's alert access to it      |

They act only through a github Integration that sets `spec.github.userAuthorization` and is not suspended, and through
that Integration's base URL and proxy. User tokens travel in request and response bodies only; the controller never logs
or stores them.

## Behavior

- **Ingestion**: scanner deliveries go through the matching [`pkg/source` handler](../extending.md), which normalizes
  them into findings. A first alert creates a Finding at `Opened`. Later alerts of the same advisory family against the
  same repository fold into that Finding until the accumulation window closes. The `AccumulationComplete` condition
  tracks this. Accumulation runs at the same time as enhancement, so it is a condition and not a phase. Alerts after the
  window closes open a new Finding.
- **Projection**: a Finding reconciler renders each Finding to its tracking issue. That covers the templated body, the
  [projected labels](../concepts/issue-labels.md), enrichments and investigation reports as comments, and the issue's
  open or closed state. Projection is one-way only.
- **GitHub rate limits**: see [below](#github-rate-limits).
- **Human signals**: these are issue close (`→ HandedOff`), issue reopen (`Dismissed → HandedOff`), accepted `/approve`
  comments (recorded on `spec.approval`), and `pull_request` webhooks on `patchy/<finding>` branches. A merged pull
  request moves the finding `InReview → Remediated`. A pull request closed without merging moves it `→ Failed`.
- **Credential revalidation**: an Integration reconciler validates each Integration's referenced Secret on its
  `spec.interval` and maintains its `Ready` condition. On a github Integration with `spec.github.userAuthorization` it
  also maintains `UserAuthorizationReady`: an App credential, a `clientSecret` in the Secret, and a client ID that
  matches the App's own.
- **Backfill**: a BackfillRequest reconciler walks each
  [BackfillRequest](../integrations/sources/github.md#the-manual-backfill) through its Integration's credential, one at
  a time, so walks never overlap. It is the single writer of the request's status. A request filed with
  `spec.via: requested` waits in `AwaitingApproval` for an operator's `spec.decision`. A request whose Integration is
  suspended or not `Ready` is held without spending an attempt; a failing walk retries up to five times, backing off
  from one minute to 30, and a rate limit is waited out without spending one. A repository the forge refuses to list is
  skipped and reported in `status.skipped`. Finished and undecided requests are deleted after `--backfill-request-ttl`
  (recovery requests after at most a day). It needs `get`, `list`, `watch`, `create` (for the
  [recovery requests](../integrations/sources/github.md#when-an-alert-cannot-be-fetched)) and `delete` on
  `backfillrequests` and `update` on `backfillrequests/status`.

## Forge errors

A tracking-issue write or an alert write-back that fails for any reason other than a rate limit is recorded on the
Finding's `status.forgeErrors` (operation "open the tracking issue", "update the tracking issue" or "resolve the
alerts") with GitHub's error and what to fix, and a `ForgeError` event. A temporary failure is retried with backoff for
`--forge-retry-window`; a permanent one (issues turned off, the App not installed, a missing permission) stops at once.
A stopped step makes no more requests until someone retries the finding. Each step is held on its own, so a broken
tracking issue does not stop the alert write-back, or the other way round. Assigning the owners is best-effort: an owner
GitHub will not assign is logged and skipped.

This controller also announces, once per stall, a stalled fetch, push or pull request on the finding's tracking issue,
with what to fix and how to retry. See [Forge errors](../operate/forge-errors.md).

Its other forge work has no finding to record onto, and reports on the object that did it instead, as one summary per
operation and reason: a delivered alert it could not fetch files a recovery `BackfillRequest` and a `ForgeError` event
on the Integration; a backfill records the repositories it skipped in `status.skipped`; the demo reset records what it
could not clean up in the Integration's `status.reset`. The demo reset retries a temporary failure for
`--forge-retry-window` too. See [Forge errors](../operate/forge-errors.md#outside-a-finding).

## GitHub rate limits

GitHub's
[secondary rate limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits)
cap the requests that create content (issues, comments, labels, alert dismissals, pushes and pull requests) at about 80
a minute and 500 an hour for one App installation or token. A breach blocks that installation for up to an hour, and the
block stops every other write that shares it, such as remediation pull requests. patchy guards against this in two ways,
here and in the [remediation-controller](remediation-controller.md):

- **Pacing.** Every App installation or token a controller uses shares one pace across the whole process: at least
  `--github-write-interval` between two writes, and at most `--github-writes-per-hour` in any hour. Reads are not paced.
  A write whose turn is more than a minute away is not held: the finding is requeued for that turn instead. A bulk
  import therefore becomes a steady trickle of issues rather than a burst. The pace applies in each controller
  separately, so keep it under GitHub's guidance with room for the other one.
- **Waiting out a limit.** When GitHub still reports a limit, its `Retry-After` (or, for the primary limit, the
  `x-ratelimit-reset` time) is recorded for the installation. Until then the installation's requests fail inside the
  process without reaching GitHub, and the finding is requeued for the moment the limit lifts, plus up to 30 seconds of
  jitter so the waiting findings do not all retry at once. While it waits, the Finding's `status.rateLimit` says what is
  held (opening or updating the tracking issue, or resolving the alerts), by which kind of limit, and `until` when; the
  status page shows it on the finding's tracking-issue card. It is cleared once a projection pass gets through. Each
  wait also records a `RateLimited` event (`kubectl describe finding <name>`).
