import { describe, expect, test } from "bun:test";
import { availableActions } from "./actions";
import type { Finding, Problem } from "./types";

const done = "2026-07-14T04:20:44Z";

function finding(f: Partial<Finding>): Finding {
  return { name: "fnd-1", advisories: ["CWE-284"], ...f } as Finding;
}

// The server's internal/action Available is the source of truth; these pin
// the mirror for the hand-off verbs, where a wrong button is a silent no-op.
describe("availableActions on hand-offs", () => {
  test("a hand-off with no repository offers recheck, not approve", () => {
    const f = finding({ phase: "HandedOff", completedAt: done, recheckable: true });
    expect(availableActions(f)).toEqual(["recheck"]);
  });

  test("a revivable hand-off offers approve", () => {
    const f = finding({
      phase: "HandedOff",
      completedAt: done,
      repository: { type: "github", url: "https://github.com/acme/shop", name: "acme/shop" },
      investigation: { name: "fnd-1-inv-1", attempt: 1 } as Finding["investigation"],
    });
    expect(availableActions(f)).toEqual(["approve"]);
  });

  test("a hand-off with a repository but no investigation offers nothing", () => {
    const f = finding({
      phase: "HandedOff",
      completedAt: done,
      repository: { type: "github", url: "https://github.com/acme/shop" },
    });
    expect(availableActions(f)).toEqual([]);
  });

  test("a pending recheck hides the button", () => {
    const f = finding({
      phase: "HandedOff",
      completedAt: done,
      recheckable: true,
      recheck: { by: "op", at: "2026-07-14T05:00:00Z" },
    });
    expect(availableActions(f)).toEqual([]);
  });

  test("a consumed recheck offers it again", () => {
    const f = finding({
      phase: "HandedOff",
      completedAt: done,
      recheckable: true,
      recheck: { by: "op", at: "2026-07-14T04:00:00Z" },
    });
    expect(availableActions(f)).toEqual(["recheck"]);
  });
});

// A stalled forge operation (internal/action: RetryAvailable/RetryPending)
// takes a retry in whatever phase the finding waits in.
describe("availableActions on forge errors", () => {
  const stalledPush: Problem = {
    kind: "forge",
    state: "blocked",
    stage: "remediation",
    operation: "push the fix",
    title: "Couldn't push the fix: a ruleset or branch protection rejected it",
    code: "RuleViolation",
    attempts: 1,
    stalledAt: done,
  };

  test("a stalled push offers retry while Remediating", () => {
    const f = finding({ phase: "Remediating", problems: [stalledPush] });
    expect(availableActions(f)).toContain("retry");
  });

  test("a retry made after the stall hides the button", () => {
    const f = finding({
      phase: "Remediating",
      problems: [stalledPush],
      retry: { by: "alice", at: "2026-07-14T05:00:00Z" },
    });
    expect(availableActions(f)).not.toContain("retry");
  });

  test("an operation still retrying by itself offers no retry", () => {
    const f = finding({
      phase: "Remediating",
      problems: [{ ...stalledPush, state: "retrying", stalledAt: undefined, retryAt: "2026-07-14T04:30:00Z" }],
    });
    expect(availableActions(f)).not.toContain("retry");
  });
});
