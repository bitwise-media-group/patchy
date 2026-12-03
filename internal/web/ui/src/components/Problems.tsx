import type { Finding } from "../types";
import type { TabId } from "../router";
import { hrefForFinding } from "../router";
import { problemStatus, problemTab } from "../format";
import { Icon } from "./icons";

// Problems says what is wrong with a finding, on every tab, in one layout
// whatever the source (internal/problem): why it stopped, or a forge request
// that keeps failing. Each note has the server's title and reason code, the
// message in the forge's or the run's own words, what to do about it, what
// patchy does next, and a link to the tab that holds the stage. Red means
// the pipeline is stopped there: a Failed finding, or a request that waits
// for a retry. A hand-off, which needs a person rather than a retry, and a
// request patchy still retries read amber.
export function Problems({ finding, tab }: { finding: Finding; tab: TabId }) {
  const problems = finding.problems ?? [];
  if (problems.length === 0) return null;
  return (
    <>
      {problems.map((p) => {
        const red = p.state === "blocked" || (p.state === "stopped" && finding.phase === "Failed");
        const target = problemTab(p);
        const status = problemStatus(p);
        return (
          <div
            key={`${p.kind}:${p.operation ?? p.stage ?? ""}`}
            class={`ps-note mt-3.5 items-start px-3 py-2 ${red ? "ps-note--red" : ""}`}
            role={p.state === "blocked" ? "alert" : "status"}
          >
            <Icon name="alertTriangle" size={14} class="mt-0.5 flex-none" />
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <strong class="font-semibold">{p.title}</strong>
                {p.code ? <span class="ps-mono-tag">{p.code}</span> : null}
              </div>
              {p.message ? (
                <p class="m-0 mt-1 font-mono text-[12.5px] leading-relaxed break-words whitespace-pre-wrap">{p.message}</p>
              ) : null}
              {p.hint ? <p class="m-0 mt-1 text-fg">{p.hint}</p> : null}
              {status ? <p class="m-0 mt-1 text-[12.5px]">{status}</p> : null}
            </div>
            {target && target !== tab ? <a href={hrefForFinding(finding.name, target)}>View {target}</a> : null}
          </div>
        );
      })}
    </>
  );
}
