import { expect, test } from "vitest"

import type { ToolAccess, ToolAccessSource, ToolAccessState } from "@/api/generated/types.gen"

import { presetDiff, toolEntries } from "./tools-state"

test("exceptions preserve tool and family names and omit empty entries", () => {
  expect(toolEntries(["phone", " agent_browser_* ", "", "  "])).toEqual([
    "phone",
    "agent_browser_*",
  ])
})

// Scenario: the owner opens a Bot's tools on the Full preset with the phone added, the browser taken away and no
// WhatsApp Connection (issue #2631). Only those three differ from the preset, each with why; the rest are names on
// one line, on or off as the preset has them.
test("saved tool access splits into what differs from the preset and the rest", () => {
  const family = (
    name: string,
    state: ToolAccessState,
    source: ToolAccessSource,
    reason: string,
    inPreset: boolean,
  ) => ({
    name,
    description: `${name} tools`,
    state,
    source,
    reason,
    in_preset: inPreset,
    tools: [],
  })
  const access: ToolAccess = {
    families: [
      family("memory", "available", "preset", "Included in the preset", true),
      family("artifacts", "on", "preset", "Requires a Run linked to a chat", true),
      family("web", "available", "preset", "Included in the preset", true),
      family("whatsapp", "unavailable", "connection", "No WhatsApp Connection", true),
      family("browser", "off", "exception", "Removed by an exception", true),
      family("phone", "available", "exception", "Added by an exception", false),
      family("nodes", "off", "bot", "Not allowed by the Bot", true),
      family("superset", "off", "preset", "Not included in the preset", false),
    ],
    skills: [],
  }

  const diff = presetDiff(access)
  expect(diff.changed.map((c) => [c.family.name, c.change])).toEqual([
    ["whatsapp", "unavailable"],
    ["browser", "removed"],
    ["phone", "added"],
    ["nodes", "removed"],
  ])
  expect(diff.on).toEqual(["memory", "artifacts", "web"])
  expect(diff.off).toEqual(["superset"])
})

// Issue #2655: an exception naming a family the preset already gives is not a diff, and a tool-level removal
// inside a preset-on family must not be hidden as "on from the preset".
test("presetDiff ignores redundant family additions and surfaces tool-level removals (#2655)", () => {
  const access: ToolAccess = {
    families: [
      {
        name: "web",
        description: "Search the web",
        state: "available",
        source: "exception",
        reason: "Added by an exception",
        in_preset: true,
        tools: [
          {
            name: "web_search",
            state: "available",
            source: "exception",
            reason: "Added by an exception",
            in_preset: true,
          },
        ],
      },
      {
        name: "browser",
        description: "Shared browser",
        state: "available",
        source: "preset",
        reason: "Included in the preset",
        in_preset: true,
        tools: [
          {
            name: "agent_browser_open",
            state: "available",
            source: "preset",
            reason: "Included in the preset",
            in_preset: true,
          },
          {
            name: "agent_browser_click",
            state: "off",
            source: "exception",
            reason: "Removed by an exception",
            in_preset: true,
          },
        ],
      },
      {
        name: "phone",
        description: "Phone tools",
        state: "off",
        source: "exception",
        reason: "Removed by an exception",
        in_preset: false,
        tools: [
          {
            name: "device_screen",
            state: "off",
            source: "exception",
            reason: "Removed by an exception",
            in_preset: false,
          },
        ],
      },
    ],
    skills: [],
  }

  const diff = presetDiff(access)
  expect(diff.changed.map((c) => [c.family.name, c.change, c.reason])).toEqual([
    ["browser", "removed", "Removed: agent_browser_click"],
  ])
  expect(diff.on).toEqual(["web"])
  expect(diff.off).toEqual(["phone"])
})
