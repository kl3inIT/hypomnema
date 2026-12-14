import { readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"

import { expect, test, type Page, type Route } from "@playwright/test"

import { shot } from "./shot.js"

// Making a video from a prompt in the Studio (issues #2505 and #2570), built, against a fake client API that plays the
// provider, on a phone and a desktop: the kind Generated has "Make a video"; its form shows the modes and what the
// model takes, the estimate, refuses an input the model does not take, sends the request; the new video is in the list
// at once, queued, then running, then ready, and plays; one the provider refused says why in plain words; a draft is
// made final. No provider is asked: the MP4 is a real H.264 clip the node's writer made (fixtures/take).

const clip = readFileSync(fileURLToPath(new URL("./fixtures/take/seg-001.mp4", import.meta.url)))
const small = fileURLToPath(new URL("../public/icon-192x192.png", import.meta.url))
const frame = fileURLToPath(new URL("../public/icon-512x512.png", import.meta.url))
const poster = readFileSync(frame)

const model = "doubao-seedance-2-5-260628"
const prompt = "Một con diều đỏ bay trên cánh đồng lúa lúc hoàng hôn, máy quay lùi chậm"

const providers = {
  providers: [
    {
      provider: "seedance",
      on: true,
      state: "ready",
      model,
      default_model: model,
      keys: [{ name: "video-seedance" }],
      capabilities: {
        name: "Seedance 2.5",
        known: true,
        resolutions: ["480p", "720p", "1080p", "4k"],
        ratios: ["16:9", "9:16", "4:3", "3:4", "1:1", "21:9", "adaptive"],
        frame_ratios: ["adaptive"],
        min_duration: 4,
        max_duration: 30,
        auto_duration: true,
        audio: true,
        seed: true,
        modes: ["text", "first_frame", "first_last_frame", "references"],
        references: { images: 30, videos: 10, audios: 10, longest_seconds: 30, audio_alone: true },
        draft: true,
        final_resolutions: ["1080p", "4k"],
        tasks: ["reference", "edit", "extend"],
        prices: [
          { resolution: "480p", usd_per_million_tokens: 10 },
          { resolution: "720p", usd_per_million_tokens: 10 },
          { resolution: "1080p", usd_per_million_tokens: 11 },
        ],
      },
    },
  ],
}

type State = "queued" | "running" | "succeeded" | "failed"

const refused =
  "OutputVideoSensitiveContentDetected: The request failed because the output video may contain sensitive information. Request ID: 0217"

// Provider is the fake's video at the provider: what was asked, and the state the test moves it to.
type Provider = {
  asked?: Record<string, unknown>
  state: State
  // answer holds the POST's answer until the test lets it go, to see the form submitting.
  answer?: Promise<void>
}

const at = new Date(Date.UTC(2026, 11, 9, 10, 0)).toISOString()

function generation(p: Provider) {
  const done = p.state === "succeeded"
  const asked = p.asked ?? {}

  return {
    id: "vgen_new",
    state: p.state,
    provider: "seedance",
    model,
    prompt,
    duration: asked.duration,
    resolution: asked.resolution,
    ratio: asked.ratio,
    audio: asked.audio,
    ...(asked.seed === undefined ? {} : { requested_seed: asked.seed }),
    mode: asked.mode ?? "text",
    draft: asked.draft === true,
    inputs: ((asked.inputs ?? []) as { role: string; mime_type: string }[]).map((i) => ({
      role: i.role,
      mime_type: i.mime_type,
      bytes: 1000,
      kept: true,
    })),
    task_id: "cgt-20261209",
    requested_by: "owner",
    poll_failures: 0,
    expires_at: at,
    completion_tokens: done ? 108_900 : 0,
    file_bytes: done ? clip.length : 0,
    thumbnail: done,
    created_at: at,
    updated_at: at,
    ...(done
      ? {
          seed: asked.seed ?? 78674,
          cost_usd: 1.089,
          video_seconds: 5,
          video_resolution: "720p",
          // Adaptive keeps the square first frame's ratio.
          video_ratio: asked.ratio === "adaptive" && asked.inputs ? "1:1" : (asked.ratio ?? "16:9"),
          finished_at: at,
        }
      : {}),
    ...(p.state === "failed" ? { error: refused, finished_at: at } : {}),
  }
}

async function fakeServer(page: Page, p: Provider) {
  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route: Route) => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/gateway/video") return json(providers)
    if (path === "/video/generations" && request.method() === "POST") {
      const asked = request.postDataJSON() as Record<string, unknown>
      // As the control plane does, the fake refuses what Ark refuses (probe row 2, 400 TaskTypeConstraint):
      // Seedance 2.5 with a first frame takes only adaptive.
      const framed = asked.mode === "first_frame" || asked.mode === "first_last_frame"
      if (framed && asked.ratio !== undefined && asked.ratio !== "adaptive") {
        return json(
          {
            code: "invalid",
            message: `invalid video request: SEEDANCE_FRAME_RATIO: Seedance 2.5 keeps the frame's ratio; use adaptive, not ${String(asked.ratio)}`,
          },
          400,
        )
      }
      p.asked = asked
      await p.answer

      return json(generation(p), 201)
    }
    if (path.endsWith("/thumbnail.jpg")) {
      return route.fulfill({ status: 200, contentType: "image/png", body: poster })
    }
    if (path === "/video/generations/vgen_new/video.mp4") {
      return route.fulfill({
        status: 200,
        headers: { "content-type": "video/mp4", "accept-ranges": "bytes" },
        body: clip,
      })
    }
    if (path === "/video/generations/vgen_new") return json(generation(p))
    if (path === "/studio/items") {
      const g = generation(p)
      const data = p.asked
        ? [
            {
              kind: "generated",
              id: g.id,
              title: prompt,
              bot: "owner",
              created_at: at,
              length_ms: g.state === "succeeded" ? 5000 : 0,
              state: g.state,
              model,
              ...(g.completion_tokens ? { tokens: g.completion_tokens } : {}),
              ...(g.state === "succeeded"
                ? { thumbnail: "/api/v1/video/generations/vgen_new/thumbnail.jpg" }
                : {}),
              ...(g.error ? { error: g.error } : {}),
            },
          ]
        : []

      return json({ data })
    }

    switch (path) {
      case "/me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "/browser":
        return json({ code: "unavailable", message: "this control plane has no browser" }, 503)
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })
}

type Media = { muted: boolean; currentTime: number; play: () => Promise<void>; pause: () => void }

async function chooseGenerated(page: Page) {
  await page
    .getByRole("radio", { name: "Generated" })
    .or(page.getByRole("button", { name: "Generated", exact: true }))
    .click()
}

// Scenario: the owner opens the Studio's kind Generated, empty, and makes a 5 s video from the form: the model's
// inputs and the estimate show; choosing First frame switches 16:9 to Adaptive, as Seedance 2.5 keeps the frame's
// ratio (issue #2570); a first frame too small is refused with the reason and Generate waits; Generate asks; the
// video is in the list at once as queued, then running, then ready with its tokens, and plays on its page.
test("the owner makes a 5 s video and sees it queued, running, then playing", async ({ page }) => {
  let release = () => {}
  const p: Provider = { state: "queued", answer: new Promise<void>((r) => (release = r)) }
  await fakeServer(page, p)
  await page.goto("/studio")

  await chooseGenerated(page)
  await expect(page.getByText(/No generated videos yet/)).toBeVisible()
  await page.getByRole("button", { name: "Make a video" }).last().click()

  const dialog = page.getByRole("dialog", { name: "Make a video" })
  await expect(dialog.getByRole("combobox", { name: "Model" })).toContainText("Seedance 2.5")
  await expect(dialog.getByRole("spinbutton", { name: "Seconds" })).toHaveValue("5")
  await expect(dialog.getByTestId("estimate")).toContainText("About 108,000 tokens · $1.08")
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeDisabled()
  await shot(page, "form-empty")
  await shot(page, "mode-text")

  await dialog.getByRole("textbox", { name: "Prompt" }).fill(prompt)
  await dialog.getByRole("textbox", { name: "Seed" }).fill("42")
  await expect(dialog.getByRole("button", { name: "16:9" })).toHaveAttribute("aria-pressed", "true")
  await dialog.getByRole("button", { name: "First frame", exact: true }).click()
  await expect(dialog.getByRole("button", { name: "Adaptive" })).toHaveAttribute(
    "aria-pressed",
    "true",
  )
  await expect(dialog.getByText("Add the first frame.")).toBeVisible()
  // A file that is not an image is refused by its type before it is read (Kibo UI's dropzone, issue #2531).
  await dialog.getByLabel("First frame", { exact: true }).setInputFiles({
    name: "notes.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("not an image"),
  })
  await expect(dialog.getByText("notes.txt is not a PNG, JPEG or WebP image.")).toBeVisible()
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeDisabled()
  await shot(page, "form-frame-not-image")

  await dialog.getByLabel("First frame", { exact: true }).setInputFiles(small)
  await expect(
    dialog.getByText("The image is 192×192; the provider takes 300 to 6000 pixels a side."),
  ).toBeVisible()
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeDisabled()
  await shot(page, "form-refused")

  await dialog.getByLabel("First frame", { exact: true }).setInputFiles(frame)
  await expect(dialog.getByText("icon-512x512.png · 512×512")).toBeVisible()
  await expect(dialog.getByRole("alert")).toHaveCount(0)
  await expect(dialog.getByTestId("estimate")).toContainText("About 108,000 tokens · $1.08")
  await shot(page, "form-filled")
  await shot(page, "mode-first-frame")

  await dialog.getByRole("button", { name: "Generate" }).click()
  await expect(dialog.getByRole("button", { name: "Asking…" })).toBeDisabled()
  await shot(page, "form-submitting")
  release()

  await expect(dialog).toBeHidden()
  expect(p.asked).toMatchObject({
    prompt,
    provider: "seedance",
    resolution: "720p",
    ratio: "adaptive",
    duration: 5,
    audio: true,
    seed: 42,
    mode: "first_frame",
    inputs: [{ role: "first_frame", mime_type: "image/png" }],
  })

  const card = page.getByRole("article", { name: prompt })
  await expect(card).toContainText("Queued")
  await shot(page, "list-queued")

  p.state = "running"
  await expect(card).toContainText("Generating", { timeout: 10_000 })
  await shot(page, "list-running")

  p.state = "succeeded"
  await expect(card).toContainText("Ready", { timeout: 10_000 })
  await expect(card).toContainText("108,900 tokens")
  await shot(page, "list-ready")

  await page.getByRole("link", { name: prompt }).click()
  const player = page.getByTestId("generated-player")
  await player.evaluate((v) => {
    const media = v as unknown as Media
    media.muted = true

    return media.play()
  })
  await expect
    .poll(() => player.evaluate((v) => (v as unknown as Media).currentTime))
    .toBeGreaterThan(0)
  await player.evaluate((v) => (v as unknown as Media).pause())
  const details = page.getByRole("complementary", { name: "Details" })
  await expect(details).toContainText("108,900 · $1.09")
  await expect(details).toContainText("42")
  await shot(page, "playing")
})

// Scenario: the provider refused the video it made: the page says so in plain words with what to do, its answer
// folded below; "Make again" opens the form with the same settings.
test("a video the provider refused says why in plain words and can be made again", async ({
  page,
}) => {
  const p: Provider = {
    state: "failed",
    asked: { duration: 6, resolution: "480p", ratio: "9:16", audio: false, seed: 7 },
  }
  await fakeServer(page, p)
  await page.goto("/studio/generated/vgen_new")

  const alert = page.getByRole("alert")
  await expect(alert).toContainText("Moderation refused the video")
  await expect(alert).toContainText(/try another seed/i)
  await alert.getByText("The provider's answer").click()
  await expect(alert).toContainText("OutputVideoSensitiveContentDetected")
  await shot(page, "failed")

  await page.getByRole("button", { name: "Make again" }).click()
  const dialog = page.getByRole("dialog", { name: "Make again" })
  await expect(dialog.getByRole("textbox", { name: "Prompt" })).toHaveValue(prompt)
  await expect(dialog.getByRole("spinbutton", { name: "Seconds" })).toHaveValue("6")
  await expect(dialog.getByRole("textbox", { name: "Seed" })).toHaveValue("7")
  await expect(dialog.getByTestId("estimate")).toContainText("About 57,645 tokens · $0.58")
  await shot(page, "make-again")
})

// wav is a WAV of silence, seconds long, for a reference sound.
function wav(seconds: number) {
  const rate = 8000
  const data = rate * seconds
  const b = Buffer.alloc(44 + data)
  b.write("RIFF", 0)
  b.writeUInt32LE(36 + data, 4)
  b.write("WAVEfmt ", 8)
  b.writeUInt32LE(16, 16)
  b.writeUInt16LE(1, 20)
  b.writeUInt16LE(1, 22)
  b.writeUInt32LE(rate, 24)
  b.writeUInt32LE(rate, 28)
  b.writeUInt16LE(1, 32)
  b.writeUInt16LE(8, 34)
  b.write("data", 36)
  b.writeUInt32LE(data, 40)
  b.fill(128, 44)

  return b
}

// Scenario (issue #2570): the form shows only the inputs of the mode chosen. First and last frame takes two images;
// References takes images, a video and a sound in one drop, each numbered as the prompt names it, in the order
// chosen, and sends them all. Issue #2595: an edit of the 3 s clip is refused (Seedance edits 4 s and longer); an
// extend keeps the clip's ratio, so only Adaptive is offered, and is sent as Ark's task.
test("the owner makes a video from first and last frames, and one from references", async ({
  page,
}) => {
  const p: Provider = { state: "queued" }
  await fakeServer(page, p)
  await page.goto("/studio")
  await chooseGenerated(page)
  await page.getByRole("button", { name: "Make a video" }).last().click()
  const dialog = page.getByRole("dialog", { name: "Make a video" })
  await dialog.getByRole("textbox", { name: "Prompt" }).fill(prompt)

  await dialog.getByRole("button", { name: "First and last frame" }).click()
  await dialog.getByLabel("First frame", { exact: true }).setInputFiles(frame)
  await dialog.getByLabel("Last frame", { exact: true }).setInputFiles(frame)
  await expect(dialog.getByText("icon-512x512.png · 512×512")).toHaveCount(2)
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeEnabled()
  await shot(page, "mode-first-last-frame")

  await dialog.getByRole("button", { name: "References" }).click()
  await expect(dialog.getByText("Add at least one reference file.")).toBeVisible()
  await expect(dialog.getByLabel("First frame", { exact: true })).toHaveCount(0)
  await dialog.getByLabel("Reference files").setInputFiles([
    { name: "icon-512x512.png", mimeType: "image/png", buffer: poster },
    { name: "seg-001.mp4", mimeType: "video/mp4", buffer: clip },
    { name: "song.wav", mimeType: "audio/wav", buffer: wav(4) },
  ])
  const list = dialog.getByRole("list", { name: "Chosen references" })
  await expect(list.getByText("seg-001.mp4 · 3.0 s")).toBeVisible()
  await expect(list.getByText("song.wav · 4.0 s")).toBeVisible()
  await expect(list.getByText("image 1")).toBeVisible()
  await expect(list.getByText("video 1")).toBeVisible()
  await expect(list.getByText("sound 1")).toBeVisible()
  await dialog.getByRole("button", { name: "Move song.wav earlier" }).click()
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeEnabled()
  await shot(page, "mode-references")

  await dialog.getByRole("button", { name: "Edit a video" }).click()
  await expect(
    dialog.getByText("seg-001.mp4 is shorter than 4 s, the shortest video Seedance edits."),
  ).toBeVisible()
  await expect(dialog.getByText("As long as the video it edits.")).toBeVisible()
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeDisabled()
  await shot(page, "task-edit-refused")

  await dialog.getByRole("button", { name: "Extend a video" }).click()
  await expect(dialog.getByRole("button", { name: "16:9" })).toHaveCount(0)
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeEnabled()
  await shot(page, "task-extend")

  await dialog.getByRole("button", { name: "Generate" }).click()
  await expect(dialog).toBeHidden()
  expect(p.asked).toMatchObject({
    mode: "references",
    task: "extend",
    // The frame mode before switched 16:9 to Adaptive; it stays.
    ratio: "adaptive",
    inputs: [
      { role: "reference_image", mime_type: "image/png" },
      { role: "reference_audio", mime_type: "audio/wav", seconds: 4 },
      { role: "reference_video", mime_type: "video/mp4", seconds: 3 },
    ],
  })
})

// Scenario (issue #2570, row 4): the owner makes a 480p draft, sees it ready, and makes it final at 4K; the final
// opens queued, and is canceled while it waits.
test("the owner makes a draft, makes it final at 4K, and cancels the final while queued", async ({
  page,
}) => {
  const p: Provider = { state: "queued" }
  const final: { asked?: Record<string, unknown>; state: State } = { state: "queued" }
  await fakeServer(page, p)
  await page.route("**/api/v1/video/generations/vgen_final**", async (route) => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith("/cancel")) {
      final.state = "failed"
    }
    const g = {
      ...generation({ state: final.state, asked: { ...p.asked, draft: false } }),
      id: "vgen_final",
      draft_of: "vgen_new",
      resolution: final.asked?.resolution,
      ...(final.state === "failed"
        ? { error: "canceled by owner while it was queued", finished_at: at }
        : {}),
    }

    return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(g) })
  })
  await page.route("**/api/v1/video/generations/vgen_new/final", async (route) => {
    final.asked = route.request().postDataJSON() as Record<string, unknown>

    return route.fulfill({
      status: 201,
      contentType: "application/json",
      body: JSON.stringify({ ...generation(p), id: "vgen_final", state: "queued", draft: false }),
    })
  })
  await page.goto("/studio")
  await chooseGenerated(page)
  await page.getByRole("button", { name: "Make a video" }).last().click()
  const dialog = page.getByRole("dialog", { name: "Make a video" })
  await dialog.getByRole("textbox", { name: "Prompt" }).fill(prompt)
  await dialog.getByRole("button", { name: "1080p" }).click()
  await dialog.getByRole("switch", { name: "480p draft first" }).click()
  await expect(dialog.getByRole("button", { name: "480p" })).toHaveAttribute("aria-pressed", "true")
  await shot(page, "draft-form")
  await dialog.getByRole("button", { name: "Generate draft" }).click()
  await expect(dialog).toBeHidden()
  expect(p.asked).toMatchObject({ draft: true, resolution: "480p" })

  p.state = "succeeded"
  await page.goto("/studio/generated/vgen_new")
  const make = page.getByRole("region", { name: "Make final" })
  await expect(make).toBeVisible()
  await expect(page.getByRole("complementary", { name: "Details" })).toContainText(
    "Text only, 480p draft",
  )
  await make.getByRole("button", { name: "4K" }).click()
  await shot(page, "draft-ready")
  await make.getByRole("button", { name: "Make final at 4K" }).click()

  await expect(page).toHaveURL(/\/studio\/generated\/vgen_final$/)
  expect(final.asked).toEqual({ resolution: "4k" })
  await expect(page.getByRole("complementary", { name: "Details" })).toContainText(
    "Text only, final of a draft",
  )
  await shot(page, "draft-made-final")

  await page.getByRole("button", { name: "Cancel the video" }).click()
  await expect(page.getByRole("alert")).toContainText("canceled by owner while it was queued")
  await shot(page, "final-canceled")
})
