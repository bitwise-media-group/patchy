// User actions on a finding. The bar renders nothing when the server granted
// no verbs (userActions empty/absent), so read-only users never see disabled
// buttons. Each is a ConfirmButton; only one is armed at a time. Recheck also
// takes an optional repository, typed beside its button.

import { useEffect, useState } from "preact/hooks";
import type { ActionOptions } from "../api";
import type { ActionVerb, Finding } from "../types";
import { visibleActions } from "../actions";
import { type IconName } from "./icons";
import { ConfirmButton } from "./ConfirmButton";

const VERB_META: Record<ActionVerb, { label: string; icon: IconName; primary: boolean }> = {
  approve: { label: "Approve", icon: "check", primary: true },
  retry: { label: "Retry", icon: "rotateCcw", primary: true },
  recheck: { label: "Recheck", icon: "search", primary: true },
  expedite: { label: "Expedite", icon: "zap", primary: false },
  suspend: { label: "Suspend", icon: "pause", primary: false },
  resume: { label: "Resume", icon: "play", primary: false },
};

// recheckConfirmLabel says what the confirming click will do.
function recheckConfirmLabel(repository: string): string {
  const repo = repository.trim();
  return repo ? `Confirm: investigate in ${repo}` : "Confirm: look for a repository again";
}

export function ActionBar({
  finding,
  busy,
  onAction,
}: {
  finding: Finding;
  busy: ActionVerb | null;
  onAction: (verb: ActionVerb, opts?: ActionOptions) => void;
}) {
  const [confirming, setConfirming] = useState<ActionVerb | null>(null);
  const [repository, setRepository] = useState("");
  useEffect(() => setConfirming(null), [finding.name, finding.phase, finding.suspend]);
  useEffect(() => setRepository(""), [finding.name]);

  if (!finding.userActions?.length) return null;
  const verbs = visibleActions(finding);
  if (verbs.length === 0) return null;

  return (
    <div
      class="sticky bottom-0 mt-6 flex flex-wrap items-center gap-2.5 rounded-[10px] border border-line-2 bg-[color-mix(in_oklab,var(--patchy-surface)_94%,transparent)] px-4 py-3 shadow-card backdrop-blur-md"
      role="group"
      aria-label="Actions"
    >
      <span class="text-[13px] text-muted">Actions available to you</span>
      {verbs.map((verb) => {
        const meta = VERB_META[verb];
        const label =
          verb === "approve" && finding.phase === "HandedOff" ? "Approve & revive" : meta.label;
        const button = (
          <ConfirmButton
            key={verb}
            label={label}
            confirmLabel={verb === "recheck" ? recheckConfirmLabel(repository) : undefined}
            resetKey={verb === "recheck" ? repository : undefined}
            icon={meta.icon}
            primary={meta.primary}
            busy={busy === verb}
            disabled={busy !== null && busy !== verb}
            armed={confirming === verb}
            onArmedChange={(armed) => setConfirming(armed ? verb : null)}
            onConfirm={() => onAction(verb, verb === "recheck" ? { repository } : undefined)}
          />
        );
        if (verb !== "recheck") return button;
        // The repository is optional: empty runs the enhancers again, a
        // name pins it. The server validates the shape; the Forge decides
        // whether patchy can reach it.
        return (
          <span key={verb} class="inline-flex flex-wrap items-center gap-2">
            <input
              type="text"
              class="ps-input w-[240px] font-mono text-[13px]"
              placeholder="owner/name (optional)"
              aria-label="Repository for this finding, optional"
              title="Name the finding's repository, or leave empty to run the enhancers again"
              value={repository}
              disabled={busy !== null}
              spellcheck={false}
              onInput={(e) => setRepository((e.target as HTMLInputElement).value)}
            />
            {button}
          </span>
        );
      })}
    </div>
  );
}
