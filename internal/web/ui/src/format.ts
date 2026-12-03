// Formatting helpers. Absent figures render as a dash, never as false zeros.

import type { Failure, ForgeError, HoldReason, Level, Phase, RateLimit, Recommendation, Usage } from "./types";

export const DASH = "–";

// PHASE_LABELS: mono-friendly lowercase labels matching the projected
// GitHub label vocabulary (security-finding: awaiting-approval, …).
export const PHASE_LABELS: Record<Phase, string> = {
  Opened: "opened",
  Enhanced: "enhanced",
  Investigating: "investigating",
  AwaitingApproval: "awaiting-approval",
  Queued: "queued",
  Remediating: "remediating",
  InReview: "in-review",
  Remediated: "remediated",
  Failed: "failed",
  Dismissed: "dismissed",
  HandedOff: "handed-off",
};

// PHASE_TITLES are the reading labels for prose and navigation, where the
// label vocabulary above would read as code.
export const PHASE_TITLES: Record<Phase, string> = {
  Opened: "Opened",
  Enhanced: "Enhanced",
  Investigating: "Investigating",
  AwaitingApproval: "Awaiting approval",
  Queued: "Queued",
  Remediating: "Remediating",
  InReview: "In review",
  Remediated: "Remediated",
  Failed: "Failed",
  Dismissed: "Dismissed",
  HandedOff: "Handed off",
};

export const SEVERITY_TITLES: Record<Level, string> = {
  critical: "Critical",
  high: "High",
  medium: "Medium",
  low: "Low",
};

export const VERDICT_TITLES: Record<Recommendation, string> = {
  remediate: "Remediate",
  ignore: "Ignore",
  manual: "Needs a person",
};

export function formatDate(iso?: string): string {
  if (!iso) return DASH;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return DASH;
  return d.toLocaleString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

// formatDay renders a calendar date without the time ("3 May 2025").
export function formatDay(iso?: string): string {
  if (!iso) return DASH;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return DASH;
  return d.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
}

// formatAgo renders a compact relative time ("3h ago", "12d ago").
export function formatAgo(iso?: string, now = Date.now()): string {
  if (!iso) return DASH;
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) return DASH;
  const s = Math.max(0, Math.round((now - t) / 1000));
  if (s < 60) return `${s}s ago`;
  const m = Math.round(s / 60);
  if (m < 60) return `${m}m ago`;
  const h = Math.round(m / 60);
  if (h < 48) return `${h}h ago`;
  const d = Math.round(h / 24);
  if (d < 60) return `${d}d ago`;
  return `${Math.round(d / 30)}mo ago`;
}

// formatIn renders a compact time to come ("in 3h", "in 12d"); a time
// already past reads "now".
export function formatIn(iso?: string, now = Date.now()): string {
  if (!iso) return DASH;
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) return DASH;
  const s = Math.round((t - now) / 1000);
  if (s <= 0) return "now";
  if (s < 60) return `in ${s}s`;
  const m = Math.round(s / 60);
  if (m < 60) return `in ${m}m`;
  const h = Math.round(m / 60);
  if (h < 48) return `in ${h}h`;
  return `in ${Math.round(h / 24)}d`;
}

// RATE_LIMIT_TITLES names what is holding a GitHub write back.
const RATE_LIMIT_TITLES: Record<RateLimit["reason"], string> = {
  secondary: "GitHub's secondary rate limit",
  primary: "GitHub's hourly request limit",
  paced: "patchy's pacing of GitHub writes",
};

// rateLimitText describes a held GitHub write: "Held by GitHub's secondary
// rate limit. patchy will open the pull request at 21 Jul 2026, 09:31 (in
// 40m)." A deadline already past reads "shortly".
export function rateLimitText(hold: RateLimit, now = Date.now()): string {
  const by = RATE_LIMIT_TITLES[hold.reason] ?? "a GitHub rate limit";
  const what = hold.operation ?? "retry";
  const t = new Date(hold.until).getTime();
  if (Number.isNaN(t) || t <= now) return `Held by ${by}. patchy will ${what} shortly.`;
  return `Held by ${by}. patchy will ${what} at ${formatDate(hold.until)} (${formatIn(hold.until, now)}).`;
}

// failureHeadline names what stopped a finding: "Remediation failed on
// attempt 2", "No repository to work on".
export function failureHeadline(f: Failure): string {
  switch (f.stage) {
    case "repository":
      return "No repository to work on";
    case "review":
      return "Pull request closed without merging";
    default: {
      const stage = f.stage === "investigation" ? "Investigation" : "Remediation";
      return f.attempt ? `${stage} failed on attempt ${f.attempt}` : `${stage} failed`;
    }
  }
}

// failureTab is the detail tab that holds the failed stage's runs, or null
// when no tab says more than the failure itself.
export function failureTab(f: Failure): "investigation" | "remediation" | null {
  switch (f.stage) {
    case "investigation":
      return "investigation";
    case "remediation":
    case "review":
      return "remediation";
    default:
      return null;
  }
}

// failureText is the one-line form for a tooltip: the headline, the outcome
// code and the message, cut to max characters.
export function failureText(f: Failure, max = 240): string {
  let s = failureHeadline(f);
  if (f.outcome) s += ` (${f.outcome})`;
  if (f.message && f.stage !== "review") s += `: ${f.message.replace(/\s+/g, " ").trim()}`;
  return s.length > max ? `${s.slice(0, max - 1)}…` : s;
}

// FORGE_REASON_TITLES says, in a phrase, why a forge request failed.
const FORGE_REASON_TITLES: Record<ForgeError["reason"], string> = {
  Unauthorized: "the forge rejected patchy's credential",
  Forbidden: "patchy lacks the permission",
  NotInstalled: "the App is not installed on the repository",
  NotFound: "the forge could not find it",
  Gone: "it was deleted or turned off",
  Archived: "the repository is archived",
  RuleViolation: "a ruleset or branch protection rejected it",
  Invalid: "the forge rejected the request",
  Unavailable: "the forge is unavailable",
};

// forgeErrorTitle heads a forge error: "Couldn't push the fix: a ruleset or
// branch protection rejected it".
export function forgeErrorTitle(e: ForgeError): string {
  return `Couldn't ${e.operation}: ${FORGE_REASON_TITLES[e.reason] ?? e.reason}`;
}

// forgeErrorStatus says what happens next: patchy retries by itself, or
// waits for a human retry.
export function forgeErrorStatus(e: ForgeError, now = Date.now()): string {
  const tries = e.attempts === 1 ? "1 attempt" : `${e.attempts} attempts`;
  if (e.stalledAt) {
    return `patchy stopped retrying after ${tries}. Fix the cause, then use Retry.`;
  }
  if (!e.retryAt || new Date(e.retryAt).getTime() <= now) return `Retrying shortly (${tries} so far).`;
  return `Retrying at ${formatDate(e.retryAt)} (${formatIn(e.retryAt, now)}, ${tries} so far).`;
}

// formatConfidence renders the CRD's decimal string ("0.93") as "93%".
export function formatConfidence(confidence?: string): string {
  if (confidence === undefined || confidence === "") return DASH;
  const n = Number(confidence);
  if (Number.isNaN(n)) return DASH;
  return `${Math.round(n * 100)}%`;
}

export function confidencePercent(confidence?: string): number {
  const n = Number(confidence);
  return Number.isNaN(n) ? 0 : Math.max(0, Math.min(100, n * 100));
}

// formatMicroUSD renders exact micro-USD integers as dollars.
export function formatMicroUSD(micro?: number): string {
  if (micro === undefined) return DASH;
  const usd = micro / 1_000_000;
  if (usd >= 1000) {
    return `$${usd.toLocaleString(undefined, { maximumFractionDigits: 0 })}`;
  }
  return `$${usd.toFixed(2)}`;
}

// formatTokens abbreviates token sums ("21.5B", "1.2M", "84k").
export function formatTokens(tokens?: number): string {
  if (tokens === undefined) return DASH;
  if (tokens >= 1_000_000_000) return `${(tokens / 1_000_000_000).toFixed(1)}B`;
  if (tokens >= 1_000_000) return `${(tokens / 1_000_000).toFixed(1)}M`;
  if (tokens >= 1_000) return `${Math.round(tokens / 1_000)}k`;
  return String(tokens);
}

// totalTokens sums a usage block's token figures; undefined when nothing
// was reported (so it renders as a dash, not a false zero).
export function totalTokens(u?: Usage): number | undefined {
  if (!u) return undefined;
  const sum = (u.inputTokens ?? 0) + (u.outputTokens ?? 0) + (u.cacheReadTokens ?? 0) + (u.cacheCreationTokens ?? 0);
  return sum > 0 ? sum : undefined;
}

// usageBreakdown is the tooltip/detail split behind a summed token figure.
export function usageBreakdown(u?: Usage): string | undefined {
  if (!u || totalTokens(u) === undefined) return undefined;
  const cache = (u.cacheReadTokens ?? 0) + (u.cacheCreationTokens ?? 0);
  return `in ${formatTokens(u.inputTokens ?? 0)} · out ${formatTokens(u.outputTokens ?? 0)} · cache ${formatTokens(cache)}`;
}

// formatMs renders a millisecond sum or average as a compact duration.
export function formatMs(ms?: number): string {
  if (ms === undefined || Number.isNaN(ms)) return DASH;
  if (ms < 1000) return `${Math.round(ms)}ms`;
  const s = ms / 1000;
  if (s < 90) return `${s.toFixed(s < 10 ? 1 : 0)}s`;
  const m = s / 60;
  if (m < 90) return `${m.toFixed(0)}m`;
  return `${(m / 60).toFixed(1)}h`;
}

// formatPercent renders a 0–1 ratio ("62%"); undefined (0/0) is a dash.
export function formatPercent(ratio?: number): string {
  if (ratio === undefined || Number.isNaN(ratio)) return DASH;
  return `${Math.round(ratio * 100)}%`;
}

// formatMonth renders a rollup month key ("2026-07") as "Jul 26".
export function formatMonth(key: string): string {
  const [y, m] = key.split("-").map(Number);
  if (!y || !m) return key;
  const d = new Date(Date.UTC(y, m - 1, 1));
  return d.toLocaleString(undefined, { month: "short", year: "2-digit", timeZone: "UTC" });
}

// plural counts a noun: "1 finding", "2,000 findings".
export function plural(n: number, one: string, many: string): string {
  return `${formatCount(n)} ${n === 1 ? one : many}`;
}

export function formatCount(n?: number): string {
  if (n === undefined) return DASH;
  return n.toLocaleString();
}

// skew is how far an actual figure ran over (positive) or under (negative)
// its prediction, as a 0-centred ratio. Undefined when there is nothing to
// compare against: a zero prediction has no meaningful percentage.
export function skew(predicted?: number, actual?: number): number | undefined {
  if (!predicted || actual === undefined) return undefined;
  return actual / predicted - 1;
}

// formatSkew renders a skew ratio with an explicit sign ("+183%", "-18%",
// "on target"). The sign is the point: it says which way the estimate was
// wrong, so it is never dropped for positive values.
export function formatSkew(ratio?: number): string {
  if (ratio === undefined || Number.isNaN(ratio)) return DASH;
  const pct = Math.round(ratio * 100);
  if (pct === 0) return "on target";
  return `${pct > 0 ? "+" : ""}${pct}%`;
}

// skewTone maps a skew onto a rendering tone. Small misses are unremarkable;
// the tone only escalates once an estimate is wrong enough to matter for
// scheduling or approval.
export function skewTone(ratio?: number): "neutral" | "amber" | "red" {
  if (ratio === undefined || Number.isNaN(ratio)) return "neutral";
  const m = Math.abs(ratio);
  if (m >= 1) return "red";
  if (m >= 0.25) return "amber";
  return "neutral";
}

// holdText explains one approval hold in the reviewer's terms: what they are
// being asked to decide, not the enum name.
export function holdText(reason: HoldReason): string {
  switch (reason) {
    case "breakingChangeAvailable":
      return "a better fix exists but would break external callers";
    case "lowConfidence":
      return "the investigation's confidence is below the automation threshold";
    case "exceedsAutomatedTurns":
      return "the fix is predicted to need more turns than run unattended";
    case "exceedsAutomatedTokens":
      return "the fix is predicted to need more output tokens than run unattended";
    case "secretRotation":
      return "it is a leaked secret: rotate the credential first, since the fix only removes it from the code";
    default:
      return reason;
  }
}
