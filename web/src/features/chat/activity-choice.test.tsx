import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { beforeAll, expect, test } from "vitest"

import { chatReducer, emptyChat, type ChatAction, type ChatView } from "./chat-state"
import { Conversation } from "./conversation"

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class ResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    }
  }
})

const viewAfter = (actions: ChatAction[], from: ChatView) => actions.reduce(chatReducer, from)

const drawn = (view: ChatView) => (
  <Conversation view={view} botName="reporter" empty={<div>Empty</div>} />
)

// Scenario: pi runs two tools in parallel and none has finished, so the group has no kept step yet (issue #2453,
// review of #2460). The owner closes it; the first result then arrives, which turns the group's key from `live` into
// the kept message's seq. The group stays closed, and the next tool to start joins it closed.
test("the group the owner closed stays closed when its first tool finishes", async () => {
  const user = userEvent.setup()
  const started = viewAfter(
    [
      {
        type: "message",
        message: {
          seq: 1,
          chat_id: "cht_1",
          role: "owner",
          text: "send the report",
          created_at: "2026-12-09T09:00:00Z",
        },
      },
      { type: "state", working: true },
      {
        type: "tool",
        activity: { phase: "start", id: "t1", name: "bash", args: { command: "ls" } },
      },
      {
        type: "tool",
        activity: { phase: "start", id: "t2", name: "bash", args: { command: "pwd" } },
      },
    ],
    { ...emptyChat, loaded: true },
  )
  const { rerender } = render(drawn(started))

  const group = () => screen.getByRole("button", { name: /Ran \d tools/ })
  expect(group()).toHaveAttribute("aria-expanded", "true")
  await user.click(group())
  expect(group()).toHaveAttribute("aria-expanded", "false")

  const finished = viewAfter(
    [
      {
        type: "message",
        message: {
          seq: 2,
          chat_id: "cht_1",
          role: "tool",
          text: "pi ran bash: pwd",
          created_at: "2026-12-09T09:00:05Z",
          parts: [
            { type: "tool_result", id: "t2", name: "bash", args: { command: "pwd" }, output: "/" },
          ],
        },
      },
    ],
    started,
  )
  rerender(drawn(finished))
  expect(group()).toHaveAttribute("aria-expanded", "false")
  expect(screen.queryByRole("button", { name: /Ran pwd/ })).not.toBeInTheDocument()

  const more = viewAfter(
    [
      {
        type: "tool",
        activity: { phase: "start", id: "t3", name: "bash", args: { command: "date" } },
      },
    ],
    finished,
  )
  rerender(drawn(more))
  expect(screen.getByRole("button", { name: /Ran 3 tools/ })).toHaveAttribute(
    "aria-expanded",
    "false",
  )
})

// The newest page opens on the quiet reply to a wake-up of the page before it. Reading that page brings an escalation,
// which is drawn apart from the line (review of #2952).
test("a quiet line keeps focus when an older card splits off what was before it", () => {
  const row = (seq: number, wake?: { event: "escalation" | "task.status" }) => ({
    seq,
    chat_id: "cht_1",
    role: wake ? ("system" as const) : ("coordinator" as const),
    kind: wake ? ("wake" as const) : undefined,
    wake,
    text: "",
    parts: wake ? undefined : [{ type: "text" as const }],
    created_at: `2026-12-09T09:00:0${seq}Z`,
    delivered_at: wake ? `2026-12-09T09:00:0${seq}Z` : undefined,
  })
  const newest = viewAfter(
    [
      {
        type: "history",
        messages: [row(2), row(3, { event: "task.status" }), row(4)],
        earlier: true,
      },
    ],
    emptyChat,
  )
  // The escalation's card asks for the names of what it reports.
  const client = new QueryClient({ defaultOptions: { queries: { enabled: false } } })
  const { rerender } = render(drawn(newest), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  })
  const line = screen.getByRole("button", { name: "1 worker update" })
  line.focus()

  rerender(
    drawn(
      viewAfter(
        [{ type: "history", messages: [row(1, { event: "escalation" })], earlier: false }],
        newest,
      ),
    ),
  )

  expect(screen.getByRole("button", { name: "1 worker update" })).toBe(line)
  expect(line).toHaveFocus()
})
