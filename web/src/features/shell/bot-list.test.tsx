import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import { SidebarProvider } from "@/components/ui/sidebar"

import { BotList } from "./bot-list"

const mainChat = {
  id: "cht_main",
  bot: "asked",
  title: "Main",
  working: false,
  coordinator: true,
  routine: false,
  channel: false,
  work: false,
  created_at: "2026-12-06T09:00:00Z",
  updated_at: "2026-12-06T09:00:00Z",
}

const regularChat = {
  ...mainChat,
  id: "cht_regular",
  title: "Other chat",
}

const workChat = {
  ...mainChat,
  id: "cht_work",
  title: "Asked by Asker: Q?",
  work: true,
}

beforeEach(() => {
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = new URL(input instanceof Request ? input.url : String(input), "http://h")
    const body =
      url.pathname === "/api/v1/bots"
        ? { data: [{ id: "asked", name: "Asked", main_chat: mainChat.id }] }
        : url.pathname === "/api/v1/chats"
          ? { data: [mainChat, regularChat] }
          : url.pathname === `/api/v1/chats/${workChat.id}`
            ? workChat
            : url.pathname === `/api/v1/chats/${regularChat.id}`
              ? regularChat
              : url.pathname.endsWith("/tasks")
                ? { after: 0, data: [], runs: [] }
                : { data: [] }
    return new Response(JSON.stringify(body), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    })
  })
})

afterEach(() => {
  vi.restoreAllMocks()
})

function open(current: string) {
  const router = createRouter({
    routeTree: createRootRoute({ component: () => <BotList current={current} /> }),
    history: createMemoryHistory({ initialEntries: [`/chats/${current}`] }),
  })
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })

  render(
    <QueryClientProvider client={queryClient}>
      <SidebarProvider defaultOpen>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )
}

// Scenario (issue #2250, review of PR #2252): a work chat can never be a Bot's main chat, so the Bot's menu hides
// "Set as main chat" when viewing a work chat while still offering it on a regular chat.
test("hides Set as main chat when viewing a work chat", async () => {
  open(workChat.id)
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Actions for Asked" }))
  expect(await screen.findByRole("menuitem", { name: "New chat" })).toBeInTheDocument()
  expect(screen.queryByRole("menuitem", { name: /Set as main chat/ })).not.toBeInTheDocument()
})

test("shows Set as main chat when viewing a regular chat", async () => {
  open(regularChat.id)
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Actions for Asked" }))
  expect(await screen.findByRole("menuitem", { name: /Set as main chat/ })).toBeInTheDocument()
})
