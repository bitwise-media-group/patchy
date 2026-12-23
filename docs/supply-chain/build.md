# Building images and Flux manifests

`patchy build` is the counterpart of [`patchy mirror`](mirror.md) for code you write yourself. It builds the Dockerfiles
and Flux manifest directories listed in the config's `build:` block and scans them before anything is pushed. Then it
publishes them to every configured registry as `<registry.url>/<repository>:<tag>`, and signs them. It uses the same
[registries and signing](index.md#registries), the same scanners and the same [allowlist rules](scanning.md) as the
mirror.

For every flag, see the [command reference](../cli/patchy_build.md).

## The `build:` block

```yaml
registries:
  - name: ghcr
    url: ghcr.io/acme

build:
  architectures: [amd64, arm64] # default for image entries; amd64 means linux/amd64
  parallel: 4 # entries built at once (default 1; 0 means all); see Parallel builds
  cache: # default buildx cache for image entries; see Caching
    from: ["type=registry,ref=ghcr.io/acme/cache/${PATCHY_ENTRY}:main"]
  tags: # default for every entry; an entry's own list replaces it
    - "${VERSION}-${CHANNEL:-edge}.${PATCHY_TIMESTAMP}.g${GITHUB_SHA:0:7}"
    - "sha-${GITHUB_SHA}"
  images:
    - name: controller # identity: CLI selection, results, the allowlist file
      repository: platform/controller # published as ghcr.io/acme/platform/controller:<tag>
      dockerfile: Dockerfile.controller # default <context>/Dockerfile
      context: .
      target: runtime # optional build stage
      args: { GO_VERSION: "1.27" } # values ${ENV}-expanded, key case preserved
      secrets: # BuildKit secret mounts; patchy only ever sees where the value lives
        - id: npm_token # RUN --mount=type=secret,id=npm_token
          env: NPM_TOKEN # an environment variable docker reads (a name, never expanded)
        - id: npmrc
          src: "${RUNNER_TEMP}/.npmrc" # a file; ${ENV}-expanded, relative to the working directory
        - id: sentry
          env: SENTRY_AUTH_TOKEN
          optional: true # absent: not mounted, with a note
      scan:
        failOn: [CRITICAL]
        allowlist: { generate: true, maxDays: 30 }
  manifests:
    - name: platform
      repository: manifests/platform
      path: deploy/flux
      ignore: ["*.md", "tests/"] # gitignore syntax; .git/ is always ignored
      source: "${GITHUB_SERVER_URL}/${GITHUB_REPOSITORY}"
      revision: "${GITHUB_REF_NAME}@sha1:${GITHUB_SHA}"
```

Entry names must be unique across images and manifests, because they name allowlist files and CLI arguments. Relative
paths (`dockerfile`, `context`, `path`) resolve against the working directory, whichever config layer holds them.
`repository` follows the OCI path grammar.

```sh
patchy build --all --dry-run              # build and scan, never contact a registry
patchy build --all                        # build, scan, publish, sign
patchy build controller --registry ghcr   # one entry, one registry
patchy build --all --tag '${VERSION}'     # replace the configured tag templates for this run
patchy build --all --update-allowlists    # regenerate security/allowlists/<name>.yaml
patchy build --all --parallel 4           # four entries at once
```

`--all` carries on past a failed entry and exits non-zero at the end. With an empty `build:` block, `--all` does nothing
and reports that there is nothing to build. So one shared task can run it in every repository.

## Parallel builds

By default entries build one at a time. buildx already runs independent steps in parallel inside one build, so a single
image keeps the builder busy for part of its run, but a repository with many images waits for each in turn.
`--parallel N` builds up to N entries at once, and `0` builds every selected entry at once. It can also come from
`PATCHY_BUILD_PARALLEL` or `build.parallel`; the flag wins, then the variable, then the config.

Each entry still runs its own build, scan, publish and sign, and fails on its own:

- **Results keep their order.** The results table, markdown and JSON list entries in the order they were given (config
  order under `--all`), whichever finished first.
- **Narration interleaves.** Every progress line on stderr names its entry (`patchy: [controller] built sha256:…`), so
  the lines of several builds mix but stay readable.
- **Failures.** `--all` carries on past a failed entry. Without it (explicit names), a failure stops new entries from
  starting, and the entries already running finish. patchy never interrupts an entry mid-publish, which could leave a
  tag pushed but unsigned.
- **One builder.** All the builds go to the active buildx builder, which runs a step shared by several Dockerfiles (the
  same base image and the same `RUN`) once and shares the result.
- **Resources.** N builds want roughly N times the CPU and memory, and much more under QEMU emulation for foreign
  architectures. On a small CI runner, 2 to 4 is a sensible start.

When grype is enabled, patchy updates its vulnerability database once before a parallel run, so concurrent first scans
do not race to download it.

## Images

Each image entry runs:

```text
docker buildx build --file <dockerfile> --platform <platforms> [--target <t>] [--build-arg K=V]... \
  [--secret id=<id>,env=<VAR>|src=<path>]... \
  [--cache-from <spec>]... [--cache-to <spec>]... \
  --output type=oci,dest=<tmp>,tar=false[,rewrite-timestamp=true] <context>
```

The result is a local OCI layout. Each platform image in it is exported as a docker archive and scanned under the
entry's [scan policy](scanning.md) (attestation manifests are skipped). Blocking findings are checked against
`security/allowlists/<name>.yaml`. Anything still blocking fails the entry, and nothing is pushed. The allowlist is also
linted before the build starts, so an allowlist that breaks the rules (missing statement, expiry beyond `maxDays`) fails
early. An allowlist entry whose acceptance has lapsed is reported and accepts nothing.

**Platforms.** `architectures` takes `amd64`, `arm64`, … (meaning `linux/<arch>`) or full `os/arch[/variant]` values. A
multi-platform OCI export needs a `docker-container` builder or the containerd image store. The default `docker` driver
refuses it:

```sh
docker buildx create --name patchy --driver docker-container --use
```

Building for a foreign architecture also needs QEMU emulation registered
(`docker run --privileged --rm tonistiigi/binfmt --install all`, or `docker/setup-qemu-action` in GitHub Actions).

**Reproducible digests.** With `SOURCE_DATE_EPOCH` set, patchy asks buildx to rewrite layer timestamps, and
`${PATCHY_TIMESTAMP}` is taken from it too. Set it to the commit time, and a rebuild of the same commit produces the
same tags. It also produces the same digest, as long as the Dockerfile itself is deterministic (base images pinned by
digest, no unversioned package installs):

```sh
export SOURCE_DATE_EPOCH="$(git log -1 --format=%ct)"
```

A re-run of a reproducible build reports `skipped-current` on every target.

**Secrets.** A build that needs a credential (a private registry token, an `.npmrc`, `GOPRIVATE` access) should mount it
as a BuildKit secret. Do not pass it through `args`, which records the value in the image history. Each entry under
`secrets` sets an `id`, unique within the image, and one source (never both):

- `env` names a variable in patchy's environment, which docker inherits.
- `src` names a file.

The Dockerfile mounts the secret by id, either into a variable or as a file:

```dockerfile
RUN --mount=type=secret,id=npm_token,env=NPM_TOKEN npm ci
RUN --mount=type=secret,id=npmrc,target=/root/.npmrc npm ci
```

patchy passes buildx only the reference (`--secret id=npm_token,env=NPM_TOKEN`, `--secret id=npmrc,src=<path>`). So the
value never reaches the command line, the image or patchy's output. Secrets are resolved before anything is built. An
unset or empty variable, or a `src` that is missing or not a regular file, fails the entry in seconds with an error that
names the id. To drop the secret with a note instead, mark it `optional: true`. Use this for a Dockerfile that mounts it
with `required=false` (the `RUN --mount` default). BuildKit leaves secret contents out of cache keys, so rotating a
secret does not invalidate the cache. When a new value must trigger a rebuild, change something the step depends on.

## Caching

Image builds can import and export a [buildx cache](https://docs.docker.com/build/cache/backends/), so CI reuses the
layers of earlier runs instead of rebuilding every step. patchy passes the specs to buildx untouched, as `--cache-from`
and `--cache-to`, in the order written:

```yaml
build:
  cache: # the default for every image entry
    from: ["type=gha,scope=${PATCHY_ENTRY}"]
    to: ["type=gha,scope=${PATCHY_ENTRY},mode=max"]
  images:
    - name: controller
      repository: platform/controller
      # no cache block: the default, with scope=controller
    - name: docs
      repository: platform/docs
      cache: # replaces the default whole
        from: ["type=registry,ref=ghcr.io/acme/cache/docs:main"]
    - name: tools
      repository: platform/tools
      cache: {} # caching off for this image
```

- **Where specs come from.** `build.cache` is the default. An image's own `cache` block replaces it whole, and an empty
  one (`cache: {}`) turns caching off for that image. `--cache-from` and `--cache-to` replace the configured lists for
  every image in the run, each on its own; an empty value (`--cache-to ''`) turns that list off. Both flags repeat, and
  a spec's commas stay part of the spec. Manifests entries take no cache.
- **Templates.** Each spec is `${ENV}`-expanded like a tag, plus the built-in `${PATCHY_ENTRY}`, the entry's name. One
  default then gives every image its own cache scope or ref. An unset variable fails the entry before it builds.
- **Runs that publish nothing import but never export.** `--dry-run` and `--update-allowlists` drop the `to` list with a
  note (`cache export skipped (dry run)`), without expanding it. A pull request can then read the cache that `main`
  writes, but cannot write to it, which matters for pull requests from forks.
- **The builder.** Exporting a cache needs a `docker-container` builder (the plain `docker` driver refuses
  `--cache-to`). That is also the builder multi-platform builds need.

Two backends cover most CI:

- `type=registry,ref=<registry>/<repo>:<tag>[,mode=max]` keeps the cache in an OCI registry, under docker's own login.
  Use a repository of its own: cache refs are not build entries, so patchy never scans, signs or tag-protects them.
- `type=gha,scope=<scope>[,mode=max]` keeps it in the GitHub Actions cache. buildx reads the Actions runtime token and
  cache URL from the environment, which GitHub does not give a plain `run:` step. Expose them with
  `crazy-max/ghaction-github-runtime` first (see [Running it in CI](#running-it-in-ci)).

`mode=max` also caches the layers of intermediate stages, which pays off for multi-stage Dockerfiles. **Never put a
credential in a cache spec**: buildx reads registry and Actions credentials from its own environment. patchy narrates
only how many specs an entry uses, never their values, but buildx itself may log them.

A cache is an input to your images, like a base image: BuildKit reuses the layers it finds there. Import only from a
cache your own trusted builds write.

## Flux manifests

A manifests entry publishes a directory as-is, as a Flux OCI artifact, with no render step. patchy copies the tree under
`path` to a staging directory, applying the `ignore` patterns (gitignore syntax; `.git/` is always excluded). Only
regular files and directories are allowed. A symlink fails the entry instead of being followed. If scanning is enabled,
kubescape scans the staged tree, so it sees the same files that get published. The tree is then packaged:

| Part        | Value                                                                                                |
| ----------- | ---------------------------------------------------------------------------------------------------- |
| config      | `application/vnd.cncf.flux.config.v1+json`, contents `{}`                                            |
| layer       | one `application/vnd.cncf.flux.content.v1.tar+gzip`                                                  |
| annotations | `org.opencontainers.image.source` from `source`, `org.opencontainers.image.revision` from `revision` |

The tarball is deterministic. Entries are sorted, timestamps and owners are set to zero, modes are normalized to `0644`
/ `0755`, and the gzip header carries no name or time. An unchanged tree with the same annotations always produces the
same digest. There is no `created` annotation, because it would change the digest on every build.

`flux pull artifact`, `flux build`, and an `OCIRepository` all consume it directly:

```sh
flux pull artifact oci://ghcr.io/acme/manifests/platform:1.4.0 --output ./platform
```

Manifests entries get only the configuration scan. `failOn`, `ignoreUnfixed` and `allowlist` are image-scan settings, so
setting them on a manifests entry is a validation error. Inherited config defaults for them are ignored.

## Tags

Tag templates, image `args`, secret `src` paths, `source` and `revision` all expand environment references:

| Syntax                 | Meaning                                                             |
| ---------------------- | ------------------------------------------------------------------- |
| `${VAR}`               | the value of `VAR`; unset is an error naming the entry and template |
| `${VAR:-default}`      | the value, or `default` when unset or empty                         |
| `${VAR:offset:length}` | a substring: `${GITHUB_SHA:0:7}`                                    |
| `$$`                   | a literal `$`; any other bare `$` is an error                       |
| `${PATCHY_TIMESTAMP}`  | built in: UTC `yyyymmddhhmmss`, fixed once per run                  |

`PATCHY_TIMESTAMP` comes from `SOURCE_DATE_EPOCH` when that is set. A real `PATCHY_TIMESTAMP` environment variable
overrides both, so several jobs can share one value. Expansion happens before anything is built, so a missing variable
fails in seconds instead of after a long build. Every expanded tag must be a valid OCI tag.

### Channels without moving tags

**Tags never move.** For every registry and tag:

| The tag…                              | Action                                                 |
| ------------------------------------- | ------------------------------------------------------ |
| does not exist                        | `pushed`                                               |
| already points at this build's digest | `skipped-current`                                      |
| points at a different digest          | `skipped-tag-exists`, with a warning; it is left alone |
| (with `--dry-run`)                    | `would-push`                                           |

This makes `build` safe with registries that have immutable tags. It also means a channel cannot be a moving tag.
Instead, a channel is its **newest immutable build**, written as a semver pre-release that sorts by time:

| Channel | Tag                                  | Consumer follows                                                                                |
| ------- | ------------------------------------ | ----------------------------------------------------------------------------------------------- |
| edge    | `1.4.0-edge.20261110090807.g0123456` | semver `>=0.0.0-0`, filtered to `^[0-9]+[.][0-9]+[.][0-9]+-edge[.][0-9]{14}[.]g[0-9a-f]{7,40}$` |
| stable  | `v1.4.0`                             | semver `>=0.0.0`, which excludes pre-releases                                                   |

A Flux `OCIRepository` follows a channel with `ref.semver` plus `ref.semverFilter`. Base an edge build on the next
release (`1.4.0` while `1.3.2` is the latest), so the order is the same everywhere: `1.3.2` < `1.4.0-edge.*` < `1.4.0`.
In a release-please repository, the next version is in the open release pull request's `.release-please-manifest.json`.
`sha-${GITHUB_SHA}` gives every build a second name, based on its commit. More channels (`staging`, `rc`) follow the
same pattern with another pre-release word.

### Promotion

**Promotion** adds a tag to a build that already exists, so what ships is the build that was tested.
`patchy build promote` does it without rebuilding:

```sh
patchy build promote --all --from '${VERSION}-edge.*' --tag 'v${VERSION}'
```

For each entry, in every registry:

1. The newest tag matching `--from` (a glob, compared in semver order, so edge builds order by their timestamp) is the
   build promoted.
2. Its digest must carry a valid signature under that registry's signing config. An unsigned build is never promoted.
3. `--tag` is added to that digest. A `--tag` already on it is `skipped-current`; one on another digest fails the entry,
   because tags never move.

Nothing is built, scanned or signed. Each row also reports the build's `org.opencontainers.image.revision`. A release
pipeline can use it to check that the build came from the commit it is releasing before it promotes (`--dry-run -o json`
resolves and verifies without tagging). A release commit that only bumps versions and the changelog leaves every
artifact's tree unchanged. That is why the newest edge build is the right one to promote.

## Publishing and signing

After the tags are written, patchy signs the build in every registry where at least one tag holds its digest. It uses
that registry's signing block, or the global one. An image index is signed recursively, so every platform manifest is
signed too. Before signing, patchy checks for an existing valid signature with the configured identity, so re-runs do
not pile up signatures. See [Signing](index.md#signing).

The report has one row per (entry, registry, tag): `ENTRY`, `REGISTRY`, `REF`, `ACTION`, `SIGNED`. `-o json` adds the
digest and the scan summary. `-o markdown` gives one section per entry with its digest, a scan line, a bullet per
target, and a fenced block listing any blocking findings, ready for a job summary.

## Restricting base images

`build.policy` limits the registries a build may take images from. It covers every image a Dockerfile pulls (`FROM`,
`COPY --from`, `RUN --mount` `from=`, and the `# syntax=` frontend), with references expanded from the entry's `args`.
patchy checks it before buildx runs:

```yaml
build:
  policy:
    images:
      allow: ["registry.example.com/images/**"]
```

It is independent of `mirror.policy`. See [Restricting sources](source-policy.md), including `enforced: true` for a
policy a project's own config cannot loosen.

## Dry runs

`--dry-run` builds and scans everything and reports `would-push` for every target, but never contacts a registry. That
makes it the pull-request gate. It needs no push credentials, no signing identity, and no `registries` at all. With no
registries configured, it reports each build's digest. So a public repository can keep registry URLs out of its files
and supply them only in the job that publishes. A dry run does need the variables your tag templates reference, because
they are expanded first. It also needs the image's required secrets, because the build runs.

## Allowlists

Each image entry's allowlist lives at `security/allowlists/<name>.yaml` (relative to the working directory), in the same
format as a mirror entry's. `--update-allowlists` does for build what `mirror upgrade` does when it regenerates an
allowlist. For each selected image entry whose resolved `scan.allowlist.generate` is true, it rebuilds, rescans and
regenerates the file:

- Surviving acceptances keep their expiry.
- New ones get `newDays`.
- Findings that have gone are dropped.

It never pushes, never signs and never fails on findings. Like a dry run, it never contacts a registry, so it needs no
`registries` configured. The risk is accepted when someone reviews the allowlist diff in a pull request. Entries with
`generate` off are skipped with a note. See [Scanning and allowlists](scanning.md#allowlists).

## Running it in CI

These GitHub Actions examples leave out checkout, tool installation and registry login. Log in to every registry host
before publishing (`docker login`, or a cloud auth action). Keyless signing needs `permissions: id-token: write`.

**Pull request: build and scan.**

```yaml
- uses: docker/setup-qemu-action@<sha> # only for foreign-architecture images
- uses: docker/setup-buildx-action@<sha> # a docker-container builder
- uses: crazy-max/ghaction-github-runtime@<sha> # only for a type=gha cache
- run: patchy build --all --dry-run --parallel 4 -o markdown >> "$GITHUB_STEP_SUMMARY"
  env:
    VERSION: "0.0.0" # anything that expands; nothing is published
```

With a `type=gha` cache in `build.cache`, the pull request imports what `main` wrote, and the dry run drops the export.
The publishing job on `main` runs the same command without `--dry-run`, and exports.

**Build secrets.** Map each secret that an image's `env` names onto the `patchy build` step. The variable then exists
only in that step's environment:

```yaml
- run: patchy build --all -o markdown >> "$GITHUB_STEP_SUMMARY"
  env:
    NPM_TOKEN: ${{ secrets.NPM_TOKEN }}
```

A pull request from a fork gets no repository secrets. Mark such secrets `optional: true` (with a Dockerfile that copes
without them), or the dry run fails.

**Push to main, no release cut: an edge build.** Base it on the next release:

```sh
export VERSION="<the next version>" CHANNEL=edge
export SOURCE_DATE_EPOCH="$(git log -1 --format=%ct)"
patchy build --all -o markdown >> "$GITHUB_STEP_SUMMARY"
```

**Release cut: promote the newest edge build.**

```sh
export VERSION="${TAG#v}"
patchy build promote --all --from '${VERSION}-edge.*' --tag 'v${VERSION}' -o markdown >> "$GITHUB_STEP_SUMMARY"
```

The registries and the signing config can come from a lower config layer that the workflow writes
(`~/.config/patchy/config.yaml`). Then the repository's `patchy.yaml` carries only its `build:` block. The org's shared
GitHub workflows package all of this as the `patchy-publish` action.

**Scheduled: refresh allowlists.** Run `patchy build --all --update-allowlists` and open a pull request with whatever
changed under `security/allowlists/`, the same way the mirror's update sweep does.

## Troubleshooting

| Symptom                                                             | Cause and fix                                                                                                                                        |
| ------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------- |
| `OCI exporter is not supported for the docker driver`               | the active builder is the plain `docker` driver: create a `docker-container` builder (above) or turn on the containerd image store                   |
| `cache export feature is currently not supported for docker driver` | `--cache-to` on the plain `docker` driver: create a `docker-container` builder (above), or drop the cache's `to` list                                |
| `exec format error` during a build step                             | a foreign-architecture `RUN` without QEMU: register binfmt handlers                                                                                  |
| `${VERSION} is not set`                                             | a tag, arg, secret `src`, `source` or `revision` template references an unset variable: set it, or give it a `${VERSION:-default}`                   |
| `secret "<id>": environment variable X is not set`                  | the image declares a secret whose variable is unset or empty: export it (in CI, map it into the step's `env`), or mark the secret `optional: true`   |
| `secret "<id>": src … does not exist`                               | the secret's file is missing (relative paths resolve against the working directory): create it first, or mark the secret `optional: true`            |
| `no image scanner enabled`                                          | image scanning is on but `scan.scanners.osv` and `scan.scanners.grype` are both off: enable one, or set the entry's `scan.enabled: false` on purpose |
| `skipped-tag-exists`                                                | the tag already names another digest: tags never move, so build a new tag (the timestamp and commit in the default templates make each build unique) |
| allowlist lint errors before the build                              | `security/allowlists/<name>.yaml` breaks policy: every entry needs `id`, `statement` and an `expired_at` within `maxDays`                            |
