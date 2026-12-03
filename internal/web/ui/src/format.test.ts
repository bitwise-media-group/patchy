import { describe, expect, test } from "bun:test";
import { isBlocked, problemStatus, problemTab, problemText, rateLimitText, requesterName } from "./format";
import type { Problem } from "./types";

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

describe("problems", () => {
  const now = Date.parse("2026-07-21T08:51:00Z");
  const failed: Problem = {
    kind: "failure",
    state: "stopped",
    stage: "remediation",
    title: "Remediation failed on attempt 2",
    code: "commit_failed",
    message: "commit.sh failed: exit status 1:\nThe following paths are ignored",
  };
  const push: Problem = {
    kind: "forge",
    state: "blocked",
    stage: "remediation",
    operation: "push the fix",
    title: "Couldn't push the fix: a ruleset or branch protection rejected it",
    code: "RuleViolation",
    attempts: 1,
    stalledAt: "2026-07-21T08:50:00Z",
  };

  test("each problem points at the tab that holds its stage", () => {
    expect(problemTab(failed)).toBe("remediation");
    expect(problemTab({ ...failed, stage: "investigation" })).toBe("investigation");
    expect(problemTab({ ...failed, stage: "review" })).toBe("remediation");
    expect(problemTab({ ...failed, stage: "repository" })).toBeNull();
    expect(problemTab({ ...push, stage: "tracking" })).toBeNull();
  });

  test("the tooltip is one line and capped", () => {
    expect(problemText(failed)).toBe(
      "Remediation failed on attempt 2 (commit_failed): commit.sh failed: exit status 1: The following paths are ignored",
    );
    const long = problemText({ ...failed, message: "x".repeat(500) }, 60);
    expect(long).toHaveLength(60);
    expect(long).toEndWith("…");
  });

  test("a blocked request asks for a retry", () => {
    expect(problemStatus(push, now)).toBe("patchy stopped retrying after 1 attempt. Fix the cause, then use Retry.");
    expect(isBlocked([failed, push])).toBe(true);
    expect(isBlocked([failed])).toBe(false);
  });

  test("a retrying request says when", () => {
    const text = problemStatus({ ...push, state: "retrying", attempts: 3, retryAt: "2026-07-21T08:53:00Z" }, now);
    expect(text).toStartWith("Retrying at ");
    expect(text).toEndWith("(in 2m, 3 attempts so far).");
  });

  test("a stopped finding has no status line: its hint says what to do", () => {
    expect(problemStatus(failed, now)).toBe("");
  });

  test("a sweep patchy reruns by itself says so, without counting attempts", () => {
    const sweep: Problem = { kind: "error", state: "retrying", stage: "delivery", title: "Couldn't sweep" };
    expect(problemStatus(sweep, now)).toBe("patchy tries again by itself.");
    expect(problemStatus({ ...sweep, state: "skipped" }, now)).toBe("");
  });
});

describe("requesterName", () => {
  test("patchy's own recovery requests read as automatic recovery", () => {
    expect(requesterName("system:patchy")).toBe("automatic recovery");
    expect(requesterName("op@acme.test")).toBe("op@acme.test");
    expect(requesterName(undefined)).toBe("someone");
  });
});
