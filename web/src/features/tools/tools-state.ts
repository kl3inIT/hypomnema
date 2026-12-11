import type { ToolAccess, ToolFamilyAccess } from "@/api/generated/types.gen"

export function toolEntries(entries: string[]) {
  return entries.map((entry) => entry.trim()).filter(Boolean)
}

export type PresetChange = "added" | "removed" | "unavailable"

// PresetDiff is saved tool access as what differs from the preset, a row each, and the rest as names on or off as the
// preset has them, as VS Code's settings mark only the modified ones and Zed's profiles are a base and its changes
// (issue #2631).
export type PresetDiff = {
  changed: { family: ToolFamilyAccess; change: PresetChange }[]
  on: string[]
  off: string[]
}

export function presetDiff(access: ToolAccess): PresetDiff {
  const diff: PresetDiff = { changed: [], on: [], off: [] }

  for (const family of access.families) {
    // The Bot a worker's profile is capped by reads as a source the contract does not list (switches.go, Decision).
    const source: string = family.source
    if (family.state === "unavailable") diff.changed.push({ family, change: "unavailable" })
    else if (source !== "preset" && source !== "connection")
      diff.changed.push({ family, change: family.state === "off" ? "removed" : "added" })
    else if (family.state === "off") diff.off.push(family.name)
    else diff.on.push(family.name)
  }

  return diff
}
