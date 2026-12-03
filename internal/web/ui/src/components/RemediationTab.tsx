import type { Finding } from "../types";
import { DASH, formatDate, rateLimitText } from "../format";
import { Icon } from "./icons";
import { ArchiveLink } from "./ArchiveLink";
import { Markdown } from "./Markdown";
import { Pill, outcomeLabel } from "./Pills";
import { PullRequestCard } from "./PullRequest";
import { BudgetRows, RunAccountingRows } from "./RunUsage";
import { Conversation } from "./Transcript";

// REMEDIATION_OPS are the forge operations a remediation run performs
// (remediation-controller's forgeErrors entries).
const REMEDIATION_OPS: ReadonlySet<string> = new Set(["push the fix", "open the pull request"]);

export function RemediationTab({ finding }: { finding: Finding }) {
  const rem = finding.remediation;
  const pr = finding.pullRequest;
  // A collected run whose push and pull request are still to happen: its
  // cost, report and transcript are recorded, but it has no outcome yet.
  const inFlight = rem?.name !== undefined && finding.activeRun?.name === rem.name;
  // The push or the pull request failing: retrying, or stopped until a retry
  // (the panel above the tabs says why).
  const blocked = finding.forgeErrors?.find((e) => REMEDIATION_OPS.has(e.operation));
  return (
    <div class="pt-5 pb-2">
      {finding.phase === "Remediated" ? (
        <div class="ps-note ps-note--green mt-0">
          <Icon name="shieldCheck" size={15} />
          Remediation complete
          {pr?.mergedAt ? `: PR #${pr.number} merged ${formatDate(pr.mergedAt)}.` : "."}
          {pr?.url ? (
            <a href={pr.url} target="_blank" rel="noreferrer">
              View pull request <Icon name="externalLink" size={11} />
            </a>
          ) : null}
        </div>
      ) : null}

      <section class="mt-6 first:mt-0">
        <h2 class="ps-heading mb-3">Remediation run</h2>
        {rem ? (
          <dl class="ps-kv">
            <div>
              <dt>Outcome</dt>
              <dd>
                {inFlight && blocked ? (
                  <Pill tone={blocked.stalledAt ? "red" : "amber"}>
                    {blocked.stalledAt ? `Couldn't ${blocked.operation}` : `Retrying: ${blocked.operation}`}
                  </Pill>
                ) : inFlight ? (
                  <Pill tone="amber">Opening pull request</Pill>
                ) : rem.success === undefined ? (
                  rem.outcome ?? DASH
                ) : rem.success ? (
                  <Pill tone="green">{outcomeLabel(rem.outcome ?? "ok")}</Pill>
                ) : (
                  <Pill tone="red">{outcomeLabel(rem.outcome ?? "failed")}</Pill>
                )}
              </dd>
            </div>
            <div>
              <dt>Branch</dt>
              <dd>{rem.branch ? <span class="ps-mono-tag">{rem.branch}</span> : DASH}</dd>
            </div>
            <div>
              <dt>Attempt</dt>
              <dd>{rem.attempt ?? DASH}</dd>
            </div>
            <div>
              <dt>Completed</dt>
              <dd>{formatDate(rem.completedAt)}</dd>
            </div>
            <RunAccountingRows harness={rem.harness} model={rem.model} usage={rem.usage} />
            <BudgetRows budget={rem.budget} numTurns={rem.numTurns} usage={rem.usage} />
          </dl>
        ) : (
          <p class="text-faint">No remediation run yet.</p>
        )}
        {rem?.rateLimit ? (
          <div class="ps-note">
            <Icon name="clock" size={15} />
            {rateLimitText(rem.rateLimit)}
          </div>
        ) : null}
        {finding.activeRun && !inFlight && !finding.stalled ? (
          <p class="mt-3 inline-flex items-center gap-1.5 font-mono text-[12px] text-ink">
            <span class="ps-live-dot" /> {finding.activeRun.kind} <span class="ps-mono-tag">{finding.activeRun.name}</span> is
            running now.
          </p>
        ) : null}
      </section>

      <section class="mt-6">
        <h2 class="ps-heading mb-3">Report</h2>
        {rem?.report ? (
          <div class="ps-well">
            <Markdown source={rem.report} />
          </div>
        ) : (
          <p class="text-faint">No report recorded{rem ? " (the remediation may have expired)" : ""}.</p>
        )}
        {rem?.attempt && (rem.reportArchived || rem.patchAvailable) ? (
          <div class="mt-3 flex flex-wrap gap-2">
            {rem.patchAvailable ? (
              <ArchiveLink finding={finding.name} kind="remediation" attempt={rem.attempt} object="patch"
                label="Download patch" />
            ) : null}
            {rem.reportArchived ? (
              <ArchiveLink finding={finding.name} kind="remediation" attempt={rem.attempt} object="report"
                label="Full report" />
            ) : null}
          </div>
        ) : null}
      </section>

      <section class="mt-6">
        <h2 class="ps-heading mb-3">Pull request</h2>
        {pr ? (
          <PullRequestCard pr={pr} />
        ) : (
          <p class="text-faint">No pull request opened yet.</p>
        )}
      </section>

      <section class="mt-6">
        <h2 class="ps-heading mb-3">Attempts</h2>
        <dl class="ps-kv">
          <div>
            <dt>Investigation</dt>
            <dd>{finding.attempts?.investigation ?? 0}</dd>
          </div>
          <div>
            <dt>Remediation</dt>
            <dd>{finding.attempts?.remediation ?? 0}</dd>
          </div>
        </dl>
      </section>

      {/* A stopped finding's failure is the FailureNote above every tab. This
          is the other case: the latest attempt failed and another is due. */}
      {!finding.failure && rem?.outcome && rem.outcome !== "ok" && finding.lastFailureReason ? (
        <div class="ps-note ps-note--red">
          <Icon name="alertTriangle" size={15} />
          {finding.lastFailureReason}
        </div>
      ) : null}
      <Conversation finding={finding} kind="remediation" />

    </div>
  );
}
