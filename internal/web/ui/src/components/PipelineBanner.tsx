// PipelineBanner tells every page that patchy is suspended as a whole: who
// suspended it, when and why, and what that means for the findings on the
// page. Holders of the resume verb get a link to the control on the
// configuration page rather than a button here, so resuming is always a
// deliberate, confirmed act in one place.

import type { PipelineState } from "../types";
import { formatAgo, formatDate } from "../format";
import { hrefForConfig } from "../router";
import { Icon } from "./icons";

export function PipelineBanner({ state, canResume }: { state: PipelineState | null; canResume: boolean }) {
  if (!state?.suspended) return null;
  return (
    <div
      role="status"
      class="mb-6 flex items-start gap-3 rounded-[10px] border border-[color-mix(in_oklab,var(--patchy-amber)_40%,transparent)] bg-[color-mix(in_oklab,var(--patchy-amber)_9%,var(--patchy-surface))] px-4.5 py-3.5"
    >
      <span class="mt-0.5 grid size-7 flex-none place-items-center rounded-full bg-[color-mix(in_oklab,var(--patchy-amber)_18%,transparent)] text-amber">
        <Icon name="pause" size={14} />
      </span>
      <div class="min-w-0 flex-1">
        <p class="m-0 text-[15px] font-bold text-fg">
          Patchy is suspended
          {state.by ? (
            <span class="font-normal text-muted">
              {" "}
              by <span class="text-fg">{state.by}</span>
              {state.at ? (
                <>
                  ,{" "}
                  <time dateTime={state.at} title={formatDate(state.at)}>
                    {formatAgo(state.at)}
                  </time>
                </>
              ) : null}
            </span>
          ) : null}
        </p>
        {state.reason ? (
          <p class="m-0 mt-1 text-[14px] [overflow-wrap:anywhere] text-fg">“{state.reason}”</p>
        ) : null}
        <p class="m-0 mt-1 max-w-[90ch] text-[13.5px] text-muted">
          New alerts are still recorded. Nothing is investigated, fixed or pushed, and runs that finish wait to be
          applied, until patchy resumes. The queue keeps its order.
          {state.acknowledged === false ? " Waiting for the controllers to confirm." : ""}
        </p>
      </div>
      {canResume ? (
        <a href={hrefForConfig("pipeline")} class="ps-action flex-none no-underline max-sm:hidden">
          <Icon name="play" size={14} />
          Resume…
        </a>
      ) : null}
    </div>
  );
}
