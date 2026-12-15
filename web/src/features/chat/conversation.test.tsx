import { act, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeAll, describe, expect, test, vi } from "vitest"

import type { ChatMessage } from "@/api/generated/types.gen"

import { emptyChat, type ChatView } from "./chat-state"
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

vi.mock("./chat-items", () => ({
  ChatItemView: ({ item }: { item: { key: string; message?: ChatMessage; text?: string } }) => (
    <div data-testid="chat-item" data-item-key={item.key}>
      {item.message?.text ?? item.text ?? item.key}
    </div>
  ),
}))

function makeMessages(count: number): ChatMessage[] {
  return Array.from({ length: count }, (_, i) => ({
    seq: i + 1,
    chat_id: "cht_test",
    role: i % 2 === 0 ? "owner" : "coordinator",
    text: `Message number ${i + 1}`,
    created_at: "2026-11-15T09:00:00Z",
  }))
}

function makeView(count: number, overrides: Partial<ChatView> = {}): ChatView {
  return {
    ...emptyChat,
    loaded: true,
    messages: makeMessages(count),
    ...overrides,
  }
}

describe("Conversation", () => {
  test("renders small conversations directly without virtualization", () => {
    const { container } = render(
      <Conversation view={makeView(10)} botName="Builder" empty={<div>Empty</div>} />,
    )

    expect(container.querySelector('[data-virtualized="true"]')).not.toBeInTheDocument()
    expect(screen.getAllByTestId("chat-item")).toHaveLength(10)
    expect(screen.getByText("Message number 1")).toBeInTheDocument()
    expect(screen.getByText("Message number 10")).toBeInTheDocument()
  })

  test("virtualizes long conversations (>60 items) and preserves Load earlier messages", async () => {
    const user = userEvent.setup()
    const onLoadEarlier = vi.fn<() => void>()
    const total = 120

    const { container } = render(
      <Conversation
        view={makeView(total, { earlier: true })}
        botName="Builder"
        empty={<div>Empty</div>}
        onLoadEarlier={onLoadEarlier}
      />,
    )

    const virtualBox = container.querySelector<HTMLElement>('[data-virtualized="true"]')
    expect(virtualBox).toBeInTheDocument()
    expect(Number.parseInt(virtualBox?.style.height ?? "0", 10)).toBeGreaterThan(0)

    const mounted = screen.getAllByTestId("chat-item")
    expect(mounted.length).toBeGreaterThan(0)
    expect(mounted.length).toBeLessThan(total)

    const loadEarlierBtn = screen.getByRole("button", { name: "Load earlier messages" })
    await user.click(loadEarlierBtn)
    expect(onLoadEarlier).toHaveBeenCalledTimes(1)
  })
})

// Scenario (issue #2452): the owner reloads a chat's page while its Bot has worked for 35 seconds. The line counts
// from the turn's start the server sent, not from the reload, and goes on counting; a server that sends no start
// leaves it counting from when the page saw pi working.
describe("Working for", () => {
  const now = Date.parse("2026-12-09T10:16:05Z")

  afterEach(() => {
    vi.useRealTimers()
  })

  test("counts from the start of the turn the server sent", () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now })

    render(
      <Conversation
        view={makeView(2, { working: true, workingSince: "2026-12-09T10:15:30Z" })}
        botName="Builder"
        empty={<div>Empty</div>}
      />,
    )

    expect(screen.getByText("for 35s")).toBeInTheDocument()

    act(() => {
      vi.advanceTimersByTime(30_000)
    })

    expect(screen.getByText("for 1m 5s")).toBeInTheDocument()
  })

  test("counts from when the page saw pi working when the server sent no start", () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now })

    render(
      <Conversation
        view={makeView(2, { working: true })}
        botName="Builder"
        empty={<div>Empty</div>}
      />,
    )

    expect(screen.getByText("for 0s")).toBeInTheDocument()
  })

  test("never counts below 0 when the server's clock runs ahead", () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now })

    render(
      <Conversation
        view={makeView(2, { working: true, workingSince: "2026-12-09T10:16:09Z" })}
        botName="Builder"
        empty={<div>Empty</div>}
      />,
    )

    expect(screen.getByText("for 0s")).toBeInTheDocument()
  })

  test("reads Compacting conversation while pi compacts, with the time since the turn started", () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now })

    render(
      <Conversation
        view={makeView(2, {
          working: true,
          compacting: true,
          workingSince: "2026-12-09T10:15:30Z",
        })}
        botName="Builder"
        empty={<div>Empty</div>}
      />,
    )

    expect(screen.getByText("Compacting conversation")).toBeInTheDocument()
    expect(screen.queryByText("Working")).not.toBeInTheDocument()
    expect(screen.getByText("for 35s")).toBeInTheDocument()
  })

  test("reads Working when pi does not compact", () => {
    render(
      <Conversation
        view={makeView(2, { working: true, compacting: false })}
        botName="Builder"
        empty={<div>Empty</div>}
      />,
    )

    expect(screen.getByText("Working")).toBeInTheDocument()
    expect(screen.queryByText("Compacting conversation")).not.toBeInTheDocument()
  })
})
