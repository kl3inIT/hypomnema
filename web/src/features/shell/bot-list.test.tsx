import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { Question, TaskBoard } from "@/api/generated/types.gen"
import { SidebarProvider } from "@/components/ui/sidebar"
import { board, question, run, task } from "@/features/work/fixtures"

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

// The work of the Bots' Runs, as GET /tasks and GET /questions return it; none unless a test sets it.
let work: { board: TaskBoard; questions: Question[] } = {
  board: { after: 0, data: [], runs: [] },
  questions: [],
}

beforeEach(() => {
  work = { board: { after: 0, data: [], runs: [] }, questions: [] }
  window.localStorage.clear()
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
                ? work.board
                : url.pathname.endsWith("/questions")
                  ? { data: work.questions }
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

function open(current: string, search = "") {
  const router = createRouter({
    routeTree: createRootRoute({ component: () => <BotList current={current} /> }),
    history: createMemoryHistory({ initialEntries: [`/chats/${current}${search}`] }),
  })
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })

  return render(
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

// Scenario (issue #2674): the owner follows what a Bot's workers do from the sidebar. The Bot's row counts its
// workers that need him and that run, folded at first; its counts unfold them, the one asking him first, a running
// one saying what it does now and no time, a finished one last; a row opens its Run's chat with the Task's panel,
// and the fold is kept in this browser.
test("a Bot's row unfolds to its workers and what each does", async () => {
  const coding = run("run_a", { bot: "asked", chat_id: mainChat.id, objective: "Login" })
  const asking = task("tsk_ask", coding.id, { spec: "Pick the chart library", status: "running" })
  work = {
    board: board(
      [
        task("tsk_run", coding.id, {
          spec: "Fix the login bug",
          status: "running",
          latest_dispatch: {
            id: "dsp_run",
            task_id: "tsk_run",
            node_id: "nod_1",
            status: "running",
            epoch: 1,
            created_at: "2026-12-12T10:00:00Z",
            updated_at: "2026-12-12T10:03:00Z",
            started_at: "2026-12-12T10:00:00Z",
            activity: "Bash: go test ./auth/...",
          },
        }),
        asking,
        task("tsk_done", coding.id, { spec: "Remove old branches", status: "succeeded" }),
      ],
      [coding],
    ),
    questions: [question("qst_1", asking)],
  }
  open(regularChat.id)
  const user = userEvent.setup()

  const fold = await screen.findByRole("button", {
    name: "Show the 3 workers of Asked: 1 needs you, 1 running",
  })
  expect(fold).toHaveAttribute("aria-expanded", "false")
  expect(screen.queryByRole("list", { name: "Workers of Asked" })).toBeNull()

  await user.click(fold)
  const list = screen.getByRole("list", { name: "Workers of Asked" })
  const rows = within(list).getAllByRole("link")
  expect(rows.map((r) => r.getAttribute("aria-label"))).toEqual([
    "Open Task Pick the chart library: Waiting for you",
    "Open Task Fix the login bug: Working. Bash: go test ./auth/...",
    "Open Task Remove old branches: Done",
  ])
  expect(rows[0]).toHaveTextContent("Waiting for you")
  expect(rows[1]).toHaveTextContent("Bash: go test ./auth/...")
  expect(rows[1]).not.toHaveTextContent(/\d+m/)
  expect(rows[1]).toHaveAttribute("href", "/chats/cht_main?task=tsk_run")
  expect(
    JSON.parse(window.localStorage.getItem("hypomnema.sidebar.open-bot-workers") ?? "[]"),
  ).toEqual(["asked"])

  await user.click(screen.getByRole("button", { name: /^Hide the 3 workers of Asked/ }))
  expect(screen.queryByRole("list", { name: "Workers of Asked" })).toBeNull()
})

// Scenario (issue #2674): a Bot with no work in flight or done of late has no fold and no list.
test("a Bot with no workers has no fold", async () => {
  open(regularChat.id)

  expect(await screen.findByRole("link", { name: /^Asked/ })).toBeInTheDocument()
  expect(screen.queryByRole("button", { name: /workers of Asked/ })).toBeNull()
})

// Scenario (issue #2783): a Bot's workers start folded. Opening a Task shows its Bot's workers while it is open, but
// does not keep them unfolded: the next visit is folded again, until the owner presses the count.
test("opening a Task does not leave the Bot's workers unfolded on a later visit", async () => {
  const coding = run("run_a", { bot: "asked", chat_id: mainChat.id, objective: "Login" })
  work = {
    board: board(
      [task("tsk_run", coding.id, { spec: "Fix the login bug", status: "running" })],
      [coding],
    ),
    questions: [],
  }
  const first = open(regularChat.id, "?task=tsk_run")

  expect(await screen.findByRole("list", { name: "Workers of Asked" })).toBeInTheDocument()
  expect(window.localStorage.getItem("hypomnema.sidebar.open-bot-workers")).toBeNull()
  first.unmount()

  open(regularChat.id)
  const fold = await screen.findByRole("button", { name: /^Show the worker of Asked/ })
  expect(fold).toHaveAttribute("aria-expanded", "false")
  expect(screen.queryByRole("list", { name: "Workers of Asked" })).toBeNull()
})
