import { describe, expect, test } from "bun:test";
import { rateLimitText } from "./format";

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
