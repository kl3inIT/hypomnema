import { render, screen } from "@testing-library/react"
import { describe, expect, test, vi } from "vitest"

import type { ChatBotAsk, ChatMessage } from "@/api/generated/types.gen"

import { ChatItemView } from "./chat-items"
import { chatItems, chatReducer, emptyChat } from "./chat-state"

vi.mock("@/features/bots/use-bots", () => ({
  useBotNames: () => (id: string) => ({ bot_a: "Ann", bot_b: "Bao" })[id] ?? id,
}))
vi.mock("@tanstack/react-router", () => ({
  Link: ({
    to,
    params,
    children,
    ...rest
  }: Record<string, unknown> & { params: { chatId: string } }) => (
    <a href={`${String(to).replace("$chatId", params.chatId)}`} {...(rest as object)}>
      {children as never}
    </a>
  ),
}))

const ask = (state: ChatBotAsk["state"]): ChatBotAsk => ({
  id: "ask_1",
  from_bot: "bot_a",
  from_chat: "cht_a",
  to_bot: "bot_b",
  work_chat: "cht_w",
  state,
  question: "How many orders shipped?",
})

const line = (chat: string, state: ChatBotAsk["state"]): ChatMessage => ({
  seq: 3,
  chat_id: chat,
  role: "system",
  kind: "wake",
  text: "Asked Bao: How many orders shipped?",
  bot_ask: ask(state),
  created_at: "2026-12-06T09:30:00Z",
})

const drawn = (m: ChatMessage) => {
  const items = chatItems(chatReducer(emptyChat, { type: "message", message: m }))
  const item = items[0]
  if (!item) throw new Error("nothing drawn")
  render(<ChatItemView item={item} working={false} botName="Ann" />)

  return items
}

// A Bot's question is a row in the asking chat and in the chat that answers it (issue #2250).
describe("a Bot's question row", () => {
  test.each([
    ["pending", "waiting"],
    ["answered", "answered"],
    ["failed", "failed"],
  ] as const)("in the asking chat says %s and opens the work chat", (state, words) => {
    expect(drawn(line("cht_a", state)).map((i) => i.kind)).toEqual(["bot-ask"])
    const row = screen.getByRole("note", { name: `Asked Bao: ${words}` })
    expect(row).toHaveTextContent("How many orders shipped?")
    expect(screen.getByRole("link", { name: "Open the chat Bao answers in" })).toHaveAttribute(
      "href",
      "/chats/cht_w",
    )
  })

  test("in the work chat shows the question with a link back", () => {
    drawn(line("cht_w", "pending"))
    expect(screen.getByRole("note", { name: "Ann asks: waiting" })).toHaveTextContent(
      "How many orders shipped?",
    )
    expect(screen.getByRole("link", { name: "Back to Ann's chat" })).toHaveAttribute(
      "href",
      "/chats/cht_a",
    )
  })
})
