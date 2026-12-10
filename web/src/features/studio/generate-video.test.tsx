import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { fireEvent, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"

import type {
  VideoGeneration,
  VideoModelCapabilities,
  VideoProviderLink,
} from "@/api/generated/types.gen"

import { plain } from "./generate-state"
import { GenerateVideo } from "./generate-video"

// The Studio's "Make a video" form (issue #2505): the model's capabilities hide what it does not take and refuse,
// with the reason, what it is asked for out of them (row 2); the estimate before Generate (row 3); Generate sends the
// request (row 4); "Make again" keeps the settings (row 5); a provider's refusal in plain words (row 6).

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const seedance25: VideoModelCapabilities = {
  name: "Seedance 2.5",
  known: true,
  resolutions: ["480p", "720p", "1080p"],
  ratios: ["16:9", "9:16", "4:3", "3:4", "1:1", "21:9", "adaptive"],
  frame_ratios: ["adaptive"],
  min_duration: 4,
  max_duration: 12,
  audio: true,
  seed: true,
  first_frame: true,
  prices: [
    { resolution: "480p", usd_per_million_tokens: 10 },
    { resolution: "720p", usd_per_million_tokens: 10 },
    { resolution: "1080p", usd_per_million_tokens: 11 },
  ],
}

const link = (
  model: string,
  capabilities: Partial<VideoModelCapabilities> = {},
): VideoProviderLink => ({
  provider: "seedance",
  on: true,
  state: "ready",
  model,
  default_model: "doubao-seedance-2-5-260628",
  keys: [{ name: "video-seedance" }],
  capabilities: { ...seedance25, ...capabilities },
})

function made(more: Partial<VideoGeneration> = {}): VideoGeneration {
  return {
    id: "vgen_new",
    state: "queued",
    provider: "seedance",
    model: "doubao-seedance-2-5-260628",
    prompt: "A cat surfing at sunset",
    images: [],
    task_id: "cgt-1",
    requested_by: "owner",
    poll_failures: 0,
    expires_at: "2026-12-11T09:00:00Z",
    completion_tokens: 0,
    file_bytes: 0,
    thumbnail: false,
    created_at: "2026-12-09T09:00:00Z",
    updated_at: "2026-12-09T09:00:00Z",
    ...more,
  }
}

// serve answers the providers with the link, and a POST /video/generations with refused or a queued video; the
// bodies posted are kept.
function serve(l: VideoProviderLink, refused?: string) {
  const posted: Record<string, unknown>[] = []
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")

    if (path === "/gateway/video") return json({ providers: [l] })
    if (path === "/video/generations" && request.method === "POST") {
      posted.push((await request.json()) as Record<string, unknown>)

      return refused ? json({ code: "invalid", message: refused }, 400) : json(made(), 201)
    }

    return json({ data: [] })
  })

  return posted
}

function open(from?: VideoGeneration) {
  const onMade = vi.fn<(g: VideoGeneration) => void>()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <GenerateVideo open onOpenChange={() => undefined} from={from} onMade={onMade} />
    </QueryClientProvider>,
  )

  return onMade
}

const generate = () => screen.getByRole("button", { name: "Generate" })

// choice is one answer of a toggle group, a pressed button when chosen.
const choice = (name: string) => screen.getByRole("button", { name })

test("the form shows only what the model takes and estimates the cost", async () => {
  const user = userEvent.setup()
  serve(
    link("doubao-seedance-2-0-fast-260128", {
      name: "Seedance 2.0 Fast",
      resolutions: ["480p", "720p"],
    }),
  )
  open()

  await screen.findByRole("combobox", { name: "Model" })
  expect(screen.getByRole("combobox", { name: "Model" })).toHaveTextContent("Seedance 2.0 Fast")
  const resolution = screen.getByRole("group", { name: "Resolution" })
  expect(resolution).toHaveTextContent("480p")
  expect(resolution).not.toHaveTextContent("1080p")
  expect(choice("720p")).toHaveAttribute("aria-pressed", "true")
  expect(choice("16:9")).toHaveAttribute("aria-pressed", "true")
  expect(screen.getByRole("spinbutton", { name: "Seconds" })).toHaveValue(5)
  expect(screen.getByRole("textbox", { name: "Seed" })).toHaveValue("")
  expect(screen.getByRole("switch", { name: "Sound" })).toBeChecked()

  // 5 s at 720p: 1280 × 720 × 24 × 5 / 1024 tokens, at the model's price.
  expect(screen.getByTestId("estimate")).toHaveTextContent("About 108,000 tokens · $1.08")
  await user.click(choice("480p"))
  expect(screen.getByTestId("estimate")).toHaveTextContent("About 48,038 tokens · $0.48")
  // Ark's size of the ratio: 21:9 at 480p is 992 × 432, not 16:9's 854 × 480.
  await user.click(choice("21:9"))
  expect(screen.getByTestId("estimate")).toHaveTextContent("About 50,220 tokens · $0.50")

  expect(generate()).toBeDisabled()
  await user.type(screen.getByRole("textbox", { name: "Prompt" }), "A kite")
  expect(generate()).toBeEnabled()
})

test("a model without sound or a known price hides the switch and says the price is not known", async () => {
  serve(
    link("ep-20261026142005-2gr72", {
      name: "ep-20261026142005-2gr72",
      known: false,
      audio: false,
      prices: [],
    }),
  )
  open()

  await screen.findByRole("combobox", { name: "Model" })
  expect(screen.queryByRole("switch", { name: "Sound" })).toBeNull()
  expect(screen.getByTestId("estimate")).toHaveTextContent(
    "About 108,000 tokens; the price of ep-20261026142005-2gr72 is not known",
  )
})

test("an input the model does not take is refused with its reason, never dropped", async () => {
  const user = userEvent.setup()
  serve(link("doubao-seedance-2-5-260628"))
  open()

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  const seconds = screen.getByRole("spinbutton", { name: "Seconds" })
  await user.clear(seconds)
  await user.type(seconds, "3")
  expect(screen.getByText("Seedance 2.5 makes 4 to 12 seconds.")).toBeVisible()
  expect(generate()).toBeDisabled()

  await user.clear(seconds)
  await user.type(seconds, "5")
  await user.type(screen.getByRole("textbox", { name: "Seed" }), "-1")
  expect(screen.getByText(/A seed is a whole number from 0 to 2,147,483,647/)).toBeVisible()
  expect(generate()).toBeDisabled()
  await user.clear(screen.getByRole("textbox", { name: "Seed" }))

  // A first frame smaller than the provider takes (LobeChat's Seedance limits: 300 to 6000 pixels a side).
  vi.stubGlobal("createImageBitmap", async () => ({
    width: 192,
    height: 192,
    close: () => undefined,
  }))
  const png = new File([new Uint8Array([137, 80, 78, 71])], "icon.png", { type: "image/png" })
  await user.upload(screen.getByLabelText("First frame (optional)"), png)
  expect(
    await screen.findByText("The image is 192×192; the provider takes 300 to 6000 pixels a side."),
  ).toBeVisible()
  expect(generate()).toBeDisabled()

  await user.click(screen.getByRole("button", { name: "Remove the image" }))
  expect(generate()).toBeEnabled()

  // Seedance 2.5 keeps a first frame's ratio and takes only Adaptive with one (Ark's Seedance 2.5 guide): the form's
  // 16:9 is refused until Adaptive is chosen.
  vi.stubGlobal("createImageBitmap", async () => ({
    width: 512,
    height: 512,
    close: () => undefined,
  }))
  const frame = new File([new Uint8Array([137, 80, 78, 71])], "frame.png", { type: "image/png" })
  await user.upload(screen.getByLabelText("First frame (optional)"), frame)
  expect(
    await screen.findByText(
      "Seedance 2.5 keeps the first frame's ratio; choose Adaptive, not 16:9.",
    ),
  ).toBeVisible()
  expect(generate()).toBeDisabled()
  await user.click(choice("Adaptive"))
  expect(generate()).toBeEnabled()
})

// Kibo UI's dropzone (issue #2531) refuses a file that is not a PNG, JPEG or WebP image by its type, before it is
// read, and says so with its name; Generate waits until another is chosen or the frame removed.
test("a first frame that is not an image is refused by its type before it is read", async () => {
  const user = userEvent.setup({ applyAccept: false })
  serve(link("doubao-seedance-2-5-260628"))
  open()
  const read = vi.fn<() => Promise<{ width: number; height: number; close: () => void }>>(
    async () => ({ width: 512, height: 512, close: () => undefined }),
  )
  vi.stubGlobal("createImageBitmap", read)

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  await user.click(choice("Adaptive"))
  const pdf = new File(["%PDF-1.7"], "brief.pdf", { type: "application/pdf" })
  await user.upload(screen.getByLabelText("First frame (optional)"), pdf)

  expect(await screen.findByText("brief.pdf is not a PNG, JPEG or WebP image.")).toBeVisible()
  expect(read).not.toHaveBeenCalled()
  expect(generate()).toBeDisabled()
  expect(screen.getByText(/Drop an image/).closest("button")).toHaveAttribute(
    "aria-invalid",
    "true",
  )

  const png = new File([new Uint8Array([137, 80, 78, 71])], "frame.png", { type: "image/png" })
  await user.upload(screen.getByLabelText("First frame (optional)"), png)
  expect(await screen.findByText("frame.png · 512×512")).toBeVisible()
  expect(screen.queryByText(/is not a PNG/)).toBeNull()
  expect(generate()).toBeEnabled()
})

test("Generate waits for the first frame being read, and never sends without it", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-5-260628"))
  const onMade = open()

  let decoded: (size: { width: number; height: number; close: () => void }) => void = () =>
    undefined
  vi.stubGlobal(
    "createImageBitmap",
    () =>
      new Promise((resolve) => {
        decoded = resolve
      }),
  )
  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  await user.click(choice("Adaptive"))
  const png = new File([new Uint8Array([137, 80, 78, 71])], "big.png", { type: "image/png" })
  await user.upload(screen.getByLabelText("First frame (optional)"), png)

  expect(generate()).toBeDisabled()
  expect(screen.getByText("Reading the image…")).toBeVisible()
  screen.getByRole("textbox", { name: "Prompt" }).closest("form")!.requestSubmit()
  await new Promise((r) => setTimeout(r, 0))
  expect(posted).toEqual([])

  decoded({ width: 512, height: 512, close: () => undefined })
  await vi.waitFor(() => expect(generate()).toBeEnabled())
  await user.click(generate())

  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted).toHaveLength(1)
  expect(posted[0]).toMatchObject({
    ratio: "adaptive",
    images: [{ role: "first_frame", mime_type: "image/png" }],
  })
})

test("Make again keeps the settings, and refuses one the model no longer takes", async () => {
  serve(
    link("doubao-seedance-2-0-fast-260128", {
      name: "Seedance 2.0 Fast",
      resolutions: ["480p", "720p"],
    }),
  )
  open(
    made({
      state: "succeeded",
      resolution: "1080p",
      ratio: "9:16",
      duration: 8,
      requested_seed: 42,
      audio: false,
      images: [{ role: "first_frame", mime_type: "image/png", bytes: 10 }],
    }),
  )

  expect(await screen.findByRole("textbox", { name: "Prompt" })).toHaveValue(
    "A cat surfing at sunset",
  )
  expect(choice("9:16")).toHaveAttribute("aria-pressed", "true")
  expect(screen.getByRole("spinbutton", { name: "Seconds" })).toHaveValue(8)
  expect(screen.getByRole("textbox", { name: "Seed" })).toHaveValue("42")
  expect(screen.getByRole("switch", { name: "Sound" })).not.toBeChecked()
  expect(screen.getByText(/first frame of the video made before is not kept/)).toBeVisible()
  expect(screen.getByText("Seedance 2.0 Fast makes 480p, 720p, not 1080p.")).toBeVisible()
  expect(generate()).toBeDisabled()
})

test("Make again keeps the ratio and length Ark chose when none was asked", async () => {
  serve(link("doubao-seedance-2-5-260628"))
  open(made({ state: "succeeded", video_seconds: 8, video_ratio: "9:16" }))

  await screen.findByRole("textbox", { name: "Prompt" })
  expect(choice("Adaptive")).toHaveAttribute("aria-pressed", "true")
  expect(screen.getByRole("spinbutton", { name: "Seconds" })).toHaveValue(8)
})

test("Generate sends what was asked and the video is made", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-5-260628"))
  const onMade = open()

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "  A red kite  ")
  await user.click(choice("1:1"))
  await user.type(screen.getByRole("textbox", { name: "Seed" }), "42")
  await user.click(generate())

  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted).toEqual([
    {
      prompt: "A red kite",
      provider: "seedance",
      resolution: "720p",
      ratio: "1:1",
      duration: 5,
      audio: true,
      seed: 42,
    },
  ])
  expect(onMade.mock.calls[0]![0]).toMatchObject({ id: "vgen_new", state: "queued" })
})

test("a refusal of the provider is said in plain words, its answer folded below", async () => {
  const user = userEvent.setup()
  serve(
    link("doubao-seedance-2-5-260628"),
    "invalid video request: key video-seedance: HTTP 400 InputImageSensitiveContentDetected: The request failed because the input image may contain sensitive information.",
  )
  const onMade = open()

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  await user.click(generate())

  expect(await screen.findByText("Moderation refused the prompt or image")).toBeVisible()
  expect(screen.getByText("The provider's answer")).toBeVisible()
  expect(screen.getByText(/InputImageSensitiveContentDetected/)).toBeInTheDocument()
  expect(screen.getByText(/InputImageSensitiveContentDetected/)).not.toBeVisible()
  // Unfolded, the raw answer is shadcn's code block with its copy button (issue #2531).
  await user.click(screen.getByRole("button", { name: "The provider's answer" }))
  const answer = screen.getByRole("region", { name: "The provider's answer" })
  expect(answer).toHaveTextContent(/InputImageSensitiveContentDetected/)
  expect(within(answer).getByRole("button", { name: "Copy" })).toBeVisible()
  expect(onMade).not.toHaveBeenCalled()
})

test("Ark's codes in plain words", () => {
  expect(plain("QuotaExceeded: The request has exceeded the quota.")?.title).toBe(
    "A quota or rate limit was reached",
  )
  expect(plain("key video-seedance: HTTP 401 AuthenticationError: invalid")?.title).toBe(
    "The provider refused the key",
  )
  expect(
    plain("InvalidParameter: the image size 120x120 is out of range for first_frame")?.title,
  ).toBe("The image's size or ratio is out of range")
  expect(plain("OutputAudioSensitiveContentDetected.PolicyViolation: audio")?.title).toBe(
    "The sound track was refused",
  )
  expect(plain("the task expired")).toBeUndefined()
})

test("several first frames are refused with a message that asks for one", async () => {
  serve(link("doubao-seedance-2-5-260628"))
  open()
  const input = await screen.findByLabelText("First frame (optional)")
  expect(input).not.toHaveAttribute("multiple")
  const a = new File(["a"], "a.png", { type: "image/png" })
  const b = new File(["b"], "b.png", { type: "image/png" })
  fireEvent.change(input, { target: { files: [a, b] } })

  expect(await screen.findByText("Choose one image.")).toBeVisible()
})
