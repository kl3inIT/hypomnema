import { expect, test, type Page } from "@playwright/test"

import { shot } from "../../../../tests/shot.js"
import {
  controlNote,
  fakeServer,
  fillsItsBox,
  painted,
  pasteHint,
  picture,
  settled,
} from "../../../../tests/sign-in-tab.js"
import type { Listening } from "../../../api/generated/types.gen.js"

// A signed-in listening source's sign-in dialog, which shows the owner's tab of the shared browser (issue #1536),
// built, against a fake client API and a fake view WebSocket (tests/sign-in-tab.ts).

const focused = (page: Page) =>
  page.evaluate<string | null>("document.activeElement?.getAttribute('aria-label') ?? null")
// fakeListening adds the listening page's answers to the fake server. X's first check is not done.
async function fakeListening(page: Page, options: { refuse?: boolean } = {}) {
  let checks = 0
  const listening: Listening = {
    counts: { working: 0, unverified: 1, broken: 0, could_be_on: 0 },
    sources: [
      {
        name: "x",
        label: "X",
        adds: "Posts on X with their author, date and likes, reposts and replies, searched as your account.",
        on: true,
        group: "unverified",
        regressed: false,
        signed: {
          consent: "Made-up consent words.",
          consented_at: "2026-11-29T10:00:00Z",
          sign_in_url: "https://x.com/i/flow/login",
        },
        backends: [
          { name: "graphql", opt_in: false, state: "ready" },
          { name: "site_search", opt_in: false, state: "ready" },
        ],
      },
    ],
  }

  const server = await fakeServer(page, {
    ...options,
    answer: (call) => {
      switch (call) {
        case "GET /gateway/listening":
          return { body: listening }
        case "POST /gateway/listening/sources/x/sign-in":
          return { status: 204 }
        case "POST /gateway/listening/sources/x/sign-in/check":
          checks++
          if (checks < 2)
            return {
              body: {
                done: false,
                waiting: "Sign in to X in the browser; waiting for its session.",
              },
            }
          listening.sources[0]!.signed!.account = {
            label: "secondary",
            state: "signed_in",
            cause: "",
            signed_in_at: new Date().toISOString(),
          }

          return { body: { done: true } }
      }
    },
  })

  return { ...server, listeningChecks: () => checks }
}

async function openListening(page: Page) {
  await page.goto("/settings/social-listening")
  await page
    .getByRole("article", { name: "X", exact: true })
    .getByRole("button", { name: "Sign in", exact: true })
    .click()
  const dialog = page.getByRole("dialog", { name: "Sign X's account in" })
  await dialog.getByLabel("Name").fill("secondary")

  return dialog
}

// Scenario: the owner signs X's account in. Nothing is watched or taken before he opens X; then the dialog takes
// almost the whole window, the tab takes the box's own size, so the page shows at its real size, and control is
// taken once, with the paste key named beside the line. His keys reach the page, Escape included, and the dialog's
// focus trap keeps none of them; Shift+Escape gives the keyboard back to the dialog. "I've signed in" runs one check
// while he keeps control; one not done keeps the dialog open with the reason, and the next closes it, which gives
// control back.
test("a sign-in shows the owner's tab at its own size and takes control once", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"])
  const server = await fakeListening(page)
  const dialog = await openListening(page)
  await expect(dialog).toContainText(
    "Sign in with the secondary account, then press I've signed in.",
  )
  expect(server.tickets).toHaveLength(0)
  expect(server.of("takeControl")).toHaveLength(0)

  await dialog.getByRole("button", { name: "Open X" }).click()
  await painted(page)
  await expect(dialog).toContainText(pasteHint)
  expect(server.of("takeControl")).toHaveLength(1)

  // Almost the whole window: a small margin on a desktop, none on a phone. Only the browser scrolls.
  const own = await settled(page, server)
  const window = page.viewportSize()!
  const margin = window.width < 640 ? 0 : 16
  const rect = (await dialog.boundingBox())!
  expect(rect.x).toBeLessThanOrEqual(margin + 1)
  expect(rect.y).toBeLessThanOrEqual(margin + 1)
  expect(rect.width).toBeGreaterThanOrEqual(window.width - 2 * margin - 1)
  expect(rect.height).toBeGreaterThanOrEqual(window.height - 2 * margin - 1)
  expect(
    await page.evaluate(
      `(() => { const d = document.querySelector("[role=dialog]"); return d.scrollHeight <= d.clientHeight })()`,
    ),
  ).toBe(true)
  await expect(picture(page)).toBeInViewport({ ratio: 1 })

  // The view fills the dialog's box: the tab is not shaped by an empty canvas's 300x150 (issue #1536's dark half).
  expect(await fillsItsBox(page)).toBe(true)

  // The tab is the box's own size, and its frame is drawn at its real size.
  await expect
    .poll(() => page.evaluate<number>("document.querySelector('[role=dialog] canvas').width"))
    .toBe(own.width)

  // The page's keys go to the page, and stay with it.
  const middle = (await picture(page).boundingBox())!
  await page.mouse.click(middle.x + middle.width / 2, middle.y + middle.height / 2)
  await expect.poll(() => server.of("mouse").map((m) => m.action)).toEqual(["move", "down", "up"])
  expect(await focused(page)).toBe("Your tab")
  await page.keyboard.type("a")
  await page.keyboard.press("Tab")
  await page.keyboard.press("Escape")
  await expect
    .poll(() =>
      server
        .of("key")
        .filter((k) => k.action === "down")
        .map((k) => k.key),
    )
    .toEqual(["a", "Tab", "Escape"])
  expect(await focused(page)).toBe("Your tab")
  await expect(dialog).toBeVisible()

  // Ctrl+V is not a key for the page: the paste it brings is typed as text.
  await page.evaluate(`navigator.clipboard.writeText("made-up")`)
  await page.keyboard.press("ControlOrMeta+v")
  await expect
    .poll(() =>
      server
        .of("key")
        .filter((k) => k.action === "down" && k.text !== undefined)
        .map((k) => k.text)
        .join(""),
    )
    .toBe("amade-up")
  expect(server.of("key").filter((k) => String(k.key).toLowerCase() === "v")).toHaveLength(0)
  await shot(page, "sign-in-x-live")

  // Shift+Escape leaves the page; Tab then reaches the dialog's own controls.
  await page.keyboard.press("Shift+Escape")
  expect(await focused(page)).not.toBe("Your tab")
  await page.keyboard.press("Tab")
  expect(
    await page.evaluate(`document.querySelector("[role=dialog]").contains(document.activeElement)`),
  ).toBe(true)

  await dialog.getByRole("button", { name: "I've signed in" }).click()
  await expect(dialog).toContainText("waiting for its session")
  expect(server.listeningChecks()).toBe(1)
  // The check needs no control back (it reads the profile's cookies): the owner keeps his tab.
  expect(server.of("releaseControl")).toHaveLength(0)
  expect(server.of("takeControl")).toHaveLength(1)
  await shot(page, "sign-in-x-not-done")

  await dialog.getByRole("button", { name: "I've signed in" }).click()
  await expect(dialog).toContainText("Signed in")
  await shot(page, "sign-in-x-signed-in")
  await expect(dialog).toHaveCount(0, { timeout: 10_000 })
  expect(server.listeningChecks()).toBe(2)
  await expect.poll(() => server.of("releaseControl")).toHaveLength(1)
})

// Scenario: the first take is refused; the dialog says so and its Take control takes it. Control is then lost, as
// five minutes without input end the hold, and taken again. The view's WebSocket drops and connects again while the
// owner holds the tab: nothing is taken again. Closing the dialog gives control back.
test("a sign-in says when control was refused or lost, and closing gives it back", async ({
  page,
}) => {
  const server = await fakeListening(page, { refuse: true })
  const dialog = await openListening(page)
  await dialog.getByRole("button", { name: "Open X" }).click()
  await painted(page)

  await expect(controlNote(page)).toContainText("Control could not be taken")
  expect(server.of("takeControl")).toHaveLength(1)
  await controlNote(page).getByRole("button", { name: "Take control" }).click()
  await expect(dialog).toContainText(pasteHint)
  await expect(controlNote(page)).toHaveCount(0)
  expect(server.of("takeControl")).toHaveLength(2)

  server.lose()
  await expect(controlNote(page)).toContainText("You no longer have control")
  await expect(dialog).not.toContainText(pasteHint)
  await shot(page, "sign-in-x-lost")
  await controlNote(page).getByRole("button", { name: "Take control" }).click()
  await expect(dialog).toContainText(pasteHint)
  expect(server.of("takeControl")).toHaveLength(3)

  await server.drop()
  await expect.poll(() => server.tickets).toHaveLength(2)
  await expect(dialog).toContainText(pasteHint)
  expect(server.of("takeControl")).toHaveLength(3)

  await dialog.getByRole("button", { name: "Cancel" }).click()
  await expect(dialog).toHaveCount(0)
  await expect.poll(() => server.of("releaseControl")).toHaveLength(1)
})

// Scenario (issue #1558): a sign-in that closed by itself opens fresh. After X's sign-in closes on its own,
// "Sign in again" shows the dialog's first step, with its fields and Open, not the last browser and
// its "Signed in".
test("X's sign-in that closed by itself opens at its first step again", async ({ page }) => {
  await fakeListening(page)
  const dialog = await openListening(page)
  await dialog.getByRole("button", { name: "Open X" }).click()
  await painted(page)
  await dialog.getByRole("button", { name: "I've signed in" }).click()
  await expect(dialog).toContainText("waiting for its session")
  await dialog.getByRole("button", { name: "I've signed in" }).click()
  await expect(dialog).toContainText("Signed in")
  await expect(dialog).toHaveCount(0, { timeout: 10_000 })

  await page
    .getByRole("article", { name: "X", exact: true })
    .getByRole("button", { name: "Sign in again" })
    .click()
  const again = page.getByRole("dialog", { name: "Sign X's account in" })
  await expect(again.getByRole("button", { name: "Open X" })).toBeVisible()
  await expect(again.getByLabel("Name")).toHaveValue("")
  await expect(again).not.toContainText("Signed in")
  await expect(picture(page)).toHaveCount(0)
  await shot(page, "sign-in-x-again")
  await again.getByRole("button", { name: "Cancel" }).click()
  await expect(again).toHaveCount(0)
})

// The pictures of X's dialog at each size the owner uses (1440x900 and 1024x768 on the desktop, 390x844 on the
// phone): opening, live, lost control, not done and signed in. At each, the dialog fits the window, the tab is drawn
// at its real size, and the test page is not cut: its frame is the box's own size, and the page scrolls in the tab.
for (const size of [
  { width: 1440, height: 900, project: "desktop" },
  { width: 1024, height: 768, project: "desktop" },
  { width: 390, height: 844, project: "phone" },
]) {
  const name = `${size.width}x${size.height}`

  test(`X's sign-in dialog at ${name}`, async ({ page }, info) => {
    test.skip(info.project.name !== size.project, `${name} is the ${size.project}'s`)
    await page.setViewportSize({ width: size.width, height: size.height })
    const server = await fakeListening(page)

    const dialog = await openListening(page)
    await shot(page, `sign-in-x-opening-${name}`)
    await dialog.getByRole("button", { name: "Open X" }).click()
    await painted(page)
    await expect(dialog).toContainText(pasteHint)
    const own = await settled(page, server)
    await expect
      .poll(() => page.evaluate<number>("document.querySelector('[role=dialog] canvas').width"))
      .toBe(own.width)
    await expect(picture(page)).toBeInViewport({ ratio: 1 })
    expect(await fillsItsBox(page)).toBe(true)
    expect(
      await page.evaluate(
        `(() => { const d = document.querySelector("[role=dialog]"); return d.scrollHeight <= d.clientHeight })()`,
      ),
    ).toBe(true)
    await shot(page, `sign-in-x-live-${name}`)

    server.lose()
    await expect(controlNote(page)).toContainText("You no longer have control")
    await settled(page, server)
    await shot(page, `sign-in-x-lost-${name}`)
    await controlNote(page).getByRole("button", { name: "Take control" }).click()
    await expect(dialog).toContainText(pasteHint)

    await dialog.getByRole("button", { name: "I've signed in" }).click()
    await expect(dialog).toContainText("waiting for its session")
    await shot(page, `sign-in-x-not-done-${name}`)
    await dialog.getByRole("button", { name: "I've signed in" }).click()
    await expect(dialog).toContainText("Signed in")
    await shot(page, `sign-in-x-signed-in-${name}`)
    await expect(dialog).toHaveCount(0, { timeout: 10_000 })
  })
}
