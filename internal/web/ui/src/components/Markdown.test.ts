import { describe, expect, test } from "bun:test";
import { parseBlocks } from "./Markdown";

describe("parseBlocks tables", () => {
  test("headerless key/value table (the SCC and Wiz finding bodies)", () => {
    const src = [
      "### Affected resource",
      "",
      "| | |",
      "| --- | --- |",
      "| **Resource** | `//container.googleapis.com/projects/p/clusters/c` |",
      "| **Name** | patchy |",
      "",
      "after",
    ].join("\n");
    expect(parseBlocks(src)).toEqual([
      { kind: "heading", depth: 3, text: "Affected resource" },
      {
        kind: "table",
        header: undefined,
        align: [undefined, undefined],
        rows: [
          ["**Resource**", "`//container.googleapis.com/projects/p/clusters/c`"],
          ["**Name**", "patchy"],
        ],
      },
      { kind: "para", text: "after" },
    ]);
  });

  test("header, alignment, escaped pipes and ragged rows", () => {
    const src = ["Key | Value | n", ":-- | :-: | --:", "`a\\|b` | x", "c | d | 1 | extra"].join("\n");
    expect(parseBlocks(src)).toEqual([
      {
        kind: "table",
        header: ["Key", "Value", "n"],
        align: ["left", "center", "right"],
        rows: [
          ["`a|b`", "x", ""],
          ["c", "d", "1"],
        ],
      },
    ]);
  });

  test("a table interrupts a paragraph", () => {
    expect(parseBlocks("intro\n| a | b |\n| - | - |\n| 1 | 2 |").map((b) => b.kind)).toEqual(["para", "table"]);
  });

  test("pipes without a delimiter row stay a paragraph", () => {
    expect(parseBlocks("a | b\nc | d")).toEqual([{ kind: "para", text: "a | b c | d" }]);
  });

  test("a mismatched delimiter row is not a table", () => {
    expect(parseBlocks("| a | b |\n| --- |").map((b) => b.kind)).toEqual(["para"]);
  });
});

describe("parseBlocks thematic breaks", () => {
  test("the SCC footer rule", () => {
    expect(parseBlocks("x\n\n---\n*Finding `f`, reported by SCC.*")).toEqual([
      { kind: "para", text: "x" },
      { kind: "rule" },
      { kind: "para", text: "*Finding `f`, reported by SCC.*" },
    ]);
  });

  test("rule variants, and lists still parse", () => {
    expect(parseBlocks("***\n\n_ _ _\n\n- item").map((b) => b.kind)).toEqual(["rule", "rule", "list"]);
  });
});
