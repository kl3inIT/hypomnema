import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Issue #2895: a Task names its model, the provider refuses it, and the Task goes on down its role's chain. Its panel
// says which model it left, why in the provider's words, and which one it runs on, on a computer and on a phone.

const now = "2026-12-23T09:00:00Z"
const reason = "This OpenCode Go model is hosted outside Europe and the United States."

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
  chain_entry: 2,
  handoff: true,
  left_model: "opencode-go/glm-5.3-flash",
  left_reason: reason,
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
  model: "opencode-go/glm-5.3-flash",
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

async function open(page: Page, latest: object) {
  const shown = { ...task, latest_dispatch: latest }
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
  await page.goto("/chats/cht_1?task=tsk_1")
}

test("a Task that left the model it names says which, why and what runs it now", async ({
  page,
}) => {
  await open(page, dispatch)
  const panel = page.getByRole("dialog")
  await expect(panel.getByRole("heading", { name: "Moved to another model" })).toBeVisible()
  await expect(panel.getByText(`Left opencode-go/glm-5.3-flash: ${reason}`)).toBeVisible()
  await expect(panel.getByText("Runs on codex-subscription/gpt-6.2-sol")).toBeVisible()
  await shot(page, "left-model")
})

test("a Task on the model it names says nothing of a move", async ({ page }) => {
  await open(page, {
    ...dispatch,
    model: task.model,
    left_model: undefined,
    left_reason: undefined,
  })
  const panel = page.getByRole("dialog")
  await expect(panel.getByRole("heading", { name: task.spec })).toBeVisible()
  await expect(panel.getByRole("heading", { name: "Moved to another model" })).toHaveCount(0)
})
