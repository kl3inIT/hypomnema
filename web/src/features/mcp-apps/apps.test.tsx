import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { McpAppEntry, McpAppOpened } from "@/api/generated/types.gen"
import { SidebarProvider } from "@/components/ui/sidebar"

import { AppEntries } from "./app-entries"
import { AppScreen } from "./app-screen"

// The menu's pages of MCP servers and the page's own states (issue #3081). The page itself, in its frame, is
// tests/plugins.spec.ts's.

let entries: McpAppEntry[]
let kept: McpAppOpened
let answer: McpAppOpened
let opens: unknown[]

beforeEach(() => {
  entries = [{ server: "acme", tool: "open_board", title: "Settings" }]
  kept = {}
  answer = { error: "mcp:acme did not answer." }
  opens = []
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const request = new Request(input, init)
    const { pathname } = new URL(request.url)
    let body: unknown = { data: [] }
    if (pathname.endsWith("/mcp-app-entries")) body = { data: entries }
    if (pathname.endsWith("/mcp-app-views")) {
      if (request.method === "POST") opens.push(await request.json())
      body = request.method === "POST" ? answer : kept
    }

    return Response.json(body)
  })
})

afterEach(() => vi.restoreAllMocks())

function start(path: string) {
  const root = createRootRoute({
    component: () => (
      <SidebarProvider>
        <AppEntries />
        <Outlet />
      </SidebarProvider>
    ),
  })
  const home = createRoute({ getParentRoute: () => root, path: "/", component: () => "home" })
  const app = createRoute({
    getParentRoute: () => root,
    path: "/apps/$server/$tool",
    component: function App() {
      return <AppScreen {...app.useParams()} />
    },
  })
  const router = createRouter({
    routeTree: root.addChildren([home, app]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

// Scenario: a server names its page "Settings". It stands under its own heading with the owner's label for the server.
test("an entry stands apart from the app's own places, under its server's label", async () => {
  start("/")
  const group = await screen.findByRole("navigation", { name: "Apps from MCP servers" })
  expect(group).toContainElement(screen.getByRole("link", { name: /^Settings ?acme$/ }))
})

test("the menu shows no group when no server offers a page", async () => {
  entries = []
  start("/")
  await screen.findByText("home")
  await waitFor(() => expect(fetch).toHaveBeenCalled())
  expect(screen.queryByRole("navigation", { name: "Apps from MCP servers" })).toBeNull()
})

test("a press opens the entry once and says why it did not open", async () => {
  start("/")
  await userEvent.click(await screen.findByRole("link", { name: /^Settings ?acme$/ }))
  expect(await screen.findByRole("alert")).toHaveTextContent("mcp:acme did not answer.")
  expect(opens).toEqual([{ server: "acme", tool: "open_board" }])
})

test("a press for a new tab opens nothing here", async () => {
  start("/")
  fireEvent.click(await screen.findByRole("link", { name: /^Settings ?acme$/ }), { ctrlKey: true })
  expect(opens).toEqual([])
})

// Scenario: a link from elsewhere, or a reload with nothing kept, reaches the page. Only the owner's press calls.
test("the page's address alone opens nothing", async () => {
  start("/apps/acme/open_board")
  expect(await screen.findByText(/is not open/)).toBeVisible()
  expect(screen.getByText("Opening it calls open_board on mcp:acme.")).toBeVisible()
  expect(opens).toEqual([])

  answer = { waiting: true, error: "It waits for your approval." }
  await userEvent.click(screen.getByRole("button", { name: "Open" }))
  expect(await screen.findByText(/waits for your approval$/)).toBeVisible()
  expect(opens).toHaveLength(1)
})
