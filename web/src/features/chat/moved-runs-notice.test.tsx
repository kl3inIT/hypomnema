import { render, screen } from "@testing-library/react"
import { describe, expect, test } from "vitest"

import type { ChatMessage } from "@/api/generated/types.gen"

import { ChatItemView } from "./chat-items"
import { chatItems, chatReducer, emptyChat } from "./chat-state"

// Issue #2156 (rows 3 & 5): a moved-Runs notice stays for pi with the Run ids, while the web shows it as a small,
// muted system line with no internal ids and no message bubble.
describe("moved-Runs notice", () => {
  const renderNotice = (m: ChatMessage) => {
    const items = chatItems(chatReducer(emptyChat, { type: "message", message: m }))
    expect(items).toHaveLength(1)
    expect(items[0]?.kind).toBe("notice")

    return render(<ChatItemView item={items[0]!} working={false} botName="coordinator" />)
  }

  const toMain =
    "Runs run_aaa, run_bbb moved here from chat cht_old1 when this chat became the Bot's main chat; " +
    "this chat coordinates them now and their events wake it. Read each one's current Tasks, unanswered " +
    "questions and review evidence before acting: hypomnema runs show <run> --json"

  // The rows kept before display_text (the last two) are rewritten from pi's text.
  test.each<[name: string, message: Partial<ChatMessage>, shown: string]>([
    [
      "the new main chat's line",
      { chat_id: "cht_new1", text: toMain, display_text: "2 Runs moved to this chat" },
      "2 Runs moved to this chat",
    ],
    [
      "the former main chat's line",
      {
        chat_id: "cht_old1",
        text: "Run run_aaa moved to chat cht_new1, the Bot's main chat now; their events wake that chat.",
        display_text: "1 Run moved to the main chat",
      },
      "1 Run moved to the main chat",
    ],
    [
      "the new main chat's line without display_text",
      { chat_id: "cht_new1", text: toMain },
      "2 runs moved here from the previous main chat",
    ],
    [
      "the former main chat's line without display_text",
      {
        chat_id: "cht_old1",
        text: "Runs run_aaa, run_bbb moved to chat cht_new1, the Bot's main chat now; their events wake that chat.",
      },
      "2 runs moved to this bot's main chat",
    ],
  ])("renders %s as a muted line with no internal ids", (_, message, shown) => {
    renderNotice({
      seq: 10,
      chat_id: "cht_1",
      role: "system",
      kind: "wake",
      text: "",
      created_at: "2026-12-05T10:00:00Z",
      ...message,
    })

    const note = screen.getByRole("note", { name: "Update from the control plane" })
    expect(note).toHaveClass("text-2xs", "text-muted-foreground")
    expect(note).toHaveTextContent(shown)
    expect(note.textContent).not.toMatch(/run_|cht_/)
    expect(screen.queryByTestId("reply")).not.toBeInTheDocument()
    expect(screen.queryByTestId("owner-message")).not.toBeInTheDocument()
  })
})
