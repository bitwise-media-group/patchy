// Demo dataset: one hand-written finding per lifecycle phase (with reports
// and transcripts), a generated backlog behind them (backlog.ts) so the list
// runs to several pages, plus rollups for every scope. Content is
// illustrative; the shapes and vocabulary come from the patchy api/v1alpha1
// types. Timestamps are fixed ISO strings (or derived from a fixed "now") so
// the demo is deterministic; relative times are computed at render.

import type {
  ArchiveObject,
  Finding,
  OfflineDataset,
  PresignedURL,
  Rollup,
  TranscriptTurn,
} from "../types";
import { backlog } from "./backlog";
import { withScale } from "./scale";

const findings: Finding[] = [
  {
    name: "gh-cs-evolve-9f2c1a",
    createdAt: "2026-07-21T08:42:11Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/evolve",
      name: "bitwise-media-group/evolve",
      defaultBranch: "main",
    },
    advisories: ["CVE-2026-21417", "CWE-918"],
    ruleID: "go/ssrf",
    title: "Server-side request forgery in webhook URL validation",
    description:
      "# Server-side request forgery in webhook URL validation\n" +
      "A webhook target URL is fetched before its host is validated against the allowlist. " +
      "An attacker who can register a webhook can direct requests at internal services.\n\n" +
      "## Recommendation\n" +
      "Validate the host against the allowlist *before* issuing the request, and reject " +
      "redirects that leave the allowed set. Prefer `net.SplitHostPort` over string matching.\n\n" +
      "## Example\n" +
      "In the case marked BAD, the URL is fetched before validation:\n\n" +
      "```go\n" +
      'resp, _ := http.Get(target) // BAD: unvalidated\n' +
      "if !allowlist.Contains(host(target)) {\n" +
      "\treturn errDenied\n" +
      "}\n" +
      "```\n\n" +
      "## References\n" +
      "- OWASP: [Server Side Request Forgery](https://owasp.org/www-community/attacks/Server_Side_Request_Forgery).\n" +
      "- Common Weakness Enumeration: [CWE-918](https://cwe.mitre.org/data/definitions/918.html).",
    severity: "high",
    alerts: [{ id: "alerts/311", url: "https://github.com/bitwise-media-group/evolve/security/code-scanning/311" }],
    phase: "Opened",
    phaseTimes: [{ phase: "Opened", at: "2026-07-21T08:42:11Z" }],
    firstObservedAt: "2026-07-21T08:42:11Z",
    accumulateUntil: "2026-07-21T09:42:11Z",
    tracking: { issueNumber: 512, url: "https://github.com/bitwise-media-group/evolve/issues/512", state: "open" },
  },
  {
    name: "dbot-design-system-4b77e0",
    createdAt: "2026-07-20T22:05:38Z",
    integration: "github-bitwise",
    source: "dependabot",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/design-system",
      name: "bitwise-media-group/design-system",
      defaultBranch: "main",
    },
    advisories: ["GHSA-p6mc-m468-83gw", "CVE-2026-0994", "CWE-1321"],
    ruleID: "npm/lodash.merge",
    title: "Prototype pollution in lodash.merge",
    description:
      "lodash.merge before the patched release allows __proto__ keys in merged objects to " +
      "pollute Object.prototype, enabling property-injection attacks in consumers.",
    severity: "medium",
    alerts: [{ id: "alerts/64", url: "https://github.com/bitwise-media-group/design-system/security/dependabot/64" }],
    phase: "Enhanced",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-20T22:05:38Z" },
      { phase: "Enhanced", at: "2026-07-20T23:11:02Z" },
    ],
    firstObservedAt: "2026-07-20T22:05:38Z",
    tracking: { issueNumber: 89, url: "https://github.com/bitwise-media-group/design-system/issues/89", state: "open" },
    owners: ["design-platform"],
    enrichments: [
      {
        enhancer: "ownership",
        owners: ["design-platform"],
        markdown: "Owned by **design-platform** (CODEOWNERS `/package.json`). On-call: #design-platform-oncall.",
        appliedAt: "2026-07-20T23:11:02Z",
      },
    ],
    priority: "medium",
  },
  {
    name: "gh-cs-bitwise-site-c30d19",
    createdAt: "2026-07-20T16:24:50Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/bitwise-site",
      name: "bitwise-media-group/bitwise-site",
      defaultBranch: "main",
    },
    advisories: ["GHSA-6q9v-8xvj-4c2h", "CWE-89"],
    ruleID: "js/sql-injection",
    title: "SQL query built from user-controlled value",
    description:
      "A search endpoint interpolates the raw query parameter into a SQL string. " +
      "Crafted input can read or modify data beyond the intended rows.",
    severity: "critical",
    alerts: [
      {
        id: "alerts/198",
        url: "https://github.com/bitwise-media-group/bitwise-site/security/code-scanning/198",
        locations: [
          {
            path: "server/search.ts",
            startLine: 41,
            endLine: 44,
            snippet: 'const rows = await db.query(\n  `SELECT * FROM posts WHERE title LIKE \'%${req.query.q}%\'`\n);',
          },
        ],
      },
    ],
    phase: "Investigating",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-20T16:24:50Z" },
      { phase: "Enhanced", at: "2026-07-20T17:31:15Z" },
      { phase: "Investigating", at: "2026-07-20T17:33:40Z" },
    ],
    firstObservedAt: "2026-07-20T16:24:50Z",
    tracking: { issueNumber: 233, url: "https://github.com/bitwise-media-group/bitwise-site/issues/233", state: "open" },
    owners: ["web-platform"],
    priority: "critical",
    attempts: { investigation: 1 },
    activeRun: { kind: "investigation", name: "gh-cs-bitwise-site-c30d19-inv-1" },
  },
  {
    name: "gh-cs-dotty-88af02",
    createdAt: "2026-07-18T09:12:33Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/dotty",
      name: "bitwise-media-group/dotty",
      defaultBranch: "main",
    },
    advisories: ["CVE-2026-11772", "CWE-22"],
    ruleID: "go/zipslip",
    title: "Path traversal in archive extraction",
    description:
      "Entries from a downloaded tarball are extracted without normalising `..` segments, " +
      "allowing a malicious archive to write outside the target directory. The fix bumps the " +
      "extraction helper to a major release with a changed API surface.",
    severity: "high",
    alerts: [
      {
        id: "alerts/57",
        url: "https://github.com/bitwise-media-group/dotty/security/code-scanning/57",
        locations: [
          {
            path: "internal/fetch/extract.go",
            startLine: 118,
            endLine: 126,
            snippet: "dest := filepath.Join(target, hdr.Name)\nout, err := os.Create(dest)",
          },
        ],
      },
    ],
    phase: "AwaitingApproval",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-18T09:12:33Z" },
      { phase: "Enhanced", at: "2026-07-18T10:15:27Z" },
      { phase: "Investigating", at: "2026-07-18T10:17:58Z" },
      { phase: "AwaitingApproval", at: "2026-07-18T10:41:36Z" },
    ],
    firstObservedAt: "2026-07-18T09:12:33Z",
    tracking: { issueNumber: 141, url: "https://github.com/bitwise-media-group/dotty/issues/141", state: "open" },
    owners: ["dotty-maintainers"],
    enrichments: [
      {
        enhancer: "ownership",
        owners: ["dotty-maintainers"],
        markdown: "Owned by **dotty-maintainers**. Release cadence: weekly, Fridays.",
        appliedAt: "2026-07-18T10:15:27Z",
      },
    ],
    priority: "high",
    investigation: {
      name: "gh-cs-dotty-88af02-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "remediate",
      confidence: "0.93",
      exploitability: "high",
      likelihood: "medium",
      impact: "high",
      awaitApproval: true,
      holdReasons: ["breakingChangeAvailable", "exceedsAutomatedTurns"],
      estimate: { maxTurns: 140, tokenBudget: 260_000 },
      completedAt: "2026-07-18T10:41:36Z",
    },
    attempts: { investigation: 1 },
  },
  {
    name: "gh-cs-patchy-51be77",
    createdAt: "2026-07-17T13:58:20Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/patchy",
      name: "bitwise-media-group/patchy",
      defaultBranch: "main",
    },
    advisories: ["CVE-2026-8801", "CWE-1333"],
    ruleID: "go/redos",
    title: "Regular expression denial of service in log parser",
    description:
      "A log-line pattern with nested quantifiers exhibits catastrophic backtracking on " +
      "crafted input, stalling the parser goroutine.",
    severity: "medium",
    alerts: [{ id: "alerts/23", url: "https://github.com/bitwise-media-group/patchy/security/code-scanning/23" }],
    suspend: true,
    phase: "Queued",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-17T13:58:20Z" },
      { phase: "Enhanced", at: "2026-07-17T15:02:44Z" },
      { phase: "Investigating", at: "2026-07-17T15:05:12Z" },
      { phase: "Queued", at: "2026-07-17T15:24:03Z" },
    ],
    firstObservedAt: "2026-07-17T13:58:20Z",
    tracking: { issueNumber: 67, url: "https://github.com/bitwise-media-group/patchy/issues/67", state: "open" },
    owners: ["patchy-maintainers"],
    priority: "medium",
    investigation: {
      name: "gh-cs-patchy-51be77-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "remediate",
      confidence: "0.88",
      exploitability: "medium",
      likelihood: "medium",
      impact: "medium",
      completedAt: "2026-07-17T15:24:03Z",
    },
    attempts: { investigation: 1 },
  },
  {
    name: "gh-cs-gh-claude-e19c44",
    createdAt: "2026-07-19T07:30:09Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/gh-claude",
      name: "bitwise-media-group/gh-claude",
      defaultBranch: "main",
    },
    advisories: ["GHSA-vv9x-h24r-6jq3", "CWE-78"],
    ruleID: "js/command-injection",
    title: "Command injection in CI helper script",
    description:
      "A branch name is interpolated into a shell command without quoting. A crafted branch " +
      "can execute arbitrary commands in the workflow runner.",
    severity: "critical",
    alerts: [
      {
        id: "alerts/102",
        url: "https://github.com/bitwise-media-group/gh-claude/security/code-scanning/102",
        locations: [
          {
            path: "scripts/preview.js",
            startLine: 12,
            snippet: "execSync(`git checkout ${branch}`)",
          },
        ],
      },
    ],
    phase: "Remediating",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-19T07:30:09Z" },
      { phase: "Enhanced", at: "2026-07-19T08:33:51Z" },
      { phase: "Investigating", at: "2026-07-19T08:36:12Z" },
      { phase: "Queued", at: "2026-07-19T08:58:47Z" },
      { phase: "Remediating", at: "2026-07-19T09:04:29Z" },
    ],
    firstObservedAt: "2026-07-19T07:30:09Z",
    tracking: { issueNumber: 340, url: "https://github.com/bitwise-media-group/gh-claude/issues/340", state: "open" },
    owners: ["dev-tooling"],
    priority: "critical",
    investigation: {
      name: "gh-cs-gh-claude-e19c44-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "remediate",
      confidence: "0.95",
      exploitability: "high",
      likelihood: "high",
      impact: "critical",
      completedAt: "2026-07-19T08:58:47Z",
    },
    attempts: { investigation: 1, remediation: 1 },
    activeRun: { kind: "remediation", name: "gh-cs-gh-claude-e19c44-rem-1" },
  },
  {
    // Remediating, with its pull request held by a GitHub rate limit: the run
    // is collected (cost, report and transcript are recorded) and the
    // installation's block also holds the tracking issue's update.
    name: "gh-cs-evolve-5c18f4",
    createdAt: "2026-07-20T16:12:40Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/evolve",
      name: "bitwise-media-group/evolve",
      defaultBranch: "main",
    },
    advisories: ["CWE-22"],
    ruleID: "go/path-injection",
    title: "Path traversal in workspace upload extraction",
    description:
      "Archive entries are joined onto the workspace root without cleaning. An entry named " +
      "`../../etc/cron.d/x` writes outside the workspace.",
    severity: "high",
    alerts: [
      {
        id: "alerts/118",
        url: "https://github.com/bitwise-media-group/evolve/security/code-scanning/118",
        locations: [
          {
            path: "internal/workspace/extract.go",
            startLine: 47,
            snippet: "dst := filepath.Join(root, hdr.Name)",
          },
        ],
      },
    ],
    phase: "Remediating",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-20T16:12:40Z" },
      { phase: "Enhanced", at: "2026-07-20T17:14:02Z" },
      { phase: "Investigating", at: "2026-07-20T17:16:31Z" },
      { phase: "Queued", at: "2026-07-20T17:39:55Z" },
      { phase: "Remediating", at: "2026-07-21T08:02:18Z" },
    ],
    firstObservedAt: "2026-07-20T16:12:40Z",
    tracking: { issueNumber: 611, url: "https://github.com/bitwise-media-group/evolve/issues/611", state: "open" },
    rateLimit: { until: "2026-07-21T09:31:12Z", reason: "secondary", operation: "update the tracking issue" },
    owners: ["platform"],
    priority: "high",
    investigation: {
      name: "gh-cs-evolve-5c18f4-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "remediate",
      confidence: "0.91",
      exploitability: "high",
      likelihood: "medium",
      impact: "high",
      completedAt: "2026-07-20T17:39:55Z",
    },
    remediation: {
      name: "gh-cs-evolve-5c18f4-rem-1",
      attempt: 1,
      transcript: { turns: 7 },
      report:
        "## Change\n\nEntries are cleaned and checked against the workspace root before extraction " +
        "(`internal/workspace/extract.go`); an entry that escapes it fails the upload.\n\n## Verification\n\n" +
        "Added a regression test with a `../` entry; the extraction now rejects it. Full test suite passes.",
      harness: "claude-code",
      model: "claude-sonnet-5",
      numTurns: 29,
      budget: {
        estimated: { maxTurns: 30, tokenBudget: 14_000 },
        grantedMaxTurns: 80,
        grantedTokenBudget: 400_000,
      },
      usage: {
        inputTokens: 48_200,
        outputTokens: 11_300,
        cacheReadTokens: 702_000,
        cacheCreationTokens: 41_900,
        costMicroUSD: 2_140_000,
      },
      rateLimit: { until: "2026-07-21T09:31:12Z", reason: "secondary", operation: "open the pull request" },
    },
    attempts: { investigation: 1, remediation: 1 },
    activeRun: { kind: "remediation", name: "gh-cs-evolve-5c18f4-rem-1" },
    totalUsage: {
      inputTokens: 91_700,
      outputTokens: 19_800,
      cacheReadTokens: 1_266_000,
      cacheCreationTokens: 77_400,
      costMicroUSD: 3_820_000,
    },
  },
  {
    // Remediating, with its push stalled: a repository ruleset forbids
    // creating patchy/* branches. The fix is kept, the slot is free, and the
    // finding waits for a retry once the ruleset lets patchy through.
    name: "gh-cs-toolchain-2b7e91",
    createdAt: "2026-07-20T11:03:12Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/toolchain",
      name: "bitwise-media-group/toolchain",
      defaultBranch: "main",
    },
    advisories: ["CWE-78"],
    ruleID: "go/command-injection",
    title: "Command injection in task runner argument expansion",
    description:
      "Task arguments are passed to `sh -c` after variable expansion, so a value containing `;` runs a " +
      "second command.",
    severity: "high",
    alerts: [
      {
        id: "alerts/64",
        url: "https://github.com/bitwise-media-group/toolchain/security/code-scanning/64",
        locations: [
          {
            path: "internal/tasks/run.go",
            startLine: 88,
            snippet: 'cmd := exec.Command("sh", "-c", expand(task.Run, vars))',
          },
        ],
      },
    ],
    phase: "Remediating",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-20T11:03:12Z" },
      { phase: "Enhanced", at: "2026-07-20T12:04:40Z" },
      { phase: "Investigating", at: "2026-07-20T12:06:02Z" },
      { phase: "Queued", at: "2026-07-20T12:31:47Z" },
      { phase: "Remediating", at: "2026-07-21T07:12:09Z" },
    ],
    firstObservedAt: "2026-07-20T11:03:12Z",
    tracking: { issueNumber: 212, url: "https://github.com/bitwise-media-group/toolchain/issues/212", state: "open" },
    problems: [
      {
        kind: "forge",
        state: "blocked",
        stage: "remediation",
        operation: "push the fix",
        title: "Couldn't push the fix: a ruleset or branch protection rejected it",
        code: "RuleViolation",
        message:
          "POST /repos/bitwise-media-group/toolchain/git/refs: 422 Repository rule violations found " +
          "Cannot create ref due to creations being restricted.",
        hint:
          "A repository ruleset or branch protection rejected the change. Let the patchy App bypass it, " +
          "or exempt patchy/** branches, then retry.",
        attempts: 1,
        since: "2026-07-21T07:41:55Z",
        stalledAt: "2026-07-21T07:41:55Z",
      },
    ],
    owners: ["platform"],
    priority: "high",
    investigation: {
      name: "gh-cs-toolchain-2b7e91-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "remediate",
      confidence: "0.93",
      exploitability: "high",
      likelihood: "medium",
      impact: "high",
      completedAt: "2026-07-20T12:31:47Z",
    },
    remediation: {
      name: "gh-cs-toolchain-2b7e91-rem-1",
      attempt: 1,
      transcript: { turns: 6 },
      report:
        "## Change\n\nTask commands now run as an argument vector (`exec.Command(argv[0], argv[1:]...)`) " +
        "instead of through `sh -c`, so expanded values are never parsed by a shell.\n\n## Verification\n\n" +
        "Added a test whose variable holds `x; touch pwned`; no second command runs. Full test suite passes.",
      harness: "claude-code",
      model: "claude-sonnet-5",
      numTurns: 24,
      usage: {
        inputTokens: 39_100,
        outputTokens: 9_600,
        cacheReadTokens: 588_000,
        cacheCreationTokens: 35_200,
        costMicroUSD: 1_780_000,
      },
    },
    attempts: { investigation: 1, remediation: 1 },
    activeRun: { kind: "remediation", name: "gh-cs-toolchain-2b7e91-rem-1" },
  },
  {
    name: "gh-cs-dke-podcast-7d01b3",
    createdAt: "2026-07-15T11:47:56Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/dke-podcast",
      name: "bitwise-media-group/dke-podcast",
      defaultBranch: "main",
    },
    advisories: ["CVE-2026-30518", "CWE-611"],
    ruleID: "js/xxe",
    title: "XML external entity expansion in feed import",
    description:
      "The RSS importer parses feeds with external entity resolution enabled. A hostile feed " +
      "can read local files or reach internal endpoints during parsing.",
    severity: "high",
    alerts: [
      {
        id: "alerts/71",
        url: "https://github.com/bitwise-media-group/dke-podcast/security/code-scanning/71",
        locations: [
          {
            path: "src/feeds/import.ts",
            startLine: 33,
            endLine: 39,
            snippet: 'const doc = parser.parseFromString(xml, "text/xml"); // entities resolved',
          },
        ],
      },
      {
        id: "alerts/72",
        url: "https://github.com/bitwise-media-group/dke-podcast/security/code-scanning/72",
        locations: [{ path: "src/feeds/refresh.ts", startLine: 58, snippet: "return importFeed(await res.text());" }],
      },
      {
        id: "alerts/74",
        url: "https://github.com/bitwise-media-group/dke-podcast/security/code-scanning/74",
        locations: [{ path: "src/feeds/preview.ts", startLine: 21 }],
      },
    ],
    overflowAlerts: 2,
    phase: "InReview",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-15T11:47:56Z" },
      { phase: "Enhanced", at: "2026-07-15T12:50:31Z" },
      { phase: "Investigating", at: "2026-07-15T12:53:02Z" },
      { phase: "Queued", at: "2026-07-15T13:19:44Z" },
      { phase: "Remediating", at: "2026-07-15T13:25:10Z" },
      { phase: "InReview", at: "2026-07-15T13:58:27Z" },
    ],
    firstObservedAt: "2026-07-15T11:47:56Z",
    tracking: { issueNumber: 205, url: "https://github.com/bitwise-media-group/dke-podcast/issues/205", state: "open" },
    owners: ["podcast-platform", "web-platform"],
    enrichments: [
      {
        enhancer: "ownership",
        owners: ["podcast-platform"],
        markdown: "Owned by **podcast-platform**; secondary: web-platform (shared feed pipeline).",
        appliedAt: "2026-07-15T12:50:31Z",
      },
      {
        enhancer: "cmdb",
        attributes: {
          cloud: "google",
          environment: "prod",
          "internet-facing": "true",
          project: "x-feeds-9c21",
        },
        markdown: "Runs in `prod/feeds` (public ingress). Feed sources are user-suppliable, so treat parser input as hostile.",
        appliedAt: "2026-07-15T12:50:31Z",
      },
    ],
    priority: "high",
    investigation: {
      name: "gh-cs-dke-podcast-7d01b3-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "remediate",
      confidence: "0.91",
      exploitability: "high",
      likelihood: "medium",
      impact: "high",
      completedAt: "2026-07-15T13:19:44Z",
      report:
        "## Summary\n\nThe XML feed parser resolves external entities, so a crafted podcast feed can read local files " +
        "(`file:///etc/passwd`) and exfiltrate them via the enclosure URL.\n\n## Reachability\n\nFeed URLs are " +
        "user-suppliable through the import form, so the parser input is attacker-controlled end to end.\n\n" +
        "## Recommendation\n\nDisable DTD processing on the shared `xml.NewDecoder` wrapper; no feature depends on entities.",
      harness: "claude-code",
      model: "claude-sonnet-5",
      numTurns: 14,
      // Archived run: the conversation and full report come from the
      // (mock) archive rather than the transcript stream.
      transcript: { turns: 11, archived: true },
      reportArchived: true,
      estimate: { maxTurns: 12, tokenBudget: 50_000 },
      usage: {
        inputTokens: 48_200,
        outputTokens: 9_400,
        cacheReadTokens: 612_000,
        cacheCreationTokens: 38_500,
        costMicroUSD: 1_840_000,
      },
    },
    remediation: {
      name: "gh-cs-dke-podcast-7d01b3-rem-1",
      attempt: 1,
      outcome: "ok",
      success: true,
      branch: "patch/security-205",
      completedAt: "2026-07-15T13:58:27Z",
      transcript: { turns: 7, archived: true },
      reportArchived: true,
      patchAvailable: true,
      report:
        "## Change\n\nDisabled DTD processing and external entity resolution in `internal/feeds/parse.go` " +
        "(`decoder.Strict = true`, entity map cleared).\n\n## Verification\n\nAdded a regression test with a " +
        "malicious feed fixture; the parser now rejects it. Full test suite passes.",
      harness: "claude-code",
      model: "claude-sonnet-5",
      numTurns: 37,
      // The estimate ran well under reality; the run still finished because
      // it was granted the automated budget regardless of the prediction.
      budget: {
        estimated: { maxTurns: 12, tokenBudget: 50_000 },
        grantedMaxTurns: 80,
        grantedTokenBudget: 400_000,
      },
      usage: {
        inputTokens: 61_800,
        outputTokens: 14_100,
        cacheReadTokens: 890_000,
        cacheCreationTokens: 52_300,
        costMicroUSD: 2_710_000,
      },
    },
    pullRequest: {
      number: 482,
      url: "https://github.com/bitwise-media-group/dke-podcast/pull/482",
      state: "open",
    },
    attempts: { investigation: 1, remediation: 1 },
    totalUsage: {
      inputTokens: 110_000,
      outputTokens: 23_500,
      cacheReadTokens: 1_502_000,
      cacheCreationTokens: 90_800,
      costMicroUSD: 4_550_000,
    },
  },
  {
    name: "gh-cs-bitwise-site-2a90cf",
    createdAt: "2026-07-08T05:23:41Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/bitwise-site",
      name: "bitwise-media-group/bitwise-site",
      defaultBranch: "main",
    },
    advisories: ["CVE-2025-55190", "CWE-326"],
    ruleID: "js/insecure-tls",
    title: "Outdated TLS defaults in mail relay client",
    description: "The SMTP client pins TLS 1.1 and a legacy cipher list; modern relays negotiate down accordingly.",
    severity: "low",
    alerts: [{ id: "alerts/176", url: "https://github.com/bitwise-media-group/bitwise-site/security/code-scanning/176" }],
    phase: "Remediated",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-08T05:23:41Z" },
      { phase: "Enhanced", at: "2026-07-08T06:25:12Z" },
      { phase: "Investigating", at: "2026-07-08T06:27:35Z" },
      { phase: "Queued", at: "2026-07-08T06:48:20Z" },
      { phase: "Remediating", at: "2026-07-08T06:52:44Z" },
      { phase: "InReview", at: "2026-07-08T07:15:58Z" },
      { phase: "Remediated", at: "2026-07-09T10:02:17Z" },
    ],
    firstObservedAt: "2026-07-08T05:23:41Z",
    tracking: { issueNumber: 226, url: "https://github.com/bitwise-media-group/bitwise-site/issues/226", state: "closed" },
    owners: ["web-platform"],
    priority: "low",
    investigation: {
      name: "gh-cs-bitwise-site-2a90cf-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "remediate",
      confidence: "0.97",
      exploitability: "low",
      likelihood: "low",
      impact: "medium",
      completedAt: "2026-07-08T06:48:20Z",
    },
    remediation: {
      name: "gh-cs-bitwise-site-2a90cf-rem-1",
      attempt: 1,
      outcome: "ok",
      success: true,
      branch: "patch/security-226",
      completedAt: "2026-07-08T07:15:58Z",
    },
    pullRequest: {
      number: 611,
      url: "https://github.com/bitwise-media-group/bitwise-site/pull/611",
      state: "merged",
      mergedAt: "2026-07-09T10:02:17Z",
    },
    attempts: { investigation: 1, remediation: 1 },
    completedAt: "2026-07-09T10:02:17Z",
  },
  {
    name: "gh-cs-evolve-b8e3d6",
    createdAt: "2026-07-12T19:39:05Z",
    integration: "github-bitwise",
    source: "github-code-scanning",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/evolve",
      name: "bitwise-media-group/evolve",
      defaultBranch: "main",
    },
    advisories: ["GHSA-8c4j-34r2-xp9v", "CWE-798"],
    ruleID: "go/hardcoded-credentials",
    title: "Hardcoded credential in integration test fixture",
    description:
      "A test fixture embeds a real-looking API token. Rotating the token and moving fixtures to " +
      "generated values requires coordinated changes across three packages.",
    severity: "medium",
    alerts: [{ id: "alerts/288", url: "https://github.com/bitwise-media-group/evolve/security/code-scanning/288" }],
    phase: "Failed",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-12T19:39:05Z" },
      { phase: "Enhanced", at: "2026-07-12T20:41:19Z" },
      { phase: "Investigating", at: "2026-07-12T20:43:44Z" },
      { phase: "Queued", at: "2026-07-12T21:06:31Z" },
      { phase: "Remediating", at: "2026-07-12T21:12:09Z" },
      { phase: "Failed", at: "2026-07-13T02:47:52Z" },
    ],
    firstObservedAt: "2026-07-12T19:39:05Z",
    tracking: { issueNumber: 489, url: "https://github.com/bitwise-media-group/evolve/issues/489", state: "open" },
    owners: ["evolve-maintainers"],
    priority: "medium",
    investigation: {
      name: "gh-cs-evolve-b8e3d6-inv-2",
      attempt: 2,
      outcome: "ok",
      recommendation: "remediate",
      confidence: "0.74",
      exploitability: "medium",
      likelihood: "low",
      impact: "medium",
      completedAt: "2026-07-12T21:06:31Z",
    },
    remediation: {
      name: "gh-cs-evolve-b8e3d6-rem-3",
      attempt: 3,
      outcome: "changeset_too_large",
      success: false,
      completedAt: "2026-07-13T02:47:52Z",
    },
    attempts: { investigation: 2, remediation: 3 },
    lastFailureReason: "changeset_too_large: fix spans 3 packages and 41 files; exceeds the safe unattended-change budget",
    problems: [
      {
        kind: "failure",
        state: "stopped",
        stage: "remediation",
        title: "Remediation failed on attempt 3",
        code: "changeset_too_large",
        message: "fix spans 3 packages and 41 files; exceeds the safe unattended-change budget",
        hint: "Fix the cause, then use Retry to queue a new remediation.",
        run: "gh-cs-evolve-b8e3d6-rem-3",
      },
    ],
    completedAt: "2026-07-13T02:47:52Z",
  },
  {
    name: "dbot-design-system-1cd208",
    createdAt: "2026-07-10T03:14:27Z",
    integration: "github-bitwise",
    source: "dependabot",
    repository: {
      type: "github",
      url: "https://github.com/bitwise-media-group/design-system",
      name: "bitwise-media-group/design-system",
      defaultBranch: "main",
    },
    advisories: ["CVE-2026-4437", "CWE-1104"],
    ruleID: "npm/transitive-vuln",
    title: "Vulnerable transitive dependency with no reachable call path",
    description:
      "A deep transitive dependency ships a vulnerable code path that is never imported by this " +
      "package's entry points. No reachable path from first-party code.",
    severity: "low",
    alerts: [{ id: "alerts/59", url: "https://github.com/bitwise-media-group/design-system/security/dependabot/59" }],
    phase: "Dismissed",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-10T03:14:27Z" },
      { phase: "Enhanced", at: "2026-07-10T04:16:52Z" },
      { phase: "Investigating", at: "2026-07-10T04:19:15Z" },
      { phase: "Dismissed", at: "2026-07-10T04:44:08Z" },
    ],
    firstObservedAt: "2026-07-10T03:14:27Z",
    tracking: { issueNumber: 84, url: "https://github.com/bitwise-media-group/design-system/issues/84", state: "closed" },
    owners: ["design-platform"],
    priority: "low",
    investigation: {
      name: "dbot-design-system-1cd208-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "ignore",
      confidence: "0.98",
      exploitability: "none",
      likelihood: "none",
      impact: "low",
      completedAt: "2026-07-10T04:44:08Z",
    },
    attempts: { investigation: 1 },
    completedAt: "2026-07-10T04:44:08Z",
  },
  {
    name: "scc-non-org-iam-7d21e0",
    createdAt: "2026-07-15T09:12:40Z",
    integration: "google-cloud",
    source: "gcp-scc",
    // A cloud finding whose resource carried no ownership labels: the gate
    // handed it off for want of a repository, so it offers a recheck.
    cloudResource: {
      provider: "google",
      name: "//cloudresourcemanager.googleapis.com/projects/1234567890",
      type: "google.cloud.resourcemanager.Project",
      project: "projects/1234567890",
      displayName: "acme-media-prod",
    },
    advisories: ["category:NON_ORG_IAM_MEMBER"],
    ruleID: "NON_ORG_IAM_MEMBER",
    title: "Non org iam member",
    description:
      "A user outside of your organization has IAM permissions on a project, folder, or organization.\n\n" +
      "### Affected resource\n\n| | |\n| --- | --- |\n" +
      "| **Resource** | `//cloudresourcemanager.googleapis.com/projects/1234567890` |\n" +
      "| **Name** | acme-media-prod |\n| **Type** | `google.cloud.resourcemanager.Project` |\n\n" +
      "### Detector properties\n\n**`cli_remediation`**\n\n" +
      "- `gcloud projects remove-iam-policy-binding acme-media-prod --member=user:contractor@example.com --role=roles/viewer`\n\n" +
      "**`compliance_standards`**\n\n```yaml\ncis:\n- ids:\n  - \"1.1\"\n  version: \"2.0\"\n```\n\n" +
      "---\n*Finding `organizations/1/sources/2/findings/3`, reported by Google Cloud Security Command Center.*",
    severity: "high",
    alerts: [{ id: "organizations/1/sources/2/findings/3" }],
    phase: "HandedOff",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-15T09:12:40Z" },
      { phase: "Enhanced", at: "2026-07-15T10:12:41Z" },
      { phase: "HandedOff", at: "2026-07-15T10:12:42Z" },
    ],
    recheckable: true,
    firstObservedAt: "2026-07-15T09:12:40Z",
    owners: [],
    priority: "high",
    lastFailureReason: "finding has no identifiable repository",
    problems: [
      {
        kind: "failure",
        state: "stopped",
        stage: "repository",
        title: "No repository to work on",
        code: "no_repository",
        message: "finding has no identifiable repository",
        hint: "Use Recheck to look for the finding's repository again, naming it if you know it.",
      },
    ],
    completedAt: "2026-07-15T10:12:42Z",
  },
  {
    name: "ccs-prod-media-buckets-3391aa",
    createdAt: "2026-07-14T02:52:18Z",
    integration: "cloud-bitwise",
    source: "cloud-config-scan",
    // No repository: config findings have no repo to patch, so this finding
    // can never reach Queued/Remediating; it is handed to humans instead.
    advisories: ["CWE-284"],
    ruleID: "s3/public-read-policy",
    title: "Object storage bucket policy allows public read",
    description:
      "The media-archive bucket policy grants s3:GetObject to * . Contents are podcast masters " +
      "intended for the CDN origin only.",
    severity: "high",
    alerts: [{ id: "ccs/9174" }],
    phase: "HandedOff",
    phaseTimes: [
      { phase: "Opened", at: "2026-07-14T02:52:18Z" },
      { phase: "Enhanced", at: "2026-07-14T03:55:03Z" },
      { phase: "Investigating", at: "2026-07-14T03:57:26Z" },
      { phase: "HandedOff", at: "2026-07-14T04:20:44Z" },
    ],
    firstObservedAt: "2026-07-14T02:52:18Z",
    tracking: { issueNumber: 31, url: "https://github.com/bitwise-media-group/infrastructure/issues/31", state: "open" },
    owners: ["platform-ops"],
    enrichments: [
      {
        enhancer: "cmdb",
        owners: ["platform-ops"],
        attributes: { environment: "prod", system: "media-archive", tier: "2" },
        markdown: "Bucket `media-archive` (prod). Served via CDN origin-access; direct public read is unintended.",
        appliedAt: "2026-07-14T03:55:03Z",
      },
    ],
    priority: "high",
    investigation: {
      name: "ccs-prod-media-buckets-3391aa-inv-1",
      attempt: 1,
      outcome: "ok",
      recommendation: "manual",
      confidence: "0.85",
      exploitability: "high",
      likelihood: "medium",
      impact: "medium",
      completedAt: "2026-07-14T04:20:44Z",
    },
    attempts: { investigation: 1 },
    completedAt: "2026-07-14T04:20:44Z",
  },
];

const rollups: Rollup[] = [
  {
    scope: { type: "total" },
    firstProcessed: "2025-05-03T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      findings: 412,
      phases: { remediated: 231, failed: 38, dismissed: 96, handedoff: 41, deleted: 6 },
      recommendations: { remediate: 271, ignore: 97, manual: 44 },
      attempts: 507,
      stages: {
        investigation: {
          runs: 468,
          succeeded: 441,
          outcomes: { ok: 441, error: 19, timeout: 6, aborted: 2 },
          inputTokens: 96_400_000,
          outputTokens: 8_130_000,
          cacheReadTokens: 61_200_000,
          cacheCreationTokens: 12_800_000,
          costMicroUSD: 341_270_000,
          elapsedMilliseconds: 197_500_000,
          turns: 6_084,
        },
        remediation: {
          runs: 293,
          succeeded: 246,
          outcomes: { ok: 246, error: 24, changeset_too_large: 14, timeout: 7, aborted: 2 },
          inputTokens: 88_900_000,
          outputTokens: 11_600_000,
          cacheReadTokens: 47_300_000,
          cacheCreationTokens: 10_100_000,
          costMicroUSD: 412_940_000,
          elapsedMilliseconds: 331_200_000,
          turns: 9_842,
          estimate: {
            runs: 271,
            predictedTurns: 3_794,
            actualTurns: 9_105,
            predictedOutputTokens: 14_300_000,
            actualOutputTokens: 12_155_000,
          },
        },
      },
    },
    monthly: {
      "2025-06": { findings: 11, runs: 19, costMicroUSD: 21_400_000 },
      "2025-07": { findings: 18, runs: 31, costMicroUSD: 36_800_000 },
      "2025-08": { findings: 22, runs: 40, costMicroUSD: 44_100_000 },
      "2025-09": { findings: 25, runs: 45, costMicroUSD: 47_500_000 },
      "2025-10": { findings: 31, runs: 57, costMicroUSD: 58_200_000 },
      "2025-11": { findings: 29, runs: 52, costMicroUSD: 54_900_000 },
      "2025-12": { findings: 24, runs: 41, costMicroUSD: 43_300_000 },
      "2026-01": { findings: 35, runs: 63, costMicroUSD: 66_800_000 },
      "2026-02": { findings: 33, runs: 60, costMicroUSD: 61_400_000 },
      "2026-03": { findings: 39, runs: 72, costMicroUSD: 74_100_000 },
      "2026-04": { findings: 36, runs: 66, costMicroUSD: 69_500_000 },
      "2026-05": { findings: 41, runs: 77, costMicroUSD: 80_300_000 },
      "2026-06": { findings: 44, runs: 82, costMicroUSD: 85_600_000 },
      "2026-07": { findings: 24, runs: 56, costMicroUSD: 60_310_000 },
    },
  },
  {
    scope: { type: "repository", key: "bitwise-media-group/bitwise-site" },
    firstProcessed: "2025-05-03T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      findings: 104,
      phases: { remediated: 68, failed: 8, dismissed: 21, handedoff: 7 },
      recommendations: { remediate: 74, ignore: 22, manual: 8 },
      attempts: 131,
      stages: {
        investigation: { runs: 117, succeeded: 111, costMicroUSD: 84_600_000, elapsedMilliseconds: 48_900_000 },
        remediation: { runs: 81, succeeded: 70, costMicroUSD: 109_800_000, elapsedMilliseconds: 89_200_000 },
      },
    },
  },
  {
    scope: { type: "repository", key: "bitwise-media-group/evolve" },
    firstProcessed: "2025-05-10T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      findings: 87,
      phases: { remediated: 49, failed: 12, dismissed: 19, handedoff: 7 },
      recommendations: { remediate: 57, ignore: 21, manual: 9 },
      attempts: 118,
      stages: {
        investigation: { runs: 102, succeeded: 95, costMicroUSD: 76_100_000, elapsedMilliseconds: 44_800_000 },
        remediation: { runs: 66, succeeded: 51, costMicroUSD: 96_400_000, elapsedMilliseconds: 78_600_000 },
      },
    },
  },
  {
    scope: { type: "repository", key: "bitwise-media-group/dke-podcast" },
    firstProcessed: "2025-06-01T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      findings: 76,
      phases: { remediated: 47, failed: 6, dismissed: 17, handedoff: 6 },
      recommendations: { remediate: 51, ignore: 18, manual: 7 },
      attempts: 90,
      stages: {
        investigation: { runs: 84, succeeded: 80, costMicroUSD: 60_900_000, elapsedMilliseconds: 35_100_000 },
        remediation: { runs: 55, succeeded: 48, costMicroUSD: 74_300_000, elapsedMilliseconds: 60_400_000 },
      },
    },
  },
  {
    scope: { type: "repository", key: "bitwise-media-group/dotty" },
    firstProcessed: "2025-06-14T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      findings: 58,
      phases: { remediated: 33, failed: 5, dismissed: 14, handedoff: 6 },
      recommendations: { remediate: 38, ignore: 14, manual: 6 },
      attempts: 69,
      stages: {
        investigation: { runs: 63, succeeded: 60, costMicroUSD: 44_200_000, elapsedMilliseconds: 26_300_000 },
        remediation: { runs: 41, succeeded: 34, costMicroUSD: 56_100_000, elapsedMilliseconds: 46_900_000 },
      },
    },
  },
  {
    scope: { type: "repository", key: "bitwise-media-group/design-system" },
    firstProcessed: "2025-07-20T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      findings: 49,
      phases: { remediated: 21, failed: 4, dismissed: 18, handedoff: 6 },
      recommendations: { remediate: 26, ignore: 17, manual: 6 },
      attempts: 55,
      stages: {
        investigation: { runs: 52, succeeded: 50, costMicroUSD: 36_800_000, elapsedMilliseconds: 21_500_000 },
        remediation: { runs: 26, succeeded: 22, costMicroUSD: 34_900_000, elapsedMilliseconds: 28_700_000 },
      },
    },
  },
  {
    scope: { type: "repository", key: "bitwise-media-group/gh-claude" },
    firstProcessed: "2025-08-02T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      findings: 38,
      phases: { remediated: 13, failed: 3, dismissed: 7, handedoff: 9 },
      recommendations: { remediate: 25, ignore: 5, manual: 8 },
      attempts: 44,
      stages: {
        investigation: { runs: 50, succeeded: 45, costMicroUSD: 38_700_000, elapsedMilliseconds: 20_900_000 },
        remediation: { runs: 24, succeeded: 21, costMicroUSD: 41_400_000, elapsedMilliseconds: 27_400_000 },
      },
    },
  },
  {
    scope: { type: "harness", key: "claude-code" },
    firstProcessed: "2025-05-03T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      stages: {
        investigation: {
          runs: 391,
          succeeded: 372,
          outcomes: { ok: 372, error: 13, timeout: 4, aborted: 2 },
          inputTokens: 81_200_000,
          outputTokens: 6_900_000,
          cacheReadTokens: 53_400_000,
          cacheCreationTokens: 10_700_000,
          costMicroUSD: 288_400_000,
          elapsedMilliseconds: 162_300_000,
        },
        remediation: {
          runs: 251,
          succeeded: 214,
          outcomes: { ok: 214, error: 18, changeset_too_large: 12, timeout: 5, aborted: 2 },
          inputTokens: 77_800_000,
          outputTokens: 10_200_000,
          cacheReadTokens: 41_600_000,
          cacheCreationTokens: 8_800_000,
          costMicroUSD: 356_200_000,
          elapsedMilliseconds: 283_900_000,
        },
      },
    },
  },
  {
    scope: { type: "harness", key: "codex-cli" },
    firstProcessed: "2026-02-11T00:00:00Z",
    lastProcessed: "2026-07-19T22:10:00Z",
    bucket: {
      stages: {
        investigation: {
          runs: 77,
          succeeded: 69,
          outcomes: { ok: 69, error: 6, timeout: 2 },
          inputTokens: 15_200_000,
          outputTokens: 1_230_000,
          cacheReadTokens: 7_800_000,
          cacheCreationTokens: 2_100_000,
          costMicroUSD: 52_870_000,
          elapsedMilliseconds: 35_200_000,
        },
        remediation: {
          runs: 42,
          succeeded: 32,
          outcomes: { ok: 32, error: 6, changeset_too_large: 2, timeout: 2 },
          inputTokens: 11_100_000,
          outputTokens: 1_400_000,
          cacheReadTokens: 5_700_000,
          cacheCreationTokens: 1_300_000,
          costMicroUSD: 56_740_000,
          elapsedMilliseconds: 47_300_000,
        },
      },
    },
  },
  {
    scope: { type: "model", key: "claude-fable-5" },
    firstProcessed: "2026-01-15T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      stages: {
        investigation: {
          runs: 168,
          succeeded: 163,
          outcomes: { ok: 163, error: 4, timeout: 1 },
          inputTokens: 38_400_000,
          outputTokens: 3_400_000,
          cacheReadTokens: 26_100_000,
          cacheCreationTokens: 5_400_000,
          costMicroUSD: 168_300_000,
          elapsedMilliseconds: 63_800_000,
        },
        remediation: {
          runs: 121,
          succeeded: 109,
          outcomes: { ok: 109, error: 7, changeset_too_large: 4, timeout: 1 },
          inputTokens: 41_700_000,
          outputTokens: 5_600_000,
          cacheReadTokens: 22_900_000,
          cacheCreationTokens: 4_900_000,
          costMicroUSD: 224_600_000,
          elapsedMilliseconds: 118_500_000,
        },
      },
    },
  },
  {
    scope: { type: "model", key: "claude-opus-5" },
    firstProcessed: "2025-05-03T00:00:00Z",
    lastProcessed: "2026-07-21T08:45:00Z",
    bucket: {
      stages: {
        investigation: {
          runs: 214,
          succeeded: 198,
          outcomes: { ok: 198, error: 11, timeout: 4, aborted: 1 },
          inputTokens: 44_800_000,
          outputTokens: 3_900_000,
          cacheReadTokens: 27_700_000,
          cacheCreationTokens: 5_800_000,
          costMicroUSD: 148_100_000,
          elapsedMilliseconds: 104_600_000,
        },
        remediation: {
          runs: 148,
          succeeded: 121,
          outcomes: { ok: 121, error: 15, changeset_too_large: 9, timeout: 2, aborted: 1 },
          inputTokens: 41_200_000,
          outputTokens: 5_300_000,
          cacheReadTokens: 21_100_000,
          cacheCreationTokens: 4_500_000,
          costMicroUSD: 165_300_000,
          elapsedMilliseconds: 178_400_000,
        },
      },
    },
  },
  {
    scope: { type: "model", key: "claude-haiku-4-5" },
    firstProcessed: "2025-09-20T00:00:00Z",
    lastProcessed: "2026-07-20T17:32:00Z",
    bucket: {
      stages: {
        investigation: {
          runs: 86,
          succeeded: 80,
          outcomes: { ok: 80, error: 4, timeout: 1, aborted: 1 },
          inputTokens: 13_200_000,
          outputTokens: 830_000,
          cacheReadTokens: 7_400_000,
          cacheCreationTokens: 1_600_000,
          costMicroUSD: 24_870_000,
          elapsedMilliseconds: 29_100_000,
        },
        remediation: {
          runs: 24,
          succeeded: 16,
          outcomes: { ok: 16, error: 4, changeset_too_large: 3, timeout: 1 },
          inputTokens: 6_000_000,
          outputTokens: 700_000,
          cacheReadTokens: 3_500_000,
          cacheCreationTokens: 700_000,
          costMicroUSD: 23_040_000,
          elapsedMilliseconds: 28_900_000,
        },
      },
    },
  },
];

export function mockDataset(): OfflineDataset {
  // Deep-clone so demo actions can mutate freely and "reset" is a re-call.
  return JSON.parse(
    JSON.stringify({
      generatedAt: "2026-07-21T08:45:00Z",
      namespace: "patchy",
      version: "v0.7.2",
      findings: [...findings, ...backlog(findings)],
      rollups: withScale(rollups),
    }),
  ) as OfflineDataset;
}

// investigationTranscript is a representative analysis conversation for the
// demo kit and the offline snapshot, which never reach a server.
const investigationTranscript: TranscriptTurn[] = [
  {
    seq: 1,
    role: "system",
    kind: "notice",
    at: "2026-07-21T08:31:02Z",
    text: "session 5e3f9a1c-8b2d-4f6e-9c7a-1d2e3f4a5b6c started",
  },
  {
    seq: 2,
    role: "assistant",
    kind: "thinking",
    at: "2026-07-21T08:31:04Z",
    text: "The alert points at a template render. I need to know whether the value reaching it is attacker-controlled, and whether anything escapes it on the way.",
  },
  {
    seq: 3,
    role: "assistant",
    kind: "text",
    at: "2026-07-21T08:31:06Z",
    text: "Starting with the reported location, then tracing the parameter back to its entry point.",
  },
  {
    seq: 4,
    role: "assistant",
    kind: "tool_use",
    tool: "Read",
    id: "toolu_01",
    path: "src/routes/orders.js",
    at: "2026-07-21T08:31:07Z",
    text: "src/routes/orders.js",
  },
  {
    seq: 5,
    role: "user",
    kind: "tool_result",
    id: "toolu_01",
    at: "2026-07-21T08:31:08Z",
    text: "12\u2192// GET /orders/:id renders one order's confirmation page.\n    13\u2192router.get('/orders/:id', async (req, res) => {\n    14\u2192  const order = await lookup(req.params.id);\n    15\u2192  res.send(render(`<h1>Order ${order.reference}</h1>`));\n    16\u2192});",
  },
  {
    seq: 6,
    role: "assistant",
    kind: "tool_use",
    tool: "Grep",
    id: "toolu_02",
    at: "2026-07-21T08:31:11Z",
    text: "reference\\s*=",
  },
  {
    seq: 7,
    role: "user",
    kind: "tool_result",
    id: "toolu_02",
    at: "2026-07-21T08:31:12Z",
    text: "src/models/order.js:41:  this.reference = body.reference;",
  },
  {
    seq: 8,
    role: "assistant",
    kind: "tool_use",
    tool: "Bash",
    id: "toolu_03",
    syntax: "shell",
    at: "2026-07-21T08:31:15Z",
    text: "git log -S 'order.reference' --oneline -- src/models/order.js",
  },
  {
    seq: 9,
    role: "user",
    kind: "tool_result",
    id: "toolu_03",
    at: "2026-07-21T08:31:17Z",
    text: "9c1f20a feat(orders): accept a customer reference on create",
  },
  {
    seq: 10,
    role: "assistant",
    kind: "text",
    at: "2026-07-21T08:31:20Z",
    text: "Confirmed reachable: `reference` is written straight from the request body and interpolated into HTML with no escaping:\n\n```js\nthis.reference = body.reference; // untrusted\nres.send(render(`<h1>Order ${order.reference}</h1>`));\n```\n\nWriting the report.",
  },
  {
    seq: 11,
    role: "assistant",
    kind: "tool_use",
    tool: "Write",
    id: "toolu_04",
    path: "/workspace/reports/investigation.md",
    at: "2026-07-21T08:31:22Z",
    text: "---\nverdict: true_positive\nconfidence: high\n---\n\n# Reflected XSS in the order page\n\n`reference` flows from `POST /orders` into `render()` unescaped.\n",
  },
];

// remediationTranscript is the matching fix conversation.
const remediationTranscript: TranscriptTurn[] = [
  {
    seq: 1,
    role: "system",
    kind: "notice",
    at: "2026-07-21T09:02:00Z",
    text: "session 7a1b2c3d-4e5f-4a6b-8c9d-0e1f2a3b4c5d started",
  },
  {
    seq: 2,
    role: "assistant",
    kind: "text",
    at: "2026-07-21T09:02:03Z",
    text: "Escaping the interpolated value at the sink, then checking nothing else renders it raw.",
  },
  {
    seq: 3,
    role: "assistant",
    kind: "tool_use",
    tool: "Edit",
    id: "toolu_11",
    path: "src/routes/orders.js",
    syntax: "diff",
    at: "2026-07-21T09:02:05Z",
    text: "-  res.send(render(`<h1>Order ${order.reference}</h1>`));\n+  res.send(render(`<h1>Order ${escapeHtml(order.reference)}</h1>`));",
  },
  {
    seq: 4,
    role: "user",
    kind: "tool_result",
    id: "toolu_11",
    at: "2026-07-21T09:02:06Z",
    text: "The file src/routes/orders.js has been updated.",
  },
  {
    seq: 5,
    role: "assistant",
    kind: "tool_use",
    tool: "Bash",
    id: "toolu_12",
    syntax: "shell",
    at: "2026-07-21T09:02:09Z",
    text: "npm test -- --runInBand",
  },
  {
    seq: 6,
    role: "user",
    kind: "tool_result",
    id: "toolu_12",
    at: "2026-07-21T09:02:44Z",
    text: "Test Suites: 24 passed, 24 total\nTests:       181 passed, 181 total",
  },
  {
    seq: 7,
    role: "assistant",
    kind: "text",
    at: "2026-07-21T09:02:47Z",
    text: "Suite is green. Committing the fix and writing the report.",
  },
];

// mockTranscript returns a canned conversation for demo and snapshot modes,
// which have no server to stream from.
export function mockTranscript(
  _finding: string,
  kind: "investigation" | "remediation",
): TranscriptTurn[] {
  const turns = kind === "investigation" ? investigationTranscript : remediationTranscript;
  return JSON.parse(JSON.stringify(turns)) as TranscriptTurn[];
}

// mockArchivePatch is the demo kit's archived remediation patch.
const mockArchivePatch = `From 3f1c2d9e Mon Sep 17 00:00:00 2001
From: patchy <patchy@example.com>
Subject: [PATCH] fix(feeds): disable DTD processing in the feed parser

---
 internal/feeds/parse.go | 3 ++-
 1 file changed, 2 insertions(+), 1 deletion(-)

diff --git a/internal/feeds/parse.go b/internal/feeds/parse.go
--- a/internal/feeds/parse.go
+++ b/internal/feeds/parse.go
@@ -14,7 +14,8 @@ func Parse(r io.Reader) (*Feed, error) {
 \tdec := xml.NewDecoder(r)
-\tdec.Strict = false
+\tdec.Strict = true
+\tdec.Entity = nil
 \tvar f Feed
`;

// mockArchiveURL stands in for the archive route in demo and snapshot modes:
// the object is built in the browser and served from a blob URL, so the
// archived playback path (gunzip, JSONL decode) runs for real offline. The
// transcript is gzipped JSONL in the archive's own turn format, version field
// included.
export async function mockArchiveURL(
  finding: string,
  kind: "investigation" | "remediation",
  object: ArchiveObject,
): Promise<PresignedURL> {
  let blob: Blob;
  switch (object) {
    case "transcript": {
      const jsonl = mockTranscript(finding, kind)
        .map((t) => JSON.stringify({ v: 1, ...t }))
        .join("\n");
      const gz = new Blob([jsonl]).stream().pipeThrough(new CompressionStream("gzip"));
      blob = new Blob([await new Response(gz).arrayBuffer()], { type: "application/gzip" });
      break;
    }
    case "patch":
      blob = new Blob([mockArchivePatch], { type: "application/mbox" });
      break;
    case "report": {
      const run = findings.find((f) => f.name === finding)?.[kind];
      blob = new Blob([`---\nmock: frontmatter\n---\n${run?.report ?? ""}`], { type: "text/markdown" });
      break;
    }
    default:
      blob = new Blob([JSON.stringify({ version: 1, kind, run: { name: finding } }, null, 2)], {
        type: "application/json",
      });
  }
  return {
    url: URL.createObjectURL(blob),
    expiresAt: new Date(Date.now() + 5 * 60_000).toISOString(),
  };
}
