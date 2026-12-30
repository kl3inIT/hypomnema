import { expect, test } from "@playwright/test"

import { shot } from "./shot.js"
import {
  fakeServer,
  painted,
  pasteHint,
  picture,
  settled,
  fillsItsBox,
  controlNote,
} from "./sign-in-tab.js"

// Muse's sign-in dialog, which shows the owner's tab of the shared browser (issue #1536), built, against a fake
// client API and a fake view WebSocket (sign-in-tab.ts).

// Scenario: the owner adds a Muse account. The same dialog shows muse.ai's tab at its own size and takes control once
// he opens it; Muse's facts are behind "About this sign-in"; it still checks on its own and closes by itself, which
// gives control back.
test("Muse's sign-in uses the same dialog and still closes by itself", async ({ page }) => {
  const server = await fakeServer(page)
  await page.goto("/settings/muse")
  await page.getByRole("button", { name: "Add account" }).click()
  const dialog = page.getByRole("dialog", { name: "Add a Muse account" })
  await dialog.getByLabel("Name").fill("growth")
  expect(server.tickets).toHaveLength(0)

  await dialog.getByRole("button", { name: "Open muse.ai" }).click()
  await painted(page)
  await expect(dialog).toContainText(pasteHint)
  expect(server.of("takeControl")).toHaveLength(1)
  await settled(page, server)

  await dialog.getByRole("button", { name: "About this sign-in" }).click()
  await expect(page.getByText("sign Facebook out in that tab first")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(dialog).toBeVisible()

  await expect(dialog).toContainText("Signed in", { timeout: 10_000 })
  await expect(dialog).toBeHidden({ timeout: 5_000 })
  expect(server.checks().muse).toBe(3)
  await expect.poll(() => server.of("releaseControl")).toHaveLength(1)
  expect(server.of("takeControl")).toHaveLength(1)
})

// Scenario (issue #1558): Muse's sign-in that closed by itself opens fresh: "Add account" shows the dialog's first
// step, with its fields and Open, not the last browser and its "Signed in".
test("a sign-in that closed by itself opens at its first step again", async ({ page }) => {
  const server = await fakeServer(page)
  await page.goto("/settings/muse")
  await page.getByRole("button", { name: "Add account" }).click()
  const muse = page.getByRole("dialog", { name: "Add a Muse account" })
  await muse.getByLabel("Name").fill("growth")
  await muse.getByRole("button", { name: "Open muse.ai" }).click()
  await painted(page)
  await expect(muse).toContainText("Signed in", { timeout: 10_000 })
  await expect(muse).toBeHidden({ timeout: 5_000 })

  await page.getByRole("button", { name: "Add account" }).click()
  await expect(muse.getByRole("button", { name: "Open muse.ai" })).toBeVisible()
  await expect(muse.getByLabel("Name")).toHaveValue("")
  await expect(muse).not.toContainText("Signed in")
  await expect(picture(page)).toHaveCount(0)
  await shot(page, "sign-in-muse-again")
  expect(server.checks().muse).toBe(3)
})

// The pictures of Muse's dialog at each size the owner uses (1440x900 and 1024x768 on the desktop, 390x844 on the
// phone): opening, live, lost control, not done and signed in. At each, the dialog fits the window, the tab is drawn
// at its real size, and the test page is not cut: its frame is the box's own size, and the page scrolls in the tab.
for (const size of [
  { width: 1440, height: 900, project: "desktop" },
  { width: 1024, height: 768, project: "desktop" },
  { width: 390, height: 844, project: "phone" },
]) {
  const name = `${size.width}x${size.height}`

  test(`Muse's sign-in dialog at ${name}`, async ({ page }, info) => {
    test.skip(info.project.name !== size.project, `${name} is the ${size.project}'s`)
    await page.setViewportSize({ width: size.width, height: size.height })
    const server = await fakeServer(page)

    await page.goto("/settings/muse")
    await page.getByRole("button", { name: "Add account" }).click()
    const muse = page.getByRole("dialog", { name: "Add a Muse account" })
    await shot(page, `sign-in-muse-opening-${name}`)
    await muse.getByRole("button", { name: "Open muse.ai" }).click()
    await painted(page)
    await expect(muse).toContainText(pasteHint)
    await expect(picture(page)).toBeInViewport({ ratio: 1 })
    expect(await fillsItsBox(page)).toBe(true)
    await settled(page, server)
    await shot(page, `sign-in-muse-live-${name}`)
    await expect(muse).toContainText("waiting for its session")
    await shot(page, `sign-in-muse-not-done-${name}`)
    server.lose()
    await expect(controlNote(page)).toContainText("You no longer have control")
    await shot(page, `sign-in-muse-lost-${name}`)
    await controlNote(page).getByRole("button", { name: "Take control" }).click()
    await expect(muse).toContainText(pasteHint)
    await expect(muse).toContainText("Signed in", { timeout: 10_000 })
    await shot(page, `sign-in-muse-signed-in-${name}`)
    await expect(muse).toBeHidden({ timeout: 5_000 })
  })
}
