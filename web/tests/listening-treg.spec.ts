import { readFileSync } from "node:fs"

import { expect, test, type Page } from "@playwright/test"

import type { Listening, ListeningKey, ListeningSource } from "../src/api/generated/types.gen.js"
import { shot } from "./shot.js"

// The five sources read through treg.to's free calls (issue #3058), built, against a fake client API, on a phone and a
// desktop: one key for all of them, and before a source is switched on, where its search words go. Every value here is
// made up. UI_THEME picks the pictures' theme.

test.beforeEach(async ({ page }) => {
  const theme = process.env.UI_THEME
  if (theme) await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
})

const catalog = JSON.parse(
  readFileSync(new URL("../src/features/listening/sources.json", import.meta.url), "utf8"),
) as { name: string; label: string; adds: string; backends: string[] }[]

const names = ["x", "tiktok", "threads", "linkedin", "instagram"]
const signed = ["x", "tiktok", "linkedin"]

// The key's words, as the server sends them (listening/tregsource.go, tregKey).
const adds =
  "Posts of X, TikTok, Threads, LinkedIn and Instagram without an account of yours, through treg.to's free calls " +
  "only, never a paid one: at most 50 an hour and 200 a day. The search words go to treg.to and its providers. One " +
  "key serves the five sources."

function world(present: boolean): Listening {
  const key: ListeningKey = {
    secret: "treg-api-key",
    present,
    get_url: "https://treg.to",
    adds,
  }
  const sources = names.map((name): ListeningSource => {
    const source = catalog.find((s) => s.name === name)
    if (!source) throw new Error(`${name} is missing from the source catalog`)

    return {
      name,
      label: source.label,
      adds: source.adds,
      on: false,
      group: "could_be_on",
      regressed: false,
      signed: signed.includes(name)
        ? { consent: `Reading ${source.label} as your account may get it limited.` }
        : undefined,
      backends: source.backends.map((backend) => ({
        name: backend,
        opt_in: false,
        state: "ready" as const,
        key: backend === "treg" ? { ...key } : undefined,
      })),
    }
  })

  return { counts: { working: 0, unverified: 0, broken: 0, could_be_on: sources.length }, sources }
}

async function fakeServer(page: Page, present: boolean) {
  const listening = world(present)
  const calls: string[] = []

  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown) =>
      route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

    if (request.method() === "PUT") {
      calls.push(call)

      if (path.endsWith("/backends/treg/key")) {
        for (const s of listening.sources)
          for (const b of s.backends) if (b.key) b.key.present = true
      } else {
        const source = listening.sources.find((s) => path.endsWith(`/sources/${s.name}`))!
        source.on = (request.postDataJSON() as { on: boolean }).on
        source.group = source.on ? "unverified" : "could_be_on"
      }

      listening.counts.unverified = listening.sources.filter((s) => s.on).length
      listening.counts.could_be_on = listening.sources.length - listening.counts.unverified

      return json(listening)
    }

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /gateway/listening":
        return json(listening)
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  return { calls }
}

const card = (page: Page, label: string) => page.getByRole("article", { name: label, exact: true })
const fits = (page: Page) =>
  page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")

// Scenario: the owner adds the key on one card and every one of the five has it; none is switched on by it.
test("one treg key serves the five sources", async ({ page }) => {
  const { calls } = await fakeServer(page, false)
  await page.goto("/settings/social-listening")

  const x = card(page, "X")
  await expect(x).toContainText("treg.to's free calls, with your key")
  await expect(x).toContainText("No key yet")
  // Without a key X is still turned on only through its account's consent.
  await x.getByRole("button", { name: "Turn on", exact: true }).click()
  await expect(page.getByRole("dialog", { name: "Read X as your account?" })).toBeVisible()
  await page.getByRole("button", { name: "Not now" }).click()

  await x.getByRole("button", { name: "Add X's API key" }).click()
  const dialog = page.getByRole("dialog", { name: "treg.to's free calls, with your key" })
  await expect(dialog).toContainText("The search words go to treg.to and its providers")
  await expect(dialog).toContainText("X, TikTok, Threads, LinkedIn and Instagram")
  await shot(page, "listening-treg-key")
  await dialog.getByLabel("API key").fill("made-up-key")
  await dialog.getByRole("button", { name: "Save key" }).click()
  await expect(dialog).toHaveCount(0)

  for (const name of names) {
    const label = catalog.find((s) => s.name === name)!.label
    await expect(card(page, label)).toContainText("Key kept in the vault as treg-api-key")
    await expect(card(page, label)).toContainText("Could be on")
  }

  expect(calls).toEqual(["PUT /gateway/listening/sources/x/backends/treg/key"])
  expect(await fits(page)).toBe(true)
  await shot(page, "listening-treg-off")
})

// Scenario: with the key kept, turning a source on says first where its search words go, and that its account stays
// unread; Cancel leaves it off.
test("a source read through treg says where the words go before it is on", async ({ page }) => {
  const { calls } = await fakeServer(page, true)
  await page.goto("/settings/social-listening")

  const x = card(page, "X")
  await x.getByRole("button", { name: "Turn on", exact: true }).click()
  const dialog = page.getByRole("alertdialog", { name: "Turn X on, read through treg.to?" })
  await expect(dialog).toContainText("search words go to treg.to and its providers")
  await expect(dialog).toContainText("account is not read")
  await shot(page, "listening-treg-turn-on")
  await dialog.getByRole("button", { name: "Cancel" }).click()
  await expect(x).toContainText("Could be on")
  expect(calls).toEqual([])

  await x.getByRole("button", { name: "Turn on", exact: true }).click()
  await dialog.getByRole("button", { name: "Turn on" }).click()
  await expect(dialog).toHaveCount(0)
  await expect(x.getByRole("switch")).toBeChecked()
  await expect(x).toContainText("Its account is not read")
  await expect(x.getByRole("button", { name: "Read the risks and agree" })).toBeVisible()
  await shot(page, "listening-treg-on")

  // Off again is the switch, at once.
  await x.getByRole("switch").click()
  await expect(x).toContainText("Could be on")
  expect(calls).toEqual(["PUT /gateway/listening/sources/x", "PUT /gateway/listening/sources/x"])
})

// Scenario: the table's switch says the same, for a source without an account.
test("the table's switch says it too", async ({ page }) => {
  const { calls } = await fakeServer(page, true)
  await page.goto("/settings/social-listening")
  await page.getByRole("button", { name: "table" }).click()

  const row = page.getByRole("row", { name: "Threads", exact: true })
  await row.getByRole("button", { name: "Turn on", exact: true }).click()
  const dialog = page.getByRole("alertdialog", { name: "Turn Threads on, read through treg.to?" })
  await expect(dialog).toContainText("search words go to treg.to and its providers")
  await expect(dialog).not.toContainText("account is not read")
  await dialog.getByRole("button", { name: "Turn on" }).click()
  await expect(row.getByRole("switch")).toBeChecked()
  expect(calls).toEqual(["PUT /gateway/listening/sources/threads"])
})
