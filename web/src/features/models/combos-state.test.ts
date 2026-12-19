import { describe, expect, it } from "vitest"

import type { GatewayModel } from "@/api/generated/types.gen"

import { catalogOf, comboRowsOf, isStale, matchesCombo, moveTarget } from "./combos-state"

const model = (
  name: string,
  inTable: boolean,
  targets: [provider: string, upstream: string][],
): GatewayModel => ({
  name,
  in_table: inTable,
  targets: targets.map(([provider, upstream_model]) => ({ provider, upstream_model })),
  hidden: false,
  updated_at: "2026-12-19T00:00:00Z",
  attributes: {
    context_window: { source: "unknown" },
    max_output: { source: "unknown" },
    input: { source: "unknown" },
    reasoning: { source: "unknown" },
    efforts: { source: "unknown" },
  },
})

const served = [
  model("opencode-free/deepseek-v4.1-flash-free", false, [
    ["opencode-free", "deepseek-v4.1-flash-free"],
  ]),
  model("opencode-go/deepseek-v4.1-flash", false, [["opencode-go", "deepseek-v4.1-flash"]]),
]

describe("a combo's stale target (OmniRoute staleModelRefs.ts:33-41)", () => {
  const catalog = catalogOf(served)

  it("is one its provider's catalog lists other models of, but not it", () => {
    expect(isStale({ provider: "opencode-go", upstream_model: "retired" }, catalog)).toBe(true)
    expect(
      isStale({ provider: "opencode-go", upstream_model: "deepseek-v4.1-flash" }, catalog),
    ).toBe(false)
  })

  it("fails open for a provider the catalog lists nothing of, and for a catalog not read", () => {
    expect(isStale({ provider: "gone-provider", upstream_model: "x" }, catalog)).toBe(false)
    expect(isStale({ provider: "opencode-go", upstream_model: "retired" }, undefined)).toBe(false)
  })
})

describe("the combos list", () => {
  it("holds the table's models by name, each target in its order, and counts the stale ones", () => {
    const all = [
      ...served,
      model("muse-ember-1.1", true, [
        ["opencode-free", "deepseek-v4.1-flash-free"],
        ["opencode-go", "retired"],
      ]),
      model("deepseek-v4.1-flash", true, [
        ["opencode-free", "deepseek-v4.1-flash-free"],
        ["opencode-go", "deepseek-v4.1-flash"],
      ]),
    ]

    const rows = comboRowsOf(all, catalogOf(all))

    expect(rows.map((r) => [r.model.name, r.stale, r.targets.map((t) => t.stale)])).toEqual([
      ["deepseek-v4.1-flash", 0, [false, false]],
      ["muse-ember-1.1", 1, [false, true]],
    ])
    expect(rows.filter((r) => matchesCombo(r, "go retired")).map((r) => r.model.name)).toEqual([
      "muse-ember-1.1",
    ])
  })

  it("moves a target up or down, never past either end", () => {
    expect(moveTarget(["a", "b", "c"], 2, -1)).toEqual(["a", "c", "b"])
    expect(moveTarget(["a", "b", "c"], 0, 1)).toEqual(["b", "a", "c"])
    expect(moveTarget(["a", "b"], 0, -1)).toEqual(["a", "b"])
    expect(moveTarget(["a", "b"], 1, 1)).toEqual(["a", "b"])
  })
})
