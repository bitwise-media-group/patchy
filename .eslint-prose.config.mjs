// Copyright 2026 BitWise Media Group Ltd
// SPDX-License-Identifier: MIT
//
// Repo-local prose lint config: extends the toolchain house rules
// (.mise/.eslint-prose.config.mjs) rather than copying them, so house rule
// changes still flow in; prose.sh prefers this file over the house one.
// Only the deltas below are repo-specific.
import house from "./.mise/.eslint-prose.config.mjs";

export default [
  ...house,
  // Docs-site pages use inline HTML that Material renders: <div markdown>
  // layout blocks, <span> status pills and <kbd> keys.
  {
    files: ["docs/**/*.md"],
    rules: {
      "markdown/no-html": ["error", { allowed: ["div", "kbd", "span"] }],
    },
  },
  // "[0, 1]" is an interval in prose, not a link label.
  {
    files: ["docs/concepts/how-it-works.md"],
    rules: {
      "markdown/no-missing-label-refs": ["error", { allowLabels: ["0, 1"] }],
    },
  },
];
