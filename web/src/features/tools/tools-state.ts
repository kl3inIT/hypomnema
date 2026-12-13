import type { ToolAccess, ToolAccessItem, ToolFamilyAccess } from "@/api/generated/types.gen"

export function toolEntries(entries: string[]) {
  return entries.map((entry) => entry.trim()).filter(Boolean)
}

export type PresetChange = "added" | "removed" | "unavailable"

// PresetDiff is saved tool access as what differs from the preset, a row each, and the rest as names on or off as the
// preset has them, as VS Code's settings mark only the modified ones and Zed's profiles are a base and its changes
// (issue #2631).
export type PresetDiff = {
  changed: { family: ToolFamilyAccess; change: PresetChange; reason: string }[]
  on: string[]
  off: string[]
}

function toolListReason(verb: string, tools: ToolAccessItem[]): string {
  const names = tools.map((tool) => tool.name)
  if (names.length <= 2) return `${verb}: ${names.join(", ")}`

  return `${verb} ${names.length} tools: ${names.slice(0, 2).join(", ")} +${names.length - 2} more`
}

// Diffs saved access against the server-reported preset baseline (in_preset) rather than exception source so
// redundant exceptions stay quiet and tool-level overrides inside a preset family surface (issue #2655).
export function presetDiff(access: ToolAccess): PresetDiff {
  const diff: PresetDiff = { changed: [], on: [], off: [] }

  for (const family of access.families) {
    if (family.state === "unavailable") {
      diff.changed.push({ family, change: "unavailable", reason: family.reason })
      continue
    }

    if (family.in_preset) {
      if (family.state === "off") {
        diff.changed.push({ family, change: "removed", reason: family.reason })
        continue
      }

      const removedTools = family.tools.filter((tool) => tool.in_preset && tool.state === "off")
      if (removedTools.length > 0) {
        diff.changed.push({
          family,
          change: "removed",
          reason: toolListReason("Removed", removedTools),
        })
        continue
      }

      const unavailableTools = family.tools.filter(
        (tool) => tool.in_preset && tool.state === "unavailable",
      )
      if (unavailableTools.length > 0) {
        diff.changed.push({
          family,
          change: "unavailable",
          reason: toolListReason("Unavailable", unavailableTools),
        })
        continue
      }

      diff.on.push(family.name)
      continue
    }

    if (family.state !== "off") {
      const addedTools = family.tools.filter((tool) => !tool.in_preset && tool.state !== "off")
      const nonPresetCount = family.tools.filter((tool) => !tool.in_preset).length
      const reason =
        addedTools.length > 0 && addedTools.length < nonPresetCount
          ? toolListReason("Added", addedTools)
          : family.reason
      diff.changed.push({ family, change: "added", reason })
      continue
    }

    diff.off.push(family.name)
  }

  return diff
}
