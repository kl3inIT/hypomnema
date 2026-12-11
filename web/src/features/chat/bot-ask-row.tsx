import { Link } from "@tanstack/react-router"
import { useState } from "react"
import {
  ArrowLeft,
  ArrowRight,
  CircleAlert,
  Hourglass,
  MessageCircleQuestion,
  Check,
  Forward,
} from "lucide-react"

import type { ChatBotAsk } from "@/api/generated/types.gen"
import { useBots, useBotNames } from "@/features/bots/use-bots"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

import { useComposerPut, useForwarded } from "./composer-put-context"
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

// What "Forward to the main chat" puts in the composer: the question and, once answered, the answer; when the
// question was forwarded before, the answer alone if the question is still in the draft. What was forwarded is the
// question and answer, not the Bot names.
function forwardText(from: string, to: string, ask: ChatBotAsk, before: string | undefined) {
  const answer = ask.state === "answered" && ask.answer ? `${to}'s answer: ${ask.answer}` : ""
  const asked = `${from} asked ${to}: ${ask.question}`

  return {
    text: answer ? `${asked}\n\n${answer}` : asked,
    whenDrafted: before !== undefined && answer ? { has: asked, use: answer } : undefined,
  }
}

export function BotAskRow({ ask, chat }: { ask: ChatBotAsk; chat: string }) {
  const nameOf = useBotNames()
  const put = useComposerPut()
  const [before, remember] = useForwarded(ask.id)
  const isMain = useBots().data?.find((b) => b.id === ask.to_bot)?.main_chat === chat
  const what = `${ask.question}\u0000${ask.state === "answered" ? (ask.answer ?? "") : ""}`
  const forwarded = before === what
  const asking = chat === ask.from_chat
  // A line in neither chat of the ask is its notice in the asked Bot's main chat (issue #2454).
  const notice = !asking && chat !== ask.work_chat
  const state = states[ask.state]
  const StateIcon = state.icon
  const other = nameOf(asking || notice ? ask.to_bot : ask.from_bot)
  const label = notice
    ? `${nameOf(ask.from_bot)} asked ${nameOf(ask.to_bot)}`
    : asking
      ? `Asked ${other}`
      : `${other} asks`
  const linkTo = asking || notice ? ask.work_chat : ask.from_chat
  // forward: the link goes on to the work chat; otherwise it goes back to the asking chat.
  const forward = asking || notice
  const LinkIcon = forward ? ArrowRight : ArrowLeft
  const canForward = notice && put && isMain
  const [open, setOpen] = useState(false)
  const { ref, overflows } = useOverflow<HTMLSpanElement>(open)

  return (
    <WorkLogBlock>
      <div
        role="note"
        aria-label={`${label}: ${state.words}`}
        data-bot-ask={ask.state}
        className="chat-system-surface rounded-md"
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
          {(linkTo || overflows || open || canForward) && (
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
                    forward ? `Open the chat ${other} answers in` : `Back to ${other}'s chat`
                  }
                  className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-semibold text-muted-foreground hover:bg-accent hover:text-foreground"
                >
                  {!forward && <LinkIcon aria-hidden className="size-3.25" />}
                  {forward ? "Open the answer chat" : `Back to ${other}'s chat`}
                  {forward && <LinkIcon aria-hidden className="size-3.25" />}
                </Link>
              )}
              {canForward && (
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  disabled={forwarded}
                  onClick={() => {
                    const { text, whenDrafted } = forwardText(
                      nameOf(ask.from_bot),
                      nameOf(ask.to_bot),
                      ask,
                      before,
                    )
                    put(text, whenDrafted)
                    remember(what)
                  }}
                >
                  <Forward aria-hidden className="size-3.25" />
                  {forwarded ? "Forwarded" : "Forward to the main chat"}
                </Button>
              )}
            </div>
          )}
        </WorkLogRow>
      </div>
    </WorkLogBlock>
  )
}
