import { useState } from "react"

// The Bots whose workers the owner unfolded in the sidebar (issue #2674) are kept in this browser only, as the folded
// departments are (collapsed-departments.ts) and as Orca keeps a Bot's fold on the client (MIT, Copyright (c) 2026
// Lovecast Inc., https://github.com/stablyai/orca; src/shared/bots/bot-sidebar-tree.ts foldOf: a Bot not named
// stays folded, live or not). Storage that is blocked or full only loses the fold.
const key = "hypomnema.sidebar.open-bot-workers"

function read(): string[] {
  try {
    const value: unknown = JSON.parse(window.localStorage.getItem(key) ?? "[]")

    return Array.isArray(value) ? value.filter((id): id is string => typeof id === "string") : []
  } catch {
    return []
  }
}

function write(ids: string[]) {
  try {
    window.localStorage.setItem(key, JSON.stringify(ids))
  } catch {
    // The fold is a convenience: without storage it lasts until the page is left.
  }
}

// useOpenBotWorkers is the Bots whose workers are unfolded and a toggle for one. A Bot's workers start folded and
// unfold only when the owner presses the count (owner, 2026-12-15). That departs from Orca, which unfolds the Bot of
// the line opened (BotSidebarEntry.tsx, observeBotActiveLine): reveal shows a Bot's workers for this view only and
// is never written, so the next visit is folded again.
export function useOpenBotWorkers() {
  const [kept, setKept] = useState(() => new Set(read()))
  const [revealed, setRevealed] = useState<ReadonlySet<string>>(() => new Set())

  const open = new Set([...kept, ...revealed])

  const toggle = (bot: string) => {
    const unfold = !open.has(bot)
    setRevealed((had) => {
      if (!had.has(bot)) return had
      const next = new Set(had)
      next.delete(bot)

      return next
    })
    setKept((had) => {
      const next = new Set(had)
      if (unfold) next.add(bot)
      else next.delete(bot)
      write([...next])

      return next
    })
  }

  const reveal = (bot: string) => {
    setRevealed((had) => (had.has(bot) ? had : new Set(had).add(bot)))
  }

  return { open, toggle, reveal }
}
