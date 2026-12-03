import type { Finding } from "../types";
import type { TabId } from "../router";
import { hrefForFinding } from "../router";
import { failureHeadline, failureTab } from "../format";
import { Icon } from "./icons";

// FailureNote says why a stopped finding stopped, on every tab: the stage
// and attempt, the outcome code and the message, with a link to the tab that
// holds the failed run. A Failed finding reads red; a hand-off, which needs a
// person rather than a retry, reads amber.
export function FailureNote({ finding, tab }: { finding: Finding; tab: TabId }) {
  const f = finding.failure;
  if (!f) return null;
  const target = failureTab(f);
  return (
    <div class={`ps-note mt-3.5 items-start px-3 py-2 ${finding.phase === "Failed" ? "ps-note--red" : ""}`} role="status">
      <Icon name="alertTriangle" size={14} class="mt-0.5 flex-none" />
      <div class="min-w-0 flex-1">
        <div class="flex flex-wrap items-center gap-2">
          <strong class="font-semibold">{failureHeadline(f)}</strong>
          {f.outcome ? <span class="ps-mono-tag">{f.outcome}</span> : null}
        </div>
        {f.message ? (
          <p class="m-0 mt-1 font-mono text-[12.5px] leading-relaxed break-words whitespace-pre-wrap">{f.message}</p>
        ) : null}
      </div>
      {target && target !== tab ? (
        <a href={hrefForFinding(finding.name, target)}>View {target}</a>
      ) : null}
    </div>
  );
}
