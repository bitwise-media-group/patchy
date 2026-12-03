import { describe, expect, test } from "bun:test";
import { failureHeadline, failureTab, failureText, forgeErrorStatus, forgeErrorTitle, rateLimitText } from "./format";

describe("rateLimitText", () => {
  const now = Date.parse("2026-07-21T08:51:00Z");

  test("names the limit, the held write and when it is retried", () => {
    const text = rateLimitText(
      { until: "2026-07-21T09:31:12Z", reason: "secondary", operation: "open the pull request" },
      now,
    );
    expect(text).toStartWith("Held by GitHub's secondary rate limit. patchy will open the pull request at ");
    expect(text).toEndWith("(in 40m).");
  });

  test("a deadline already past reads shortly", () => {
    expect(rateLimitText({ until: "2026-07-21T08:00:00Z", reason: "paced", operation: "open the tracking issue" }, now))
      .toBe("Held by patchy's pacing of GitHub writes. patchy will open the tracking issue shortly.");
  });
});

describe("failure", () => {
  const commit = {
    stage: "remediation" as const,
    run: "fnd-rem-2",
    attempt: 2,
    outcome: "commit_failed",
    message: "commit.sh failed: exit status 1:\nThe following paths are ignored",
  };

  test("names the stage and attempt, and points at its tab", () => {
    expect(failureHeadline(commit)).toBe("Remediation failed on attempt 2");
    expect(failureTab(commit)).toBe("remediation");
    expect(failureHeadline({ stage: "investigation" })).toBe("Investigation failed");
    expect(failureTab({ stage: "investigation" })).toBe("investigation");
  });

  test("a closed pull request belongs to the remediation tab", () => {
    expect(failureHeadline({ stage: "review" })).toBe("Pull request closed without merging");
    expect(failureTab({ stage: "review" })).toBe("remediation");
  });

  test("a repository hand-off has no run to point at", () => {
    expect(failureTab({ stage: "repository", outcome: "no_repository" })).toBeNull();
  });

  test("the tooltip is one line and capped", () => {
    expect(failureText(commit)).toBe(
      "Remediation failed on attempt 2 (commit_failed): commit.sh failed: exit status 1: The following paths are ignored",
    );
    const long = failureText({ ...commit, message: "x".repeat(500) }, 60);
    expect(long).toHaveLength(60);
    expect(long).toEndWith("…");
  });
});

describe("forge errors", () => {
  const now = Date.parse("2026-07-21T08:51:00Z");
  const base = {
    operation: "push the fix",
    reason: "RuleViolation" as const,
    attempts: 1,
    firstFailedAt: "2026-07-21T08:50:00Z",
    lastFailedAt: "2026-07-21T08:50:00Z",
  };

  test("the title says what failed and why", () => {
    expect(forgeErrorTitle(base)).toBe("Couldn't push the fix: a ruleset or branch protection rejected it");
  });

  test("a stalled error asks for a retry", () => {
    expect(forgeErrorStatus({ ...base, stalledAt: "2026-07-21T08:50:00Z" }, now)).toBe(
      "patchy stopped retrying after 1 attempt. Fix the cause, then use Retry.",
    );
  });

  test("a retrying error says when", () => {
    const text = forgeErrorStatus({ ...base, reason: "Unavailable", attempts: 3, retryAt: "2026-07-21T08:53:00Z" }, now);
    expect(text).toStartWith("Retrying at ");
    expect(text).toEndWith("(in 2m, 3 attempts so far).");
  });
});
