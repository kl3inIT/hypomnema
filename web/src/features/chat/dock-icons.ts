import {
  Ban,
  Circle,
  CircleAlert,
  CircleCheck,
  CircleDot,
  CirclePause,
  CircleStop,
  CircleX,
  MessageCircleQuestion,
  type LucideIcon,
} from "lucide-react"

import type { DockIcon, DockTone } from "./dock-state"

// The icon and the colour of a Task's state (dock-state.ts taskState), the same in the chat's docked work and under
// a Bot in the sidebar (issue #2674).
export const dockIcons: Record<DockIcon, LucideIcon> = {
  queued: Circle,
  working: CircleDot,
  done: CircleCheck,
  failed: CircleX,
  lost: CircleAlert,
  blocked: CirclePause,
  canceled: Ban,
  question: MessageCircleQuestion,
  stopping: CircleStop,
}

export const dockTones: Record<DockTone, string> = {
  running: "text-running",
  done: "text-done",
  failed: "text-failed",
  "needs-you": "text-needs-you",
  quiet: "text-muted-foreground",
}
