import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
  useParams,
} from "@tanstack/react-router"
import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"

import type { StudioItem, VideoGeneration } from "@/api/generated/types.gen"
import { SidebarProvider } from "@/components/ui/sidebar"

import { GeneratedView } from "./generated-view"
import { StudioScreen } from "./studio-screen"

// The Studio's kind "generated" (issue #2474, row 7): its card in the library, and its page that plays the video,
// says a job still at the provider is queued or running, and says why one failed.

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const made: StudioItem = {
  kind: "generated",
  id: "vgen_made",
  title: "A cat surfing at sunset",
  bot: "Atlas",
  created_at: "2026-12-09T09:00:00Z",
  length_ms: 5000,
  state: "succeeded",
  model: "ep-20261026142005-2gr72",
  thumbnail: "/api/v1/video/generations/vgen_made/thumbnail.jpg",
}

const failed: StudioItem = {
  kind: "generated",
  id: "vgen_failed",
  title: "A crowd at a concert",
  bot: "owner",
  created_at: "2026-12-09T08:00:00Z",
  length_ms: 0,
  state: "failed",
  model: "ep-20261026142005-2gr72",
  error: "OutputVideoSensitiveContentDetected: the video may contain sensitive content",
}

function generation(more: Partial<VideoGeneration> = {}): VideoGeneration {
  return {
    id: "vgen_made",
    state: "succeeded",
    provider: "seedance",
    model: "ep-20261026142005-2gr72",
    prompt: "A cat surfing at sunset",
    duration: 5,
    resolution: "720p",
    ratio: "16:9",
    images: [],
    task_id: "cgt-1",
    requested_by: "owner",
    poll_failures: 0,
    expires_at: "2026-12-11T09:00:00Z",
    completion_tokens: 108900,
    video_seconds: 5,
    video_resolution: "720p",
    video_ratio: "16:9",
    file_bytes: 2_400_000,
    thumbnail: true,
    created_at: "2026-12-09T09:00:00Z",
    updated_at: "2026-12-09T09:02:36Z",
    finished_at: "2026-12-09T09:02:36Z",
    ...more,
  }
}

function serve(answer: (path: string, query: URLSearchParams) => Response) {
  const asked: string[] = []
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = new URL((input as Request).url)
    const path = url.pathname.replace("/api/v1", "")
    asked.push(`${path}?${url.searchParams.toString()}`)

    return answer(path, url.searchParams)
  })

  return asked
}

function renderAt(path: string) {
  const root = createRootRoute({ component: () => <Outlet /> })
  const studio = createRoute({
    getParentRoute: () => root,
    path: "/studio",
    component: StudioScreen,
  })
  const page = createRoute({
    getParentRoute: () => root,
    path: "/studio/generated/$generationId",
    component: function Page() {
      return <GeneratedView id={useParams({ strict: false }).generationId ?? ""} />
    },
  })
  const router = createRouter({
    routeTree: root.addChildren([studio, page]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })

  render(
    <QueryClientProvider client={client}>
      <SidebarProvider>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )

  return router
}

test("a generated video's card shows its first frame, prompt, model, length and state, and opens its page", async () => {
  const user = userEvent.setup()
  serve((path) =>
    path === "/video/generations/vgen_made" ? json(generation()) : json({ data: [made, failed] }),
  )
  const router = renderAt("/studio")

  const card = await screen.findByRole("article", { name: "A cat surfing at sunset" })
  expect(card).toHaveTextContent("Generated")
  expect(card).toHaveTextContent("Ready")
  expect(card).toHaveTextContent("0:05")
  expect(card).toHaveTextContent("ep-20261026142005-2gr72")
  expect(card).toHaveTextContent("Atlas")
  expect(card.querySelector("img")).toHaveAttribute(
    "src",
    "/api/v1/video/generations/vgen_made/thumbnail.jpg",
  )

  const broken = screen.getByRole("article", { name: "A crowd at a concert" })
  expect(broken).toHaveTextContent("Failed")
  // Ark's code in plain words (issue #2505, row 6), its answer kept on hover.
  expect(broken).toHaveTextContent("Moderation refused the video")
  expect(within(broken).getByTitle(/the video may contain sensitive content/)).toBeVisible()

  await user.click(within(card).getByRole("link", { name: "A cat surfing at sunset" }))
  expect(router.state.location.pathname).toBe("/studio/generated/vgen_made")
})

test("the Studio table view shows a generated video's model and failure error", async () => {
  const user = userEvent.setup()
  serve(() => json({ data: [made, failed] }))
  renderAt("/studio")

  try {
    await screen.findByRole("article", { name: "A cat surfing at sunset" })
    await user.click(screen.getByRole("button", { name: "Table" }))

    const rows = screen.getAllByTestId("studio-item")
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent("A cat surfing at sunset")
    expect(rows[0]).toHaveTextContent("ep-20261026142005-2gr72")
    expect(rows[1]).toHaveTextContent("A crowd at a concert")
    expect(rows[1]).toHaveTextContent("ep-20261026142005-2gr72")
    expect(rows[1]).toHaveTextContent("Moderation refused the video")
  } finally {
    localStorage.clear()
  }
})

test("the kind Generated asks the server for them alone, and says when there are none", async () => {
  const user = userEvent.setup()
  const asked = serve((_, query) => json({ data: query.get("kind") === "generated" ? [] : [made] }))
  renderAt("/studio")

  await screen.findByRole("article", { name: "A cat surfing at sunset" })
  await user.click(screen.getByRole("button", { name: "Generated" }))

  expect(await screen.findByText(/No generated videos yet/)).toBeInTheDocument()
  expect(asked.at(-1)).toContain("kind=generated")
})

test("a video made plays from its MP4, with its first frame and what was asked", async () => {
  serve((path) => (path === "/video/generations/vgen_made" ? json(generation()) : json({}, 404)))
  renderAt("/studio/generated/vgen_made")

  const player = await screen.findByTestId("generated-player")
  expect(player).toHaveAttribute("src", "/api/v1/video/generations/vgen_made/video.mp4")
  expect(player).toHaveAttribute("poster", "/api/v1/video/generations/vgen_made/thumbnail.jpg")
  const details = screen.getByRole("complementary", { name: "Details" })
  expect(details).toHaveTextContent("A cat surfing at sunset")
  expect(details).toHaveTextContent("ep-20261026142005-2gr72")
  expect(details).toHaveTextContent("720p")
  expect(details).toHaveTextContent("0:05")
  expect(screen.getByRole("button", { name: "Download the video" })).toHaveAttribute(
    "href",
    "/api/v1/video/generations/vgen_made/video.mp4",
  )
})

test("a video still at the provider says so, and has no player", async () => {
  serve(() => json(generation({ state: "running", thumbnail: false, video_seconds: undefined })))
  renderAt("/studio/generated/vgen_made")

  expect(await screen.findByRole("alert", { name: "Progress" })).toHaveTextContent(
    /being generated/i,
  )
  expect(screen.queryByTestId("generated-player")).toBeNull()
  expect(screen.queryByRole("button", { name: "Download the video" })).toBeNull()
})

// Issue #2505, row 6: Ark's code in plain words with what to do, and its answer folded below.
test("a video that failed says why", async () => {
  serve(() =>
    json(
      generation({
        state: "failed",
        thumbnail: false,
        error: "OutputVideoSensitiveContentDetected: the video may contain sensitive content",
      }),
    ),
  )
  renderAt("/studio/generated/vgen_made")

  const alert = await screen.findByRole("alert")
  expect(alert).toHaveTextContent("Moderation refused the video")
  expect(alert).toHaveTextContent(/try another seed/i)
  expect(within(alert).getByText("The provider's answer")).toBeVisible()
  expect(alert).toHaveTextContent("the video may contain sensitive content")
  expect(screen.queryByTestId("generated-player")).toBeNull()
})

test("a video that cannot be read says why", async () => {
  serve(() => json({ code: "not_found", message: "no such generated video: vgen_gone" }, 404))
  renderAt("/studio/generated/vgen_gone")

  expect(await screen.findByRole("alert")).toHaveTextContent("no such generated video")
})
