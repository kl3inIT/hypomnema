import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { GatewayModel, Provider } from "@/api/generated/types.gen"
import { SidebarProvider } from "@/components/ui/sidebar"

import { CombosScreen } from "./combos-screen"

beforeEach(() => {
  Element.prototype.scrollIntoView = vi.fn<() => void>()
  if (!("ResizeObserver" in globalThis)) {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    )
  }
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const at = "2026-12-19T00:00:00Z"

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const provider = (name: string, kind: Provider["kind"], models: string[]): Provider => ({
  name,
  kind,
  models,
  hidden_models: [],
  free: false,
  source: "",
  updated_at: at,
})

const providers = [
  provider("opencode-free", "opencode_free", ["deepseek-v4.1-flash-free"]),
  provider("opencode-go", "opencode_go", ["deepseek-v4.1-flash"]),
]

const model = (
  name: string,
  inTable: boolean,
  targets: [provider: string, upstream: string][],
): GatewayModel => ({
  name,
  in_table: inTable,
  targets: targets.map(([p, upstream_model]) => ({ provider: p, upstream_model })),
  hidden: false,
  updated_at: at,
  attributes: {
    context_window: { source: "unknown" },
    max_output: { source: "unknown" },
    input: { source: "unknown" },
    reasoning: { source: "unknown" },
    efforts: { source: "unknown" },
  },
})

const catalog = [
  model("opencode-free/deepseek-v4.1-flash-free", false, [
    ["opencode-free", "deepseek-v4.1-flash-free"],
  ]),
  model("opencode-go/deepseek-v4.1-flash", false, [["opencode-go", "deepseek-v4.1-flash"]]),
]

// unlisted are the combos another client made after the screen read its list: the server holds them.
function renderScreen(
  table: GatewayModel[],
  refuse?: string,
  unread = false,
  unlisted: string[] = [],
) {
  let current = [...catalog, ...table]
  const sent: { method: string; path: string; body?: unknown }[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")

    if (request.method === "GET" && path === "/gateway/models") {
      return unread
        ? json({ code: "internal", message: "catalog unavailable" }, 500)
        : json({ data: current })
    }
    if (request.method === "GET" && path === "/providers") return json({ data: providers })
    if (request.method === "POST" && path === "/gateway/models") {
      const body = (await request.clone().json()) as {
        name: string
        targets: GatewayModel["targets"]
      }
      sent.push({ method: "POST", path, body })
      if (refuse) return json({ code: "invalid", message: refuse }, 400)
      if (unlisted.includes(body.name) || current.some((m) => m.name === body.name)) {
        return json({ code: "conflict", message: `a model named ${body.name} exists` }, 409)
      }
      const made = model(
        body.name,
        true,
        body.targets.map((t) => [t.provider, t.upstream_model]),
      )
      current = [...current, made]
      return json(made, 201)
    }
    if (path.startsWith("/gateway/models/")) {
      const name = decodeURIComponent(path.slice("/gateway/models/".length))
      if (request.method === "PUT") {
        const body = (await request.clone().json()) as { targets: GatewayModel["targets"] }
        sent.push({ method: "PUT", path, body })
        if (refuse) return json({ code: "invalid", message: refuse }, 400)
        const saved = model(
          name,
          true,
          body.targets.map((t) => [t.provider, t.upstream_model]),
        )
        current = [...current.filter((m) => m.name !== name), saved]
        return json(saved)
      }
      if (request.method === "DELETE") {
        sent.push({ method: "DELETE", path })
        current = current.filter((m) => m.name !== name)
        return new Response(null, { status: 204 })
      }
    }
    throw new Error(`unexpected request: ${request.method} ${path}`)
  })

  const root = createRootRoute({ component: Outlet })
  const page = createRoute({
    getParentRoute: () => root,
    path: "/settings/combos",
    component: CombosScreen,
  })
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: ["/settings/combos"] }),
  })

  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <SidebarProvider>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )

  return { sent }
}

test("lists the table's combos with their targets in order, a target no longer offered marked", async () => {
  const user = userEvent.setup()
  renderScreen([
    model("muse-ember-1.1", true, [
      ["opencode-free", "deepseek-v4.1-flash-free"],
      ["opencode-go", "retired-model"],
    ]),
  ])

  const combo = await screen.findByTestId("combo")
  expect(combo).toHaveAttribute("data-combo", "muse-ember-1.1")
  expect(within(combo).getByText("2 targets")).toBeInTheDocument()
  expect(within(combo).getByTestId("combo-stale")).toHaveTextContent("1 not offered")
  const targets = within(combo).getAllByTestId("combo-target")
  expect(targets.map((t) => t.textContent)).toEqual([
    "1.opencode-free/deepseek-v4.1-flash-free",
    "2.opencode-go/retired-modelNot offered",
  ])
  // A subscription's own model is the catalog, not a combo.
  expect(screen.getAllByTestId("combo")).toHaveLength(1)

  await user.type(screen.getByLabelText("Filter combos"), "nothing-like-it")
  expect(screen.queryByTestId("combo")).not.toBeInTheDocument()
  expect(screen.getByText("No combo matches.")).toBeInTheDocument()
})

test("makes a combo with its targets reordered, then deletes it", async () => {
  const user = userEvent.setup()
  const { sent } = renderScreen([])

  await user.click(await screen.findByRole("button", { name: "New combo" }))
  await user.type(screen.getByLabelText("Name"), "deepseek-v4.1-flash")

  await user.click(screen.getByRole("button", { name: "Add target" }))
  await user.click(await screen.findByText("opencode-go/deepseek-v4.1-flash"))
  await user.click(screen.getByRole("button", { name: "Add target" }))
  // A target already in the combo is not offered again.
  expect(screen.queryByRole("option", { name: /opencode-go\/deepseek-v4.1-flash$/ })).toBeNull()
  await user.click(await screen.findByText("opencode-free/deepseek-v4.1-flash-free"))

  await user.click(
    screen.getByRole("button", { name: "Move opencode-free/deepseek-v4.1-flash-free up" }),
  )
  await user.click(screen.getByRole("button", { name: "Make combo" }))

  await waitFor(() =>
    expect(sent).toContainEqual({
      method: "POST",
      path: "/gateway/models",
      body: {
        name: "deepseek-v4.1-flash",
        targets: [
          { provider: "opencode-free", upstream_model: "deepseek-v4.1-flash-free" },
          { provider: "opencode-go", upstream_model: "deepseek-v4.1-flash" },
        ],
      },
    }),
  )

  await user.click(await screen.findByRole("button", { name: "Delete deepseek-v4.1-flash" }))
  await user.click(await screen.findByRole("button", { name: "Delete" }))
  await waitFor(() =>
    expect(sent).toContainEqual({ method: "DELETE", path: "/gateway/models/deepseek-v4.1-flash" }),
  )
  expect(await screen.findByText("No combos yet")).toBeInTheDocument()
})

test("edits a combo's order, its stale target marked in the sheet, its name kept", async () => {
  const user = userEvent.setup()
  const { sent } = renderScreen([
    model("muse-ember-1.1", true, [
      ["opencode-free", "deepseek-v4.1-flash-free"],
      ["opencode-go", "retired-model"],
    ]),
  ])

  await user.click(await screen.findByRole("button", { name: "Edit muse-ember-1.1" }))
  expect(screen.getByLabelText("Name")).toHaveAttribute("readonly")
  const rows = screen.getAllByTestId("combo-target-row")
  expect(within(rows[1]!).getByTestId("stale-target")).toHaveTextContent("Not offered")
  expect(within(rows[0]!).queryByTestId("stale-target")).toBeNull()

  await user.click(screen.getByRole("button", { name: "Remove opencode-go/retired-model" }))
  await user.click(screen.getByRole("button", { name: "Save" }))

  await waitFor(() =>
    expect(sent).toContainEqual({
      method: "PUT",
      path: "/gateway/models/muse-ember-1.1",
      body: {
        targets: [{ provider: "opencode-free", upstream_model: "deepseek-v4.1-flash-free" }],
      },
    }),
  )
})

test("says the server's refusal of a name, in its words", async () => {
  const user = userEvent.setup()
  renderScreen([], "a new model's name is letters, digits and . _ -, with no slash")

  await user.click(await screen.findByRole("button", { name: "New combo" }))
  await user.type(screen.getByLabelText("Name"), "team/fast")
  await user.click(screen.getByRole("button", { name: "Add target" }))
  await user.click(await screen.findByText("opencode-go/deepseek-v4.1-flash"))
  await user.click(screen.getByRole("button", { name: "Make combo" }))

  expect(
    await screen.findByText(/a new model's name is letters, digits and \. _ -, with no slash/),
  ).toBeInTheDocument()
})

// A name already listed is refused before anything is sent.
test("refuses a new combo with the name of one that exists, sending nothing", async () => {
  const user = userEvent.setup()
  const { sent } = renderScreen([
    model("muse-ember-1.1", true, [["opencode-free", "deepseek-v4.1-flash-free"]]),
  ])

  await user.click(await screen.findByRole("button", { name: "New combo" }))
  await user.type(screen.getByLabelText("Name"), " muse-ember-1.1 ")
  await user.click(screen.getByRole("button", { name: "Add target" }))
  await user.click(await screen.findByText("opencode-go/deepseek-v4.1-flash"))
  await user.click(screen.getByRole("button", { name: "Make combo" }))

  expect(await screen.findByText("A combo named muse-ember-1.1 exists. Edit it instead.")).toBe(
    screen.getByRole("alert"),
  )
  expect(sent).toEqual([])
})

// Scenario (issue #2923): another client made the name after this screen read its list.
test("says a name taken meanwhile, keeping what was typed", async () => {
  const user = userEvent.setup()
  const { sent } = renderScreen([], undefined, false, ["team-fast"])

  await user.click(await screen.findByRole("button", { name: "New combo" }))
  await user.type(screen.getByLabelText("Name"), "team-fast")
  await user.click(screen.getByRole("button", { name: "Add target" }))
  await user.click(await screen.findByText("opencode-go/deepseek-v4.1-flash"))
  await user.click(screen.getByRole("button", { name: "Make combo" }))

  expect(await screen.findByText(/a model named team-fast exists/)).toBeInTheDocument()
  expect(screen.getByLabelText("Name")).toHaveValue("team-fast")
  expect(screen.getAllByTestId("combo-target-row")).toHaveLength(1)
  expect(sent.map((r) => r.method)).toEqual(["POST"])
})

test("offers no new combo while the combos cannot be read", async () => {
  renderScreen([], undefined, true)

  expect(await screen.findByText(/catalog unavailable/)).toBeInTheDocument()
  expect(screen.queryByRole("button", { name: "New combo" })).not.toBeInTheDocument()
})
