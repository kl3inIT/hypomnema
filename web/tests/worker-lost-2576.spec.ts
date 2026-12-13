import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Issue #2576, item 6: a Dispatch whose shim died while 9,324 processes of its cgroup scope remain and whose stop is
// not proven. Its Task shows "Worker lost, stop not proven" with the live count and the exact verified-scope kill, in
// the chat's docked Run row, the Task panel and the Team page, on a computer and on a phone, against a fake client API. Nothing
// ends such a Dispatch, so neither screen shows Working or Failed for it.

const now = "2026-12-11T09:00:00Z"

const chat = {
  id: "cht_1",
  title: "health page",
  bot: "bot_builder",
  working: false,
  coordinator: true,
  created_at: "2026-12-11T08:00:00Z",
  updated_at: "2026-12-11T08:00:00Z",
}

const dispatch = {
  id: "dsp_1",
  task_id: "tsk_1",
  node_id: "nod_1",
  node_name: "aioffice-app",
  status: "running",
  epoch: 2,
  runtime: "claude",
  model: "gpt-sol",
  started_at: "2026-12-11T08:40:00Z",
  activity: "Bash: go test ./internal/node/...",
  worker_lost: true,
  worker_lost_processes: 9324,
  created_at: "2026-12-11T08:40:00Z",
  updated_at: now,
}

const task = {
  id: "tsk_1",
  run_id: "run_1",
  position: 1,
  profile: "implementer",
  kind: "narrow",
  runtime: "claude",
  spec: "Add the /health handler and its test",
  status: "running",
  failure_count: 0,
  latest_dispatch: dispatch,
  created_at: "2026-12-11T08:30:00Z",
  updated_at: now,
}

const bot = {
  id: "bot_builder",
  main: true,
  name: "builder",
  main_chat: chat.id,
  instructions: "",
  memory: "",
  memory_limit: 2200,
  skills: [],
  skills_off: [],
  tools: [],
  tools_off: [],
  connections: { limited: false, names: [] },
  workers: { limited: false, names: [] },
  bots: { limited: true, names: [] },
  scopes: {},
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
}

const node = {
  id: "nod_1",
  name: "aioffice-app",
  status: "active",
  max_dispatches: 2,
  reserved: { cpu_millis: 0, memory_bytes: 0 },
  allocatable: { cpu_millis: 0, memory_bytes: 0 },
  requested: { cpu_millis: 0, memory_bytes: 0 },
  runtimes: [],
  connected: true,
  active: 1,
  created_at: "2026-12-01T00:00:00Z",
  last_seen_at: now,
}

const run = {
  id: "run_1",
  objective: "Add a /health page to the control plane",
  status: "open",
  created_by: "pi",
  bot: bot.id,
  chat_id: chat.id,
  created_at: "2026-12-11T08:00:00Z",
  updated_at: now,
}

// nodeName replaces the fixture's machine name, so a new screenshot shows a placeholder.
async function fakeServer(page: Page, others: object[] = [], nodeName = node.name) {
  const lost = { ...task, latest_dispatch: { ...dispatch, node_name: nodeName } }
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/me") return json({ id: "tok_1", name: "web", kind: "owner" })
    if (path === "/bots") return json({ data: [bot] })
    if (path === "/chats") return json({ data: [chat] })
    if (path === "/nodes") return json({ data: [{ ...node, name: nodeName }] })
    if (path === "/chats/cht_1") return json(chat)
    if (path === "/chats/cht_1/messages") {
      return json({ data: [], next_after: 0, has_more: false })
    }
    if (path === "/chats/cht_1/stream" || path === "/events/stream") {
      return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
    }
    if (path === "/runs") return json({ data: [run] })
    if (path === "/runs/run_1") return json({ ...run, tasks: [lost, ...others] })
    if (path === "/tasks") return json({ data: [lost, ...others], runs: [run], after: 0 })
    if (path === "/dispatches/dsp_1/items") return json({ data: [], has_more: false })

    return json({ data: [] })
  })
}

async function open(page: Page) {
  await fakeServer(page)
  await page.goto("/chats/cht_1")
}

for (const state of ["row", "panel"] as const) {
  test(`a lost worker shows its state and the verified-scope kill in the ${state}`, async ({
    page,
  }) => {
    await open(page)
    if (state === "panel") {
      await page.goto("/chats/cht_1?task=tsk_1")
      const panel = page.getByRole("dialog")
      await expect(
        panel.getByRole("heading", { name: "Worker lost, stop not proven" }),
      ).toBeVisible()
      await expect(panel.getByText(/9324 processes are still alive/)).toBeVisible()
      await expect(panel.getByText("hypomnema-node cleanup kill-scope --yes dsp_1")).toBeVisible()
      await expect(
        panel.locator("span", { hasText: /^Worker lost, stop not proven$/ }),
      ).toBeVisible()
    } else {
      await expect(page.getByText("Worker lost", { exact: true })).toBeVisible()
      await expect(page.getByText("Stop not proven · 9324 processes alive")).toBeVisible()
    }
    await shot(page, `worker-lost-${state}`)
  })
}

// The Team page (review of PR #2607): the lost worker's machine says so with the live count, its Bot waits for the
// owner, and neither says Working or Running.
test("a lost worker shows its state on the Team page", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/team")
  await expect(
    page.getByTestId("team-work").filter({ hasText: "Worker lost · 9324 processes alive" }),
  ).toBeVisible()
  await expect(page.getByText("A worker is lost, its stop not proven")).toBeVisible()
  await expect(page.getByTestId("team-work").getByText("Running")).toHaveCount(0)
  await shot(page, "worker-lost-team")
})

// Issue #2621: the Bot of a lost worker that has other Tasks waiting on the owner still counts them.
test("a lost worker's Bot keeps the count of its other Tasks that need the owner", async ({
  page,
}) => {
  const blocked = (id: string, position: number) => ({
    ...task,
    id,
    position,
    spec: `Gated step ${position}`,
    status: "blocked",
    blocked_reason: "gate",
    latest_dispatch: undefined,
  })
  await fakeServer(page, [blocked("tsk_2", 2), blocked("tsk_3", 3)], "node-a")
  await page.goto("/team")
  await expect(page.getByText("3 Tasks need you; 1 worker lost")).toBeVisible()
  await shot(page, "worker-lost-team-others")
})
