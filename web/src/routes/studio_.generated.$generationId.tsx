import { createFileRoute } from "@tanstack/react-router"

import { AppSidebar } from "@/features/shell/app-shell"
import { StudioGeneratedScreen } from "@/features/studio/studio-item-screen"

export const Route = createFileRoute("/studio_/generated/$generationId")({
  component: StudioGeneratedRoute,
})

function StudioGeneratedRoute() {
  const { generationId } = Route.useParams()

  return (
    <>
      <AppSidebar />
      <StudioGeneratedScreen key={generationId} id={generationId} />
    </>
  )
}
