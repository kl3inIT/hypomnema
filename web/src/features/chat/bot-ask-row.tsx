import { Link } from "@tanstack/react-router"
import { useState } from "react"
import {
  ArrowLeft,
  ArrowRight,
  CircleAlert,
  Hourglass,
  MessageCircleQuestion,
  Check,
} from "lucide-react"

import type { ChatBotAsk } from "@/api/generated/types.gen"
import { useBotNames } from "@/features/bots/use-bots"
import { cn } from "@/lib/utils"

import { useOverflow } from "./use-overflow"
import { WorkLogBlock, WorkLogRow } from "./work-log"

// A Bot's question to another Bot, kept in the chat as a row (issue #2250): in the asking chat it says whom was
// asked, what, and how it stands (waiting, answered, failed), and opens the work chat the asked Bot answers in; in
// the work chat it is the question, with a link back to the asking chat. Drawn as the Approval's row is (adapted from
// t3code's work-log rows, see approval-row.tsx); Orca's owner card (src/main/runtime/rpc/methods/orchestration/
// messaging/bot-request-owner-card.ts) and OpenMausBot's ask cards (server/host/ask-cards.ts) show a Bot's request to
// the owner the same way. The answer itself comes as a notice below the row.

const states: Record<ChatBotAsk["state"], { words: string; icon: typeof Check; tone: string }> = {
  pending: { words: "waiting", icon: Hourglass, tone: "text-muted-foreground" },
  answered: { words: "answered", icon: Check, tone: "text-done" },
  failed: { words: "failed", icon: CircleAlert, tone: "text-destructive" },
  stopped: { words: "stopped", icon: CircleAlert, tone: "text-muted-foreground" },
}

export function BotAskRow({ ask, chat }: { ask: ChatBotAsk; chat: string }) {
  const nameOf = useBotNames()
  const asking = chat === ask.from_chat
  const state = states[ask.state]
  const StateIcon = state.icon
  const other = nameOf(asking ? ask.to_bot : ask.from_bot)
  const label = asking ? `Asked ${other}` : `${other} asks`
  const linkTo = asking ? ask.work_chat : ask.from_chat
  const LinkIcon = asking ? ArrowRight : ArrowLeft
  const [open, setOpen] = useState(false)
  const { ref, overflows } = useOverflow<HTMLSpanElement>(open)

  return (
    <WorkLogBlock>
      <div
        role="note"
        aria-label={`${label}: ${state.words}`}
        data-bot-ask={ask.state}
        className="chat-plain-surface rounded-md"
      >
        <WorkLogRow
          wrapLabel
          icon={
            <MessageCircleQuestion
              aria-hidden="true"
              className="size-4 stroke-2 text-muted-foreground"
            />
          }
          label={
            <span
              ref={ref}
              className={cn("break-words select-text", !open && "line-clamp-2")}
              title={open ? undefined : ask.question}
            >
              <span className="font-medium">{label}:</span>
              <span className="ms-1.5 text-foreground/80">{ask.question}</span>
            </span>
          }
          trailing={
            <span className={cn("flex shrink-0 items-center gap-1 text-xs", state.tone)}>
              <StateIcon aria-hidden="true" className="size-3.5" />
              {state.words}
            </span>
          }
        >
          {(linkTo || overflows || open) && (
            <div className="ms-7.5 flex flex-wrap items-center gap-1 pb-1">
              {(overflows || open) && (
                <button
                  type="button"
                  aria-expanded={open}
                  onClick={() => setOpen(!open)}
                  className="rounded-md px-2 py-1 text-xs font-semibold text-muted-foreground hover:bg-accent hover:text-foreground"
                >
                  {open ? "Show less" : "Show more"}
                </button>
              )}
              {linkTo && (
                <Link
                  to="/chats/$chatId"
                  params={{ chatId: linkTo }}
                  aria-label={
                    asking ? `Open the chat ${other} answers in` : `Back to ${other}'s chat`
                  }
                  className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-semibold text-muted-foreground hover:bg-accent hover:text-foreground"
                >
                  {!asking && <LinkIcon aria-hidden className="size-3.25" />}
                  {asking ? "Open the answer chat" : `Back to ${other}'s chat`}
                  {asking && <LinkIcon aria-hidden className="size-3.25" />}
                </Link>
              )}
            </div>
          )}
        </WorkLogRow>
      </div>
    </WorkLogBlock>
  )
}
