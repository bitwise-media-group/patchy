// ForgeErrors shows the finding's forge operations that keep failing: what
// failed, the forge's own words, what to change, and whether patchy still
// retries by itself or waits for a human retry. It shares FailureNote's
// layout (the two sit together under the header): a stalled error is red,
// because the pipeline is stopped there until someone acts.

import type { Finding } from "../types";
import { forgeErrorStatus, forgeErrorTitle } from "../format";
import { Icon } from "./icons";

export function ForgeErrors({ finding }: { finding: Finding }) {
  const errors = finding.forgeErrors ?? [];
  if (errors.length === 0) return null;
  return (
    <>
      {errors.map((e) => (
        <div
          key={e.operation}
          class={`ps-note mt-3.5 items-start px-3 py-2 ${e.stalledAt ? "ps-note--red" : ""}`}
          role={e.stalledAt ? "alert" : "status"}
        >
          <Icon name="alertTriangle" size={14} class="mt-0.5 flex-none" />
          <div class="min-w-0 flex-1">
            <div class="flex flex-wrap items-center gap-2">
              <strong class="font-semibold">{forgeErrorTitle(e)}</strong>
              <span class="ps-mono-tag">{e.reason}</span>
            </div>
            {e.hint ? <p class="m-0 mt-1 text-fg">{e.hint}</p> : null}
            {e.message ? (
              <p class="m-0 mt-1 font-mono text-[12.5px] leading-relaxed break-words whitespace-pre-wrap">{e.message}</p>
            ) : null}
            <p class="m-0 mt-1 text-[12.5px]">{forgeErrorStatus(e)}</p>
          </div>
        </div>
      ))}
    </>
  );
}
