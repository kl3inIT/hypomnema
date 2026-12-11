import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, renderHook, waitFor } from "@testing-library/react"
import type { ReactNode } from "react"
import { afterEach, expect, test, vi } from "vitest"

import { getChatQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import type { Chat } from "@/api/generated/types.gen"

import type { ChatChoice } from "./chat-model-state"
import { useChatChoice } from "./use-chat-choice"

afterEach(() => vi.restoreAllMocks())

// Scenario: issue #2620. The owner picks a model, then at once its effort. The server handles each PATCH when it
// takes it up, and here it takes up the latest first: what it keeps and what the composer shows must still be the
// second choice, not the first, whose effort is the Bot's.
test("two quick choices are saved and shown in the order they were made", async () => {
  const chat = { id: "cht_1", bot: "hypo", provider: "", model: "", effort: "" } as Chat
  let saved = { ...chat }
  const held: { body: Partial<Chat>; answer: (r: Response) => void }[] = []
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const body = (await request.json()) as Partial<Chat>

    return new Promise<Response>((answer) => held.push({ body, answer }))
  })
  // serve takes up the latest request held, as a server that handles them out of order would.
  const serve = () => {
    const request = held.pop()
    if (!request) return false
    saved = { ...saved, ...request.body }
    request.answer(
      new Response(JSON.stringify(saved), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    )

    return true
  }
  const client = new QueryClient()
  const key = getChatQueryKey({ path: { chat_id: chat.id } })
  client.setQueryData(key, chat)
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
  const { result } = renderHook(() => useChatChoice(chat.id), { wrapper })
  const model: ChatChoice = { provider: "gateway", model: "gpt-sol", effort: "" }
  const effort: ChatChoice = { ...model, effort: "high" }

  await act(async () => {
    void result.current(model)
    void result.current(effort)
  })
  expect(client.getQueryData<Chat>(key)?.effort).toBe("high")

  await waitFor(async () => {
    await act(async () => {
      serve()
    })
    expect(held).toHaveLength(0)
    expect(client.isMutating()).toBe(0)
  })
  await waitFor(() => expect(saved.effort).toBe("high"))
  expect(client.getQueryData<Chat>(key)).toMatchObject(effort)
})
