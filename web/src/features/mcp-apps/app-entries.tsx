import { Link } from "@tanstack/react-router"
import { AppWindow } from "lucide-react"
import type { MouseEvent } from "react"

import type { McpAppEntry } from "@/api/generated/types.gen"

import { useAppEntries, useOpenApp } from "./use-app-entries"

// AppEntries is the menu's group of pages from the owner's MCP servers (issue #3081); nothing when none offers one.
// Their titles are the servers' words, so they cannot pass for a place of Hypomnema's: they stand in a group of their
// own under its name, each with the one icon the client gives them all and, always in view, the server's label, which
// is the owner's word (the draft of MCP Apps, security part 6, "Imitation").
export function AppEntries() {
  const entries = useAppEntries()
  if (!entries.data?.length) return null

  return (
    <nav aria-labelledby="sidebar-apps" className="flex max-h-48 flex-col gap-px overflow-y-auto">
      <h2 id="sidebar-apps" className="px-2.5 py-1 text-xs font-medium text-muted-foreground">
        Apps from MCP servers
      </h2>
      {entries.data.map((entry) => (
        <Entry key={`${entry.server}/${entry.tool}`} entry={entry} />
      ))}
    </nav>
  )
}

function Entry({ entry }: { entry: McpAppEntry }) {
  const open = useOpenApp(entry)

  // A press that opens a new tab leaves this one alone; the new tab shows what was kept and offers to open.
  const press = (event: MouseEvent) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    open()
  }

  return (
    <Link
      to="/apps/$server/$tool"
      params={{ server: entry.server, tool: entry.tool }}
      onClick={press}
      className="flex min-h-8 shrink-0 items-center gap-2 rounded-lg px-2.5 text-sm font-medium text-muted-foreground/80 hover:bg-sidebar-row-hover hover:text-foreground [&.active]:bg-sidebar-row-active [&.active]:text-foreground"
    >
      <AppWindow className="size-4 shrink-0" aria-hidden />
      <bdi className="min-w-0 flex-1 truncate" title={entry.title}>
        {entry.title}
      </bdi>
      <span
        className="max-w-24 shrink-0 truncate text-xs text-secondary-label"
        title={`mcp:${entry.server}`}
      >
        {entry.server}
      </span>
    </Link>
  )
}
