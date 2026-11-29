// Minimal markdown renderer for scanner-supplied text (finding descriptions,
// enrichment notes). Builds vnodes, never innerHTML, so untrusted input
// cannot inject markup. Covers the GHAS/CodeQL help subset (headings, fenced
// code, lists, blockquotes, inline code, bold/italic, http(s) links) plus the
// GFM tables and thematic breaks the SCC and Wiz finding bodies use.
// Fenced code is syntax-highlighted by its info string (```go), or by a
// cautious guess when the fence names no language.

import type { ComponentChildren } from "preact";
import { CodeBlock } from "../highlight";

const INLINE_RE = /`([^`\n]+)`|\*\*([^*\n]+)\*\*|\*([^*\s][^*\n]*)\*|\[([^\]\n]+)\]\(([^)\s]+)\)/g;

function renderInline(text: string): ComponentChildren[] {
  const out: ComponentChildren[] = [];
  let last = 0;
  for (const m of text.matchAll(INLINE_RE)) {
    if (m.index > last) out.push(text.slice(last, m.index));
    if (m[1] !== undefined) {
      out.push(
        <code class="rounded-[5px] border border-line bg-code-2 px-1 py-px font-mono text-[0.92em] text-fg">
          {m[1]}
        </code>,
      );
    } else if (m[2] !== undefined) {
      out.push(<strong class="font-semibold text-fg">{renderInline(m[2])}</strong>);
    } else if (m[3] !== undefined) {
      out.push(<em>{renderInline(m[3])}</em>);
    } else if (/^https?:\/\//.test(m[5])) {
      out.push(
        <a class="font-semibold text-ink" href={m[5]} target="_blank" rel="noreferrer">
          {renderInline(m[4])}
        </a>,
      );
    } else {
      // Non-http(s) targets (javascript:, relative paths with nothing to be
      // relative to) render as plain text.
      out.push(m[4]);
    }
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

export type Align = "left" | "center" | "right" | undefined;

export type Block =
  | { kind: "heading"; depth: number; text: string }
  | { kind: "code"; text: string; lang?: string }
  | { kind: "list"; ordered: boolean; items: string[] }
  | { kind: "quote"; text: string }
  | { kind: "para"; text: string }
  | { kind: "rule" }
  | { kind: "table"; header?: string[]; align: Align[]; rows: string[][] };

const ITEM_RE = /^\s*(?:[-*]|\d+\.)\s+/;
// A thematic break: three or more of the same -, * or _ (spaces allowed).
const RULE_RE = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
// A GFM table delimiter row: | --- | :--: | ---: | (outer pipes optional).
const DELIM_RE = /^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$/;

// Splits a table row on unescaped pipes, dropping the optional outer pipes
// and unescaping \| inside cells.
function splitRow(line: string): string[] {
  let row = line.trim();
  if (row.startsWith("|")) row = row.slice(1);
  if (row.endsWith("|") && !row.endsWith("\\|")) row = row.slice(0, -1);
  return row.split(/(?<!\\)\|/).map((cell) => cell.trim().replace(/\\\|/g, "|"));
}

// A table starts at a pipe-bearing line followed by a delimiter row with the
// same number of cells.
function isTableStart(lines: string[], i: number): boolean {
  return (
    i + 1 < lines.length &&
    lines[i].includes("|") &&
    DELIM_RE.test(lines[i + 1]) &&
    lines[i + 1].includes("-") &&
    splitRow(lines[i]).length === splitRow(lines[i + 1]).length
  );
}

function parseAlign(cell: string): Align {
  const left = cell.startsWith(":");
  const right = cell.endsWith(":");
  if (left && right) return "center";
  if (right) return "right";
  if (left) return "left";
  return undefined;
}

export function parseBlocks(source: string): Block[] {
  const lines = source.replace(/\r\n/g, "\n").split("\n");
  const blocks: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim()) {
      i++;
      continue;
    }
    const fence = /^```\s*([^\s`]*)/.exec(line);
    if (fence) {
      const body: string[] = [];
      i++;
      while (i < lines.length && !/^```\s*$/.test(lines[i])) body.push(lines[i++]);
      i++;
      blocks.push({ kind: "code", text: body.join("\n"), lang: fence[1] || undefined });
      continue;
    }
    if (RULE_RE.test(line)) {
      blocks.push({ kind: "rule" });
      i++;
      continue;
    }
    if (isTableStart(lines, i)) {
      const head = splitRow(line);
      const align = splitRow(lines[i + 1]).map(parseAlign);
      i += 2;
      const rows: string[][] = [];
      while (i < lines.length && lines[i].trim() && lines[i].includes("|")) {
        // Pad or trim each row to the header's width, as GFM does.
        const cells = splitRow(lines[i++]).slice(0, head.length);
        while (cells.length < head.length) cells.push("");
        rows.push(cells);
      }
      // An all-empty header row (| | |) is the key/value idiom: no <thead>.
      blocks.push({ kind: "table", header: head.some((c) => c) ? head : undefined, align, rows });
      continue;
    }
    const heading = /^(#{1,6})\s+(.*)$/.exec(line);
    if (heading) {
      blocks.push({ kind: "heading", depth: heading[1].length, text: heading[2] });
      i++;
      continue;
    }
    if (ITEM_RE.test(line)) {
      const ordered = /^\s*\d+\./.test(line);
      const items: string[] = [];
      while (i < lines.length && ITEM_RE.test(lines[i])) items.push(lines[i++].replace(ITEM_RE, ""));
      blocks.push({ kind: "list", ordered, items });
      continue;
    }
    if (/^>\s?/.test(line)) {
      const body: string[] = [];
      while (i < lines.length && /^>\s?/.test(lines[i])) body.push(lines[i++].replace(/^>\s?/, ""));
      blocks.push({ kind: "quote", text: body.join(" ") });
      continue;
    }
    const body: string[] = [];
    while (
      i < lines.length &&
      lines[i].trim() &&
      !/^(#{1,6}\s|```|>\s?)/.test(lines[i]) &&
      !ITEM_RE.test(lines[i]) &&
      !RULE_RE.test(lines[i]) &&
      !isTableStart(lines, i)
    ) {
      body.push(lines[i++]);
    }
    blocks.push({ kind: "para", text: body.join(" ") });
  }
  return blocks;
}

function renderBlock(block: Block, key: number): ComponentChildren {
  switch (block.kind) {
    case "heading": {
      const cls =
        block.depth <= 2
          ? "mt-5 mb-1.5 text-[15px] font-semibold tracking-tight text-fg first:mt-0"
          : "mt-4 mb-1 text-[13.5px] font-semibold text-fg first:mt-0";
      return (
        <h3 key={key} class={cls}>
          {renderInline(block.text)}
        </h3>
      );
    }
    case "code":
      // An untagged fence gets a guess from the registered grammars; a
      // tagged one is trusted (an unknown tag renders plain).
      return <CodeBlock key={key} code={block.text} lang={block.lang} auto={!block.lang} class="my-3" />;
    case "list": {
      const items = block.items.map((item, j) => <li key={j}>{renderInline(item)}</li>);
      const cls = "my-2 flex flex-col gap-1 pl-5";
      return block.ordered ? (
        <ol key={key} class={`${cls} list-decimal`}>
          {items}
        </ol>
      ) : (
        <ul key={key} class={`${cls} list-disc`}>
          {items}
        </ul>
      );
    }
    case "quote":
      return (
        <blockquote key={key} class="my-2 border-l-2 border-line-2 pl-3 text-faint">
          {renderInline(block.text)}
        </blockquote>
      );
    case "rule":
      return <hr key={key} class="my-4 border-0 border-t border-line" />;
    case "table": {
      const alignClass = (j: number) =>
        block.align[j] === "center" ? "text-center" : block.align[j] === "right" ? "text-right" : "text-left";
      // The first column holds the labels (Resource, Category, a property
      // key): keep it on one line and only as wide as its longest label, so
      // short-valued tables do not push their values right. Values wrap
      // anywhere, so a long resource name or URI never forces the table
      // wider than the pane.
      const cell = (j: number, top: boolean) =>
        `${alignClass(j)} ${top ? "border-t border-line" : ""} px-3 py-1.5 align-top first:pl-0 ${
          j === 0 ? "w-px whitespace-nowrap" : "[overflow-wrap:anywhere]"
        }`;
      return (
        <div key={key} class="my-3 overflow-x-auto">
          <table class="w-full border-collapse text-[13px]">
            {block.header && (
              <thead>
                <tr>
                  {block.header.map((h, j) => (
                    <th key={j} class={`${cell(j, false)} font-semibold text-fg`}>
                      {renderInline(h)}
                    </th>
                  ))}
                </tr>
              </thead>
            )}
            <tbody>
              {block.rows.map((row, r) => (
                <tr key={r}>
                  {row.map((c, j) => (
                    // A rule above every body row, except the first row of a
                    // headerless table, which has nothing above it to divide.
                    <td key={j} class={cell(j, Boolean(block.header) || r > 0)}>
                      {renderInline(c)}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    }
    case "para":
      return (
        <p key={key} class="my-2 first:mt-0 last:mb-0">
          {renderInline(block.text)}
        </p>
      );
  }
}

export function Markdown({ source }: { source: string }) {
  return (
    <div class="text-[13.5px] leading-relaxed text-muted">
      {parseBlocks(source).map((b, i) => renderBlock(b, i))}
    </div>
  );
}
