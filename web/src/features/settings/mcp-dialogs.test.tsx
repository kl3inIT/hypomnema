import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"

import type { Integration, IntegrationConnection } from "@/api/generated/types.gen"
import { Button } from "@/components/ui/button"

import { McpServerDialog } from "./mcp-server-dialog"
import { McpSignInDialog } from "./mcp-sign-in-dialog"

afterEach(() => vi.restoreAllMocks())

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

const mcpConnection: IntegrationConnection = {
  integration: "mcp",
  label: "docs",
  account: "",
  services: [],
  address: "https://tools.example/mcp",
  sign_in_required: true,
  chats: false,
  cannot: [],
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
  mcp: {
    state: "needs_sign_in",
    workers: false,
    auth: "oauth",
    headers: [],
    tools: [],
    tools_include: ["search", "read"],
    tools_exclude: ["delete"],
    connect_timeout_seconds: 15,
    call_timeout_seconds: 60,
  },
}

const mcpService: Integration = {
  id: "mcp",
  name: "MCP servers",
  kind: "mcp",
  services: [],
  connections: [mcpConnection],
}

function renderWithQuery(ui: React.ReactElement) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })

  return render(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>)
}

// Regression (issue #1833): editing only one MCP tool filter sends the changed filter and omits the untouched one.
test("saving one changed MCP tool filter omits the untouched filter from the request", async () => {
  const user = userEvent.setup()
  const bodies: Record<string, unknown>[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const url =
      typeof input === "string" ? input : input instanceof Request ? input.url : String(input)
    const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase()
    if (method === "PUT" && url.endsWith("/integrations/mcp/connections/docs")) {
      const raw =
        typeof init?.body === "string"
          ? init.body
          : input instanceof Request
            ? await input.clone().text()
            : "{}"
      bodies.push(JSON.parse(raw) as Record<string, unknown>)
      return json(mcpConnection)
    }
    return json({})
  })

  renderWithQuery(
    <McpServerDialog
      service={mcpService}
      connection={mcpConnection}
      trigger={<Button type="button">Edit docs</Button>}
    />,
  )

  await user.click(screen.getByRole("button", { name: "Edit docs" }))
  const includeInput = await screen.findByLabelText("Include tools")
  await user.clear(includeInput)
  await user.type(includeInput, "search")
  await user.click(screen.getByRole("button", { name: "Save changes" }))

  await waitFor(() => expect(bodies).toHaveLength(1))
  const [body] = bodies
  expect(body).toMatchObject({ tools_include: ["search"] })
  expect(body && "tools_exclude" in body).toBe(false)
})

// Regression (issue #1833): users who open the MCP authorization link via copy/paste or middle-click can still
// complete sign-in without left-clicking the link.
test("MCP sign-in dialog can complete via the footer button or middle-click", async () => {
  const user = userEvent.setup()
  const completed: string[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const url =
      typeof input === "string" ? input : input instanceof Request ? input.url : String(input)
    const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase()
    if (method === "POST" && url.endsWith("/integrations/mcp/sign-ins")) {
      return json({
        id: "si_1",
        url: "https://auth.example/authorize?state=abc",
        expires_in_seconds: 300,
      })
    }
    if (method === "POST" && url.endsWith("/integrations/mcp/sign-ins/si_1")) {
      completed.push(url)
      return json({ ok: true })
    }
    return json({})
  })

  renderWithQuery(<McpSignInDialog service={mcpService} connection={mcpConnection} />)

  // Complete via explicit footer button (copy/paste or right-click flow).
  await user.click(screen.getByRole("button", { name: "Sign in" }))
  await user.click(await screen.findByRole("button", { name: "Continue" }))
  expect(await screen.findByRole("link", { name: "Open sign-in page" })).toHaveAttribute(
    "href",
    "https://auth.example/authorize?state=abc",
  )

  await user.click(screen.getByRole("button", { name: "Complete sign-in" }))
  await waitFor(() => expect(completed).toHaveLength(1))
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())

  // Complete via middle-click (auxclick button 1) on the authorization link.
  await user.click(screen.getByRole("button", { name: "Sign in" }))
  await user.click(await screen.findByRole("button", { name: "Continue" }))
  const link = await screen.findByRole("link", { name: "Open sign-in page" })
  fireEvent(link, new MouseEvent("auxclick", { bubbles: true, button: 1 }))

  await waitFor(() => expect(completed).toHaveLength(2))
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
})
