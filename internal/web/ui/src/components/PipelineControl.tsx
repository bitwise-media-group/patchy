// PipelineControl is the configuration page's switch for patchy as a whole:
// suspend it (with a reason every page then shows) before an upgrade, a
// forge incident or when a budget runs out, and resume it to carry on from
// where it stopped. Both directions confirm on a second click, like every
// other write on the status page. Without the suspend or resume verb on
// pipelines the card only reports the state.

import { useState } from "preact/hooks";
import type { PipelineState, PipelineVerb } from "../types";
import { formatAgo, formatDate } from "../format";
import { ConfirmButton } from "./ConfirmButton";
import { Icon } from "./icons";

const MAX_REASON = 500;

// pausedText renders the total time spent suspended, coarsely.
function pausedText(seconds?: number): string | null {
  if (!seconds || seconds < 60) return null;
  const minutes = Math.round(seconds / 60);
  if (minutes < 120) return `${minutes} minute${minutes === 1 ? "" : "s"}`;
  const hours = Math.round(minutes / 60);
  if (hours < 48) return `${hours} hours`;
  return `${Math.round(hours / 24)} days`;
}

export function PipelineControl({
  state,
  actions,
  busy,
  onAct,
}: {
  state: PipelineState | null;
  // The caller's granted verbs on the switch.
  actions: PipelineVerb[];
  busy: boolean;
  onAct: (verb: PipelineVerb, reason: string) => void;
}) {
  const [reason, setReason] = useState("");
  if (!state) return null;
  const suspended = state.suspended;
  const canAct = actions.includes(suspended ? "resume" : "suspend");
  const paused = pausedText(state.totalPaused);

  return (
    <section
      id="config-pipeline"
      tabIndex={-1}
      class={`ps-card scroll-mt-24 outline-none ${
        suspended ? "border-[color-mix(in_oklab,var(--patchy-amber)_45%,var(--patchy-line))]" : ""
      }`}
      aria-labelledby="config-pipeline-title"
    >
      <div class="flex items-start gap-3.5 px-6 pt-5 pb-4.5 max-sm:px-4.5">
        <span
          class={`mt-0.5 grid size-9 flex-none place-items-center rounded-full ${
            suspended
              ? "bg-[color-mix(in_oklab,var(--patchy-amber)_16%,transparent)] text-amber"
              : "bg-[color-mix(in_oklab,var(--patchy-green)_14%,transparent)] text-turf"
          }`}
          aria-hidden="true"
        >
          <Icon name={suspended ? "pause" : "play"} size={16} />
        </span>
        <div class="min-w-0 flex-1">
          <h2 id="config-pipeline-title" class="m-0 text-[17px] font-bold text-fg">
            {suspended ? "Patchy is suspended" : "Patchy is running"}
          </h2>
          {suspended ? (
            <p class="m-0 mt-1 text-[14px] text-muted">
              Suspended by <span class="text-fg">{state.by}</span>
              {state.at ? (
                <>
                  {" "}
                  <time dateTime={state.at} title={formatDate(state.at)}>
                    {formatAgo(state.at)}
                  </time>
                </>
              ) : null}
              {state.reason ? (
                <>
                  : <span class="[overflow-wrap:anywhere] text-fg">“{state.reason}”</span>
                </>
              ) : (
                "."
              )}
            </p>
          ) : (
            <p class="m-0 mt-1 max-w-[80ch] text-[14px] text-muted">
              Suspend patchy to stop all work at once: before an upgrade, while a forge is having trouble, or when a
              spending limit is reached. New alerts are still recorded, runs already going finish, and nothing is lost.
              {state.resumedBy && state.resumedAt ? (
                <>
                  {" "}
                  Last resumed by <span class="text-fg">{state.resumedBy}</span>{" "}
                  <time dateTime={state.resumedAt} title={formatDate(state.resumedAt)}>
                    {formatAgo(state.resumedAt)}
                  </time>
                  .
                </>
              ) : null}
            </p>
          )}
        </div>
      </div>

      {suspended ? (
        <ul class="m-0 grid list-none grid-cols-3 gap-0 border-t border-line p-0 text-[13.5px] max-lg:grid-cols-1">
          {[
            ["Still happening", "Alerts from scanners are recorded as findings. Agent runs that had started finish."],
            ["Waiting", "Enrichment, investigations, fixes, pushes, pull requests and issue updates."],
            ["On resume", "Everything carries on from where it stopped. The queue keeps its order, and waiting periods leave out the paused time."],
          ].map(([title, text]) => (
            <li key={title} class="border-l border-line px-6 py-3.5 first:border-l-0 max-lg:border-t max-lg:border-l-0 max-lg:first:border-t-0 max-sm:px-4.5">
              <span class="block font-semibold text-fg">{title}</span>
              <span class="text-muted">{text}</span>
            </li>
          ))}
        </ul>
      ) : null}

      {canAct ? (
        <div class="flex flex-wrap items-end gap-2 border-t border-line px-6 py-4 max-sm:px-4.5">
          {suspended ? (
            <p class="m-0 mr-auto text-[13.5px] text-muted">
              {state.acknowledged === false ? "Waiting for the controllers to confirm the suspension. " : ""}
              Resuming starts the held work again.
            </p>
          ) : (
            <div class="min-w-[240px] flex-1">
              <label for="pipeline-reason" class="block text-[13px] font-semibold text-fg">
                Reason <span class="font-normal text-muted">(shown on every page)</span>
              </label>
              <input
                id="pipeline-reason"
                type="text"
                class="ps-input mt-1 w-full text-[13.5px]"
                placeholder="Upgrading patchy to 0.17"
                maxLength={MAX_REASON}
                value={reason}
                disabled={busy}
                onInput={(e) => setReason((e.target as HTMLInputElement).value)}
              />
            </div>
          )}
          <ConfirmButton
            label={suspended ? "Resume patchy" : "Suspend patchy"}
            confirmLabel={suspended ? "Confirm: resume all work" : "Confirm: suspend all work"}
            busyLabel={suspended ? "Resuming…" : "Suspending…"}
            icon={suspended ? "play" : "pause"}
            primary={suspended}
            busy={busy}
            resetKey={suspended ? "resume" : "suspend"}
            onConfirm={() => {
              onAct(suspended ? "resume" : "suspend", reason);
              if (!suspended) setReason("");
            }}
          />
        </div>
      ) : null}

      {paused ? (
        <p class="m-0 border-t border-line px-6 py-2.5 text-[12.5px] text-faint max-sm:px-4.5">
          Suspended for {paused} in all{suspended ? ", not counting the current suspension" : ""}.
        </p>
      ) : null}
    </section>
  );
}
