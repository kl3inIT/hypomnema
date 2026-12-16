import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Issue #2782: a Run with one failed Task and one still running reads "Working · 1 failed" in the chat's docked strip,
// on a computer and on a phone, against a fake client API: the failure stays visible, the work going on is not hidden.

const now = "2026-12-16T03:00:00Z"

const chat = {
  id: "cht_1",
  title: "dashboards",
  bot: "bot_builder",
  working: false,
  coordinator: true,
  created_at: "2026-12-16T01:00:00Z",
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

const task = (id: string, position: number, spec: string, status: string, more: object = {}) => ({
  id,
  run_id: "run_1",
  position,
  profile: "implementer",
  kind: "narrow",
  runtime: "claude",
  spec,
  status,
  failure_count: 0,
  created_at: "2026-12-16T02:00:00Z",
  updated_at: now,
  ...more,
})

const failed = task("tsk_1", 1, "Add the weekly revenue mart", "failed", {
  failure_count: 3,
  finished_at: "2026-12-16T02:30:00Z",
})

const running = task("tsk_2", 2, "Add the churn dashboard", "running", {
  latest_dispatch: {
    id: "dsp_2",
    task_id: "tsk_2",
    node_id: "nod_1",
    node_name: "node-a",
    status: "running",
    epoch: 1,
    runtime: "claude",
    model: "claude-subscription/claude-sonnet-5-5",
    started_at: "2026-12-16T02:40:00Z",
    activity: "Bash: dbt build --select churn",
    created_at: "2026-12-16T02:40:00Z",
    updated_at: now,
  },
})

const run = {
  id: "run_1",
  objective: "Add the revenue and churn dashboards",
  status: "open",
  created_by: "pi",
  bot: bot.id,
  chat_id: chat.id,
  created_at: "2026-12-16T02:00:00Z",
  updated_at: now,
}

async function fakeServer(page: Page) {
  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/me") return json({ id: "tok_1", name: "web", kind: "owner" })
    if (path === "/bots") return json({ data: [bot] })
    if (path === "/chats") return json({ data: [chat] })
    if (path === "/chats/cht_1") return json(chat)
    if (path === "/chats/cht_1/messages") return json({ data: [], next_after: 0, has_more: false })
    if (path === "/chats/cht_1/stream" || path === "/events/stream") {
      return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
    }
    if (path === "/runs") return json({ data: [run] })
    if (path === "/runs/run_1") return json({ ...run, tasks: [failed, running] })
    if (path === "/tasks") return json({ data: [failed, running], runs: [run], after: 0 })

    return json({ data: [] })
  })
}

test("a Run with a failed Task and one still working reads Working with the failure", async ({
  page,
}) => {
  await fakeServer(page)
  await page.goto("/chats/cht_1")

  await expect(page.getByText("Working · 1 failed")).toBeVisible()
  await expect(page.getByText("Failed", { exact: true })).toBeVisible()
  await shot(page, "run-failed-working")
})
