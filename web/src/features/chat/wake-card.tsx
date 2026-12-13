import { Link, useNavigate } from "@tanstack/react-router"
import {
  Ban,
  ChevronDown,
  Circle,
  CircleCheck,
  CircleDot,
  CirclePause,
  CircleX,
  MessageCircleQuestion,
  TriangleAlert,
  type LucideIcon,
} from "lucide-react"
import { useMemo, useState } from "react"

import "@/api/client"
import type { ChatWake } from "@/api/generated/types.gen"
import { Button, buttonVariants } from "@/components/ui/button"
import { PullRequestBadge } from "@/features/work/pull-request-badge"
import { useRun, useWork } from "@/features/work/use-work"
import { useNow } from "@/hooks/use-now"
import { taskTitle } from "@/lib/markdown-text"
import { elapsed } from "@/lib/time"
import { cn } from "@/lib/utils"

import { useDock } from "./dock-context"
import { useOverflow } from "./use-overflow"
import { wakeLine, type WakeIcon, type WakeLink, type WakeNames, type WakeTone } from "./wake"

// A wake-up as a card across the lane (issue #303), adapted from t3code (MIT, Copyright (c) 2026 T3 Tools Inc.,
// https://github.com/pingdotgg/t3code): chat/TimelineSystemDivider.tsx (a line across the lane, an icon, a label,
// a detail and a pill to act on) and chat/MarkdownThreadLink.tsx with ThreadContextChip.tsx (other work named by
// its title, as a chip that opens it). The icon by status follows Orca's task rows (MIT, Copyright (c) 2026
// Lovecast Inc., https://github.com/stablyai/orca; native-chat/tools/tasks/NativeChatTaskList.tsx), whose status
// is in words beside the icon. Changed: the Task opens its panel over the chat, and the Run opens its strip docked
// above the composer (issue #314), or its own chat when it is another chat's (issue #327); the line is not read
// again live, as neither reference does on such a line, but for a Task's end: it carries the Task's result and its
// pull request, and a Task that runs again shows how it stands now, as t3code's subagent notice
// (chat/V2LifecycleRow.tsx, SubagentNotificationLink; issue #687). Since issue #2631 it is one see-through pill, as
// the notice row and Telegram Web K's service message: the work named by bold words rather than a chip inside it,
// the pull request as "#N merged" in its state's colour, and the result on its own line below.

const icons: Record<WakeIcon, LucideIcon> = {
  working: CircleDot,
  queued: Circle,
  done: CircleCheck,
  failed: CircleX,
  blocked: CirclePause,
  canceled: Ban,
  question: MessageCircleQuestion,
  escalation: TriangleAlert,
}

const tones: Record<WakeTone, string> = {
  running: "text-running",
  done: "text-done",
  failed: "text-failed",
  "needs-you": "text-needs-you",
  quiet: "text-muted-foreground",
}

export function WakeCard({ wake, at }: { wake: ChatWake; at?: string }) {
  const names = useWakeNames()
  const line = wakeLine(wake, names, at)
  const Icon = icons[line.icon]
  const tone = tones[line.tone]
  // A Task's title says it is a Task; the word stays in the line's name for a screen reader.
  const before = line.link?.kind === "task" ? "" : line.before

  return (
    <div
      role="note"
      aria-label={line.text}
      data-wake={line.tone}
      className="flex min-w-0 items-center gap-2 py-2 text-2xs text-muted-foreground"
    >
      <span aria-hidden="true" className="h-px min-w-4 flex-1 bg-border/70" />
      <div className="chat-system-surface flex max-w-[min(36rem,calc(100%-2rem))] min-w-0 flex-col items-center gap-0.5 rounded-2xl px-3 py-1 text-center">
        <p className="flex min-w-0 flex-wrap items-center justify-center gap-x-1.5 gap-y-0.5">
          <Icon aria-hidden="true" className={cn("size-3.5 shrink-0", tone)} />
          {before && <span className="font-medium">{before}</span>}
          {line.link && <WakeChip link={line.link} />}
          {line.after && (
            <span className={cn("font-medium", tone)}>
              {line.after}
              {line.since && <Since from={line.since} />}
            </span>
          )}
          {line.action && <WakeChip link={line.action} />}
          {line.pr && (
            <>
              <span aria-hidden="true">·</span>
              <PullRequestBadge pr={line.pr} inline />
            </>
          )}
        </p>
        {line.detail && <Detail text={line.detail} />}
      </div>
      <span aria-hidden="true" className="h-px min-w-4 flex-1 bg-border/70" />
    </div>
  )
}

// Detail is the line below the words, two lines of it; when it is cut, a chevron opens it whole, as the notice row's
// does (chat-items.tsx, Notice; issue #2631). The paragraph keeps its place: the element that is measured must be the
// one that stays, or a replaced one reads as nothing left to cut.
function Detail({ text }: { text: string }) {
  const [open, setOpen] = useState(false)
  const { ref, overflows } = useOverflow<HTMLParagraphElement>(open)

  return (
    <span className="flex max-w-full min-w-0 items-start gap-1">
      <p
        ref={ref}
        className={cn(
          "max-w-full break-words text-faint-foreground",
          !open && "line-clamp-2",
          open && "whitespace-pre-wrap",
        )}
      >
        {text}
      </p>
      {(overflows || open) && (
        <Button
          variant="ghost"
          size="icon-xs"
          aria-expanded={open}
          aria-label={open ? "Show less of the result" : "Show the whole result"}
          onClick={() => setOpen(!open)}
        >
          <ChevronDown aria-hidden="true" className={cn(open && "rotate-180")} />
        </Button>
      )}
    </span>
  )
}

// Since is how long a Task that runs again has run, ticking on the page.
function Since({ from }: { from: string }) {
  const now = useNow()

  return <span className="tabular-nums"> {elapsed(from, now)}</span>
}

// WakeChip opens the work a line names: a Task in its panel over the chat (the page keeps it in its URL, as the
// Team page does), a Run in the dock above the composer when this chat docks it, else in its own chat.
function WakeChip({ link }: { link: WakeLink }) {
  const navigate = useNavigate()
  const dock = useDock()
  const label = <span className="min-w-0 break-words">{link.label}</span>

  if (link.kind === "run" && dock.docked(link.id)) {
    return (
      <Button
        variant="title"
        size="text"
        aria-label={`Show Run ${link.label}`}
        onClick={() => dock.show(link.id)}
      >
        {label}
      </Button>
    )
  }

  if (link.kind === "run") return <RunChatChip runId={link.id} label={link.label} />

  return (
    <Button
      variant="title"
      size="text"
      aria-label={`Open Task ${link.label}`}
      onClick={() =>
        void navigate({
          to: ".",
          search: (prev: Record<string, unknown>) => ({ ...prev, task: link.id }),
        })
      }
    >
      {label}
    </Button>
  )
}

// RunChatChip opens another chat's Run in that chat, where it is docked (issue #327). The Run is read as the dock
// reads it, so a chip the dock already found foreign opens at once. A Run with no chat opens its first Task's panel
// over this chat, as a Task's chip does; until the Run is read, the chip only names it.
function RunChatChip({ runId, label }: { runId: string; label: string }) {
  const navigate = useNavigate()
  const run = useRun(runId)
  const chatId = run.data?.chat_id
  const first = run.data?.tasks[0]?.id
  const text = <span className="min-w-0 break-words">{label}</span>

  if (chatId) {
    return (
      <Link
        to="/chats/$chatId"
        params={{ chatId }}
        aria-label={`Open Run ${label} in its chat`}
        className={cn(buttonVariants({ variant: "title", size: "text" }))}
      >
        {text}
      </Link>
    )
  }

  return (
    <Button
      variant="title"
      size="text"
      aria-label={`Open Run ${label}`}
      disabled={!first}
      onClick={() =>
        void navigate({
          to: ".",
          search: (prev: Record<string, unknown>) => ({ ...prev, task: first }),
        })
      }
    >
      {text}
    </Button>
  )
}

// useWakeNames names a wake-up's ids from the work the app already reads: a Task's title (falling back to its
// spec's first line) and its agent, a Run's objective, an open question's text. The Task itself is the one the
// chat's dock read with its Run, else the board's.
function useWakeNames(): WakeNames {
  const { cards } = useWork()
  const dock = useDock()

  return useMemo(() => {
    const tasks = new Map(
      cards.map((c) => [
        c.task.id,
        { title: taskTitle(c.task), agent: c.task.profile, now: c.task },
      ]),
    )
    const runs = new Map(cards.map((c) => [c.run.id, c.run.objective]))
    const questions = new Map(
      cards.flatMap((c) =>
        [c.question, c.piQuestion].flatMap((q) => (q ? [[q.id, q.text] as const] : [])),
      ),
    )

    return {
      task: (id) => {
        const docked = dock.task(id)
        if (!docked) return tasks.get(id)

        return { title: taskTitle(docked), agent: docked.profile, now: docked }
      },
      run: (id) => runs.get(id),
      question: (id) => questions.get(id),
    }
  }, [cards, dock])
}
