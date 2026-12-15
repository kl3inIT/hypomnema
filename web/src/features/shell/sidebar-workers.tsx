import { Link } from "@tanstack/react-router"
import { CircleDot, CircleX } from "lucide-react"

import { dockIcons, dockTones } from "@/features/chat/dock-icons"
import { StopTask } from "@/features/chat/docked-work"
import { canStop, liveLine } from "@/features/chat/dock-state"
import { waitingText } from "@/features/work/waiting"
import type { Card } from "@/features/work/work-state"
import { showSoloChat } from "@/features/workbench/solo-chat"
import { taskTitle } from "@/lib/markdown-text"
import { cn } from "@/lib/utils"

import {
  SIDEBAR_WORKER_CAPS,
  type WorkerCounts,
  workerPage,
  workerState,
} from "./sidebar-workers-state"

// A Bot's workers under its sidebar row (issue #2674), after Orca's Bot sidebar (MIT, Copyright (c) 2026 Lovecast
// Inc., https://github.com/stablyai/orca): the row's worker counts are its fold, as the running summary and chevron
// fold a chat's workers (src/renderer/src/components/bots/BotChatTreeGroup.tsx ChatRowWork;
// mobile/src/bots/MobileBotChatRows.tsx), and each worker is a line under the Bot's avatar
// (BotSidebarEntry.tsx, BotChatTreeWorkerRow.tsx), opening its Task, with Stop on hover. Changed from Orca: the
// lines list straight under the Bot, which lists no chats (issue #361); a running worker says on a second line what
// it does now, as GitHub Actions' job steps and Manus's parallel tasks say their state under their title, where
// Orca keeps it in a hover card, because the owner follows what each worker does (owner, 2026-12-12); no line says
// how long a worker runs.

// WorkerFold is the end of a Bot's row with workers: how many need the owner, failed and run, which fold the list.
// It has no chevron: the row's one chevron opens the thread peek, as in Orca, whose worker counts are plain status
// beside the chat's own fold (BotChatTreeGroup.tsx:148-200, 296-309), and in OpenMausBot, whose Bot row has one
// chevron (src/components/Sidebar.tsx:871-877). The open count is filled instead (owner, 2026-12-15).
export function WorkerFold({
  name,
  counts,
  total,
  open,
  onToggle,
  className,
}: {
  name: string
  counts: WorkerCounts
  total: number
  open: boolean
  onToggle: () => void
  className?: string
}) {
  const said = [
    counts.needsYou ? `${counts.needsYou} need${counts.needsYou === 1 ? "s" : ""} you` : "",
    counts.failed ? `${counts.failed} failed` : "",
    counts.running ? `${counts.running} running` : "",
  ].filter(Boolean)
  const label = `${open ? "Hide" : "Show"} the ${total === 1 ? "worker" : `${total} workers`} of ${name}`

  return (
    <button
      type="button"
      aria-expanded={open}
      aria-label={said.length > 0 ? `${label}: ${said.join(", ")}` : label}
      title={said.join(" · ") || undefined}
      onClick={onToggle}
      className={cn(
        "flex h-5 items-center gap-1.5 rounded-md px-1.5 text-xs text-muted-foreground tabular-nums outline-none hover:bg-sidebar-row-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring max-md:h-7",
        open && "bg-sidebar-row-hover text-foreground",
        className,
      )}
    >
      {counts.needsYou > 0 && (
        <span className="flex items-center gap-0.5 font-semibold text-needs-you" aria-hidden>
          <span className="size-2 rounded-full bg-needs-you" />
          {counts.needsYou}
        </span>
      )}
      {counts.failed > 0 && (
        <span className="flex items-center gap-0.5 text-failed" aria-hidden>
          <CircleX className="size-3" />
          {counts.failed}
        </span>
      )}
      {counts.running > 0 && (
        <span className="flex items-center gap-0.5 text-running" aria-hidden>
          <CircleDot className="size-3" />
          {counts.running}
        </span>
      )}
      {said.length === 0 && <span aria-hidden>{total}</span>}
    </button>
  )
}

// SidebarWorkers lists a Bot's workers, the first page and a step of more at each press.
export function SidebarWorkers({
  name,
  workers,
  steps,
  onSteps,
}: {
  name: string
  workers: readonly Card[]
  steps: number
  onSteps: (steps: number) => void
}) {
  const { shown, more } = workerPage(workers, steps)

  return (
    <div className="flex flex-col ps-5 pb-1">
      <ul aria-label={`Workers of ${name}`} className="flex flex-col">
        {shown.map((card) => (
          <WorkerRow key={card.task.id} card={card} />
        ))}
      </ul>
      {(more > 0 || steps > 0) && (
        <span className="flex gap-2 ps-1.5">
          {more > 0 && (
            <button
              type="button"
              onClick={() => onSteps(steps + 1)}
              className="rounded-md py-1 text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring max-md:min-h-9"
            >
              Show {Math.min(more, SIDEBAR_WORKER_CAPS.step)} more
            </button>
          )}
          {steps > 0 && (
            <button
              type="button"
              onClick={() => onSteps(0)}
              className="rounded-md py-1 text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring max-md:min-h-9"
            >
              Show fewer
            </button>
          )}
        </span>
      )}
    </div>
  )
}

// WorkerRow is one worker: its state's icon, its Task's title on the whole width, and under it what it does while it
// runs, or the word of a worker that waits on the owner, or why a queued one waits. It opens its Run's chat with the Task's panel; Stop
// shows on hover, never on a touch screen, where the panel has it.
function WorkerRow({ card }: { card: Card }) {
  const { task, run } = card
  const chat = run.chat_id
  const state = workerState(card)
  const Icon = dockIcons[state.icon]
  const title = taskTitle(task, 120)
  const live = liveLine(task)
  const waits =
    state.tone === "needs-you"
      ? state.word
      : card.queued
        ? (waitingText(task.waiting_reason) ?? state.word)
        : undefined
  // What waits on the owner is said before what the worker did last, which a worker that asks keeps.
  const detail = state.tone === "needs-you" ? state.word : (live ?? waits)
  const label = `Open Task ${title}: ${state.word}${detail && detail !== state.word ? `. ${detail}` : ""}`
  const row =
    "flex min-h-7 w-full min-w-0 flex-1 items-start gap-2 rounded-md px-1.5 py-1 text-left text-xs outline-none hover:bg-sidebar-row-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset max-md:min-h-9"
  const body = (
    <>
      <Icon aria-hidden className={cn("mt-px size-3.5 shrink-0", dockTones[state.tone])} />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate text-foreground/90">{title}</span>
        {detail && (
          <span
            dir="auto"
            className={cn(
              "truncate",
              state.tone === "needs-you" ? dockTones[state.tone] : "text-muted-foreground",
            )}
            title={detail}
          >
            {detail}
          </span>
        )}
      </span>
    </>
  )

  return (
    <li className="group/task flex min-w-0 items-start gap-0.5">
      {chat ? (
        <Link
          to="/chats/$chatId"
          params={{ chatId: chat }}
          search={{ task: task.id }}
          // The Run's chat comes to the front of its page's tabs, so closing the panel shows it.
          onClick={() => showSoloChat(chat)}
          aria-label={label}
          className={row}
        >
          {body}
        </Link>
      ) : (
        <Link to="/team" search={{ task: task.id }} aria-label={label} className={row}>
          {body}
        </Link>
      )}
      {canStop(task) && (
        <span className="pointer-coarse:hidden">
          <StopTask task={task} />
        </span>
      )}
    </li>
  )
}
