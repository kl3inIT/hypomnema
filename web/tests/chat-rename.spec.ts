import { expect, test, type Page } from "@playwright/test"

import { openMenu } from "./menu.js"
import { shot } from "./shot.js"

// Renaming a chat (issue #2455), built, against a fake client API: a chat's menu has Rename, which opens a dialog with
// its title; the server's refusal is shown and keeps the dialog open, and a new title shows in the Bot's chat list.

const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString()

const chat = (id: string, title: string, updated: number, m: object = {}) => ({
  id,
  title,
  bot: "coordinator",
  working: false,
  coordinator: true,
  created_at: ago(updated + 600),
  updated_at: ago(updated),
  ...m,
})

const coordinator: Record<string, unknown> = {
  id: "coordinator",
  main: true,
  name: "coordinator",
  position: 0,
  instructions: "",
  memory: "",
  memory_limit: 2200,
  fallbacks: [],
  skills: [],
  skills_off: [],
  tools: [],
  tools_off: [],
  connections: { limited: false, names: [] },
  workers: { limited: false, names: [] },
  bots: { limited: true, names: [] },
  scopes: {},
  tool_display: "on",
  guaranteed_dispatches: 4,
  created_at: ago(86400),
  updated_at: ago(86400),
}

async function fakeServer(page: Page) {
  const chats = [
    chat("cht_1", "Add a /health page", 30),
    chat("cht_2", "Old release notes", 3 * 86400),
  ]
  const patched: unknown[] = []
  const bot = { ...coordinator, main_chat: "cht_1" }

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    const open = chats.find((c) => path === `/chats/${c.id}`)
    if (open && request.method() === "PATCH") {
      const body = request.postDataJSON() as { title: string }
      patched.push(body)
      if (body.title.toLowerCase().startsWith("lark:")) {
        return json(
          { code: "invalid", message: 'a chat title does not start with "Lark:" or "Routine "' },
          400,
        )
      }
      open.title = body.title
      return json(open)
    }
    if (open) return json(open)
    if (/^\/chats\/cht_\d\/stream$/.test(path)) {
      return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
    }

    switch (path) {
      case "/me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      case "/chats":
        return json({ data: chats })
      case "/bots":
        return json({ data: [bot] })
      case "/bots/coordinator":
        return json(bot)
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  return patched
}

const others = (page: Page) => page.getByRole("list", { name: "Other chats of coordinator" })

// Scenario: the owner opens the menu of a chat in the Bot's list, picks Rename and sees the dialog with the title. A
// title the server refuses is shown in its words and the dialog stays; a good one is sent trimmed, closes the dialog
// and shows in the list.
test("a chat's menu renames it", async ({ page }) => {
  const patched = await fakeServer(page)
  await page.goto("/bots/coordinator")

  await others(page).getByRole("button", { name: "Actions for Old release notes" }).click()
  await expect(page.getByRole("menuitem", { name: "Rename" })).toBeVisible()
  await shot(page, "chat-rename-menu")
  await page.getByRole("menuitem", { name: "Rename" }).click()

  const dialog = page.getByRole("dialog", { name: "Rename chat" })
  const title = dialog.getByRole("textbox", { name: "Title" })
  await expect(title).toHaveValue("Old release notes")
  await shot(page, "chat-rename-dialog")

  await title.fill("Lark: notes")
  await dialog.getByRole("button", { name: "Rename" }).click()
  await expect(dialog).toContainText('does not start with "Lark:"')
  await shot(page, "chat-rename-refused")

  await title.fill("  Release notes 2026  ")
  await dialog.getByRole("button", { name: "Rename" }).click()
  await expect(dialog).toHaveCount(0)
  await expect(others(page).getByRole("link")).toHaveText([/Release notes 2026/])
  expect(patched).toEqual([{ title: "Lark: notes" }, { title: "Release notes 2026" }])
  await shot(page, "chat-rename-done")
})

// Scenario: the Bot's row in the sidebar carries its main chat's menu, whose item reads Rename chat. A title over 80
// characters is told in the dialog and cannot be sent.
test("the Bot's menu renames its chat, and a title over 80 characters is refused", async ({
  page,
}) => {
  const patched = await fakeServer(page)
  await page.goto("/chats/cht_1")
  await openMenu(page)

  const bots = page.getByRole("navigation", { name: "Bots" })
  await bots.getByRole("link", { name: /coordinator/ }).hover()
  await bots.getByRole("button", { name: "Actions for coordinator" }).click()
  await expect(page.getByRole("menuitem", { name: "Rename chat" })).toBeVisible()
  await shot(page, "chat-rename-bot-menu")
  await page.getByRole("menuitem", { name: "Rename chat" }).click()

  const dialog = page.getByRole("dialog", { name: "Rename chat" })
  await dialog.getByRole("textbox", { name: "Title" }).fill("x".repeat(81))
  await expect(dialog).toContainText("A title is at most 80 characters.")
  await expect(dialog.getByRole("button", { name: "Rename" })).toBeDisabled()
  await shot(page, "chat-rename-too-long")
  expect(patched).toEqual([])
})
