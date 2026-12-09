import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, within } from "@testing-library/react"
import { expect, test, vi } from "vitest"

import type { Bot, Chat } from "@/api/generated/types.gen"

import { BotChats } from "./bot-chats"

const chat = (id: string, c: Partial<Chat> = {}): Chat => ({
  id,
  title: `Title ${id}`,
  bot: "bot_a",
  working: false,
  coordinator: true,
  routine: false,
  channel: false,
  work: false,
  created_at: "2026-12-06T09:00:00Z",
  updated_at: "2026-12-06T09:30:00Z",
  ...c,
})

const listed = vi.hoisted(() => ({ chats: [] as unknown[] }))
vi.mock("@/api/generated/sdk.gen", () => ({
  listChats: async () => ({ data: { data: listed.chats } }),
}))
vi.mock("@/features/approvals/use-approvals", () => ({ usePending: () => ({ data: [] }) }))
vi.mock("@/features/shell/chat-menu", () => ({ ChatMenu: () => null }))
vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children: React.ReactNode }) => <a href="/x">{children}</a>,
}))

const bot = { id: "bot_a", name: "Ann", main_chat: "cht_main" } as Bot

const shown = () =>
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <BotChats bot={bot} />
    </QueryClientProvider>,
  )

test("lists consult (work) chats in a group of their own, apart from other chats", async () => {
  listed.chats = [
    chat("cht_main"),
    chat("cht_other"),
    chat("cht_work", { work: true, title: "Asked by Bao" }),
  ]
  shown()

  const others = await screen.findByRole("list", { name: "Other chats of Ann" })
  expect(within(others).getByText("Title cht_other")).toBeInTheDocument()
  expect(within(others).queryByText("Asked by Bao")).not.toBeInTheDocument()

  const group = screen.getByRole("list", { name: "Consult" })
  expect(within(group).getByText("Asked by Bao")).toBeInTheDocument()
  expect(screen.getByRole("heading", { name: "Consult" })).toBeInTheDocument()
})

test("shows no Consult group when the Bot has no work chat", async () => {
  listed.chats = [chat("cht_main"), chat("cht_other")]
  shown()

  await screen.findByRole("list", { name: "Other chats of Ann" })
  expect(screen.queryByRole("heading", { name: "Consult" })).not.toBeInTheDocument()
})

test("hides the empty Other chats heading when only consult chats exist", async () => {
  listed.chats = [chat("cht_main"), chat("cht_work", { work: true, title: "Asked by Bao" })]
  shown()

  await screen.findByRole("list", { name: "Consult" })
  expect(screen.queryByRole("heading", { name: "Other chats" })).not.toBeInTheDocument()
})
