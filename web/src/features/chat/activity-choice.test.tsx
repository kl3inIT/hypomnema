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
