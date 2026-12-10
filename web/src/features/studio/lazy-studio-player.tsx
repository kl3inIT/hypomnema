import { lazy, Suspense, type ComponentProps } from "react"

import { PanelErrorBoundary } from "@/components/panel-error-boundary"
import { Spinner } from "@/components/ui/spinner"

import type { StudioPlayer } from "./studio-player"

// media-chrome is loaded only when a video plays, as the PDF reader is (../preview/lazy-pdf-view.tsx): every view
// reaches the player through LazyStudioPlayer, never through a static import of studio-player.
const Player = lazy(() =>
  import("./studio-player").then((module) => ({ default: module.StudioPlayer })),
)

export function LazyStudioPlayer(props: ComponentProps<typeof StudioPlayer>) {
  return (
    <PanelErrorBoundary name="Video player">
      <Suspense fallback={<Spinner />}>
        <Player {...props} />
      </Suspense>
    </PanelErrorBoundary>
  )
}
