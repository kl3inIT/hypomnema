import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { Chat } from "@/api/generated/types.gen"

import { ChatMenu } from "./chat-menu"

const chat = (extra: Partial<Chat> = {}): Chat => ({
  id: "cht_one",
  title: "Plan the trip",
  bot: "coordinator",
  working: false,
  coordinator: true,
  routine: false,
  channel: false,
  work: false,
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
  ...extra,
})

let patched: { path: string; body: unknown }[] = []
let refuse = false

beforeEach(() => {
  patched = []
  refuse = false
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const req =
      input instanceof Request ? input : new Request(new URL(String(input), "http://h"), init)
    const json = { "Content-Type": "application/json" }
    if (req.method === "PATCH") {
      patched.push({ path: new URL(req.url).pathname, body: await req.json() })
      if (refuse) {
        return new Response(
          JSON.stringify({ code: "invalid", message: "a chat title is at most 80 characters" }),
          {
            status: 400,
            headers: json,
          },
        )
      }
      return new Response(JSON.stringify(chat()), { status: 200, headers: json })
    }
    return new Response(JSON.stringify({ data: [] }), { status: 200, headers: json })
  })
})

afterEach(() => vi.restoreAllMocks())

function open(c: Chat) {
  const router = createRouter({
    routeTree: createRootRoute({ component: () => <ChatMenu chat={c} current={false} /> }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

test("Rename sends the trimmed title of the chat and closes", async () => {
  open(chat())
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Actions for Plan the trip" }))
  await user.click(await screen.findByRole("menuitem", { name: "Rename" }))
  const input = await screen.findByRole("textbox", { name: "Title" })
  await user.clear(input)
  await user.type(input, "  Book the flights  ")
  await user.click(screen.getByRole("button", { name: "Rename" }))

  await waitFor(() => expect(patched).toHaveLength(1))
  expect(patched[0]).toEqual({ path: "/api/v1/chats/cht_one", body: { title: "Book the flights" } })
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
})

test("a refusal keeps the dialog open with the server's message", async () => {
  refuse = true
  open(chat())
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Actions for Plan the trip" }))
  await user.click(await screen.findByRole("menuitem", { name: "Rename" }))
  const input = await screen.findByRole("textbox", { name: "Title" })
  await user.clear(input)
  await user.type(input, "Lark: x")
  await user.click(screen.getByRole("button", { name: "Rename" }))

  expect(await screen.findByText(/at most 80 characters/)).toBeInTheDocument()
  expect(screen.getByRole("dialog")).toBeInTheDocument()
})

test("a Lark chat has no Rename", async () => {
  open(chat({ channel: true, title: "Lark: Ann" }))
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Actions for Lark: Ann" }))
  expect(await screen.findByRole("menuitem", { name: "Delete" })).toBeInTheDocument()
  expect(screen.queryByRole("menuitem", { name: "Rename" })).not.toBeInTheDocument()
})

test("the Bot's menu says Rename chat, and a title counts characters, not UTF-16 units", async () => {
  const router = createRouter({
    routeTree: createRootRoute({
      component: () => (
        <ChatMenu chat={chat()} current={false} label="Actions for coordinator">
          <span />
        </ChatMenu>
      ),
    }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })
  render(
    <QueryClientProvider client={new QueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Actions for coordinator" }))
  await user.click(await screen.findByRole("menuitem", { name: "Rename chat" }))
  const input = await screen.findByRole("textbox", { name: "Title" })
  await user.clear(input)
  await user.click(input)
  await user.paste("😀".repeat(80))
  expect(screen.getByRole("button", { name: "Rename" })).toBeEnabled()
  await user.paste("😀")
  expect(screen.getByRole("button", { name: "Rename" })).toBeDisabled()
})
