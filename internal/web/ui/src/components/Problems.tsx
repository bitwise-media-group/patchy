import type { Problem } from "../types";
import { formatCount, problemStatus } from "../format";
import { Icon } from "./icons";

// ProblemLink is where a note points for more: a finding's tab, an
// Integration's card, a backfill request.
export interface ProblemLink {
  href: string;
  label: string;
}

// Problems says what is wrong, in one layout whatever the source
// (internal/problem): why a finding stopped, a forge request that keeps
// failing, a backfill walk or a redelivery sweep that failed, or the objects
// a backfill or a demo reset had to skip. Each note has the server's title
// and reason code, the message in the forge's or the run's own words, what
// to do about it, what patchy does next, some of the objects it covers, and
// optionally a link to where the stage lives. red decides the tone: red
// means the work is stopped there; anything patchy still retries, or that
// it skipped and finished around, reads amber.
export function Problems({
  problems,
  red = (p) => p.state === "blocked" || p.state === "stopped",
  link,
  compact = false,
}: {
  problems: Problem[] | undefined;
  red?: (p: Problem) => boolean;
  link?: (p: Problem) => ProblemLink | null;
  // compact drops the top margin and the message's monospace block, for
  // notes nested in a card or a table row.
  compact?: boolean;
}) {
  if (!problems || problems.length === 0) return null;
  return (
    <>
      {problems.map((p) => {
        const target = link?.(p) ?? null;
        const status = problemStatus(p);
        return (
          <div
            key={`${p.kind}:${p.operation ?? ""}:${p.code ?? ""}:${p.stage ?? ""}`}
            class={`ps-note ${compact ? "mt-2" : "mt-3.5"} items-start px-3 py-2 ${red(p) ? "ps-note--red" : ""}`}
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
              {p.objects && p.objects.length > 0 ? <ProblemObjects p={p} /> : null}
              {p.hint ? <p class="m-0 mt-1 text-fg">{p.hint}</p> : null}
              {status ? <p class="m-0 mt-1 text-[12.5px]">{status}</p> : null}
            </div>
            {target ? <a href={target.href}>{target.label}</a> : null}
          </div>
        );
      })}
    </>
  );
}

// ProblemObjects lists the sample objects a skipped problem names, and how
// many more it covers.
function ProblemObjects({ p }: { p: Problem }) {
  const objects = p.objects ?? [];
  const more = (p.count ?? objects.length) - objects.length;
  return (
    <p class="m-0 mt-1 flex flex-wrap items-center gap-1.5 text-[12.5px]">
      {objects.map((o) => (
        <code key={o} class="ps-mono-tag">
          {o}
        </code>
      ))}
      {more > 0 ? <span>and {formatCount(more)} more</span> : null}
    </p>
  );
}
