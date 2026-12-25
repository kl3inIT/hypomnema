import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Issue #2929: the owner canceled a Task whose node had fallen silent, and the cancel ended by itself. The Task's panel
// says that the stop was not confirmed, on a computer and on a phone; so does the text of a lost worker say what ends it.

const now = "2026-12-23T09:00:00Z"
const summary =
  "Canceled, stop not confirmed: the node stayed silent, and its worker may still run (node_silence_cancel)."

const chat = {
  id: "cht_1",
  title: "health page",
  bot: "bot_builder",
  working: false,
  coordinator: true,
  created_at: now,
  updated_at: now,
}

const dispatch = {
  id: "dsp_2",
  task_id: "tsk_1",
  node_id: "nod_1",
  node_name: "node-a",
  status: "running",
  epoch: 1,
  runtime: "codex",
  model: "codex-subscription/gpt-6.2-sol",
  started_at: now,
  created_at: now,
  updated_at: now,
}

const task = {
  id: "tsk_1",
  run_id: "run_1",
  position: 1,
  profile: "implementer",
  kind: "broad",
  spec: "Add the /health handler and its test",
  status: "running",
  failure_count: 0,
  created_at: now,
  updated_at: now,
}

const run = {
  id: "run_1",
  objective: "Add a /health page to the control plane",
  status: "open",
  created_by: "pi",
  bot: chat.bot,
  chat_id: chat.id,
  created_at: now,
  updated_at: now,
}

async function open(page: Page, more: object, latest: object, search = "?task=tsk_1") {
  const shown = { ...task, ...more, latest_dispatch: { ...dispatch, ...latest } }
  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/v1", "")
    const json = (body: unknown) => route.fulfill({ json: body })

    if (path === "/me") return json({ id: "tok_1", name: "web", kind: "owner" })
    if (path === "/chats") return json({ data: [chat] })
    if (path === "/chats/cht_1") return json(chat)
    if (path === "/chats/cht_1/messages") {
      return json({ data: [], next_after: 0, has_more: false })
    }
    if (path === "/chats/cht_1/stream" || path === "/events/stream") {
      return route.fulfill({ contentType: "text/event-stream", body: ": hello\n\n" })
    }
    if (path === "/runs") return json({ data: [run] })
    if (path === "/runs/run_1") return json({ ...run, tasks: [shown] })
    if (path === "/tasks") return json({ data: [shown], runs: [run], after: 0 })
    if (path === "/dispatches/dsp_2/items") return json({ data: [], has_more: false })

    return json({ data: [] })
  })
  await page.goto(`/chats/cht_1${search}`)
}

test("a cancel that ended on a silent node says its stop was not confirmed", async ({ page }) => {
  await open(
    page,
    { status: "canceled", cancel_requested_at: now },
    { status: "canceled", settled_at: now, result: { summary, evidence: [] } },
  )
  const panel = page.getByRole("dialog")
  await expect(panel.getByText("Canceled, stop not confirmed", { exact: true })).toBeVisible()
  await expect(panel.getByText(summary)).toBeVisible()
  await shot(page, "canceled-stop-not-confirmed")
})

test("the row of a canceled Task says its stop was not confirmed", async ({ page }) => {
  await open(
    page,
    { status: "canceled", cancel_requested_at: now },
    { status: "canceled", settled_at: now, result: { summary, evidence: [] } },
    "",
  )
  const row = page.getByRole("main").getByRole("button", {
    name: `Open Task ${task.spec}: Canceled. Stop not confirmed`,
  })
  await expect(row).toBeVisible()
  await expect(row.getByText("Stop not confirmed", { exact: true })).toBeVisible()
  await shot(page, "canceled-row")
})

test("a lost worker's text says what ends its Dispatch", async ({ page }) => {
  await open(
    page,
    { status: "blocked", blocked_reason: "dispatch_unknown", cancel_requested_at: now },
    { status: "stop_unknown", worker_lost: true, worker_lost_processes: 3 },
  )
  const panel = page.getByRole("dialog")
  await expect(
    panel.getByText(/once its node has been silent for 17 minutes or reconnects without it/),
  ).toBeVisible()
  await shot(page, "worker-lost")
})
