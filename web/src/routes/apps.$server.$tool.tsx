import { createFileRoute } from "@tanstack/react-router"

import { AppScreen } from "@/features/mcp-apps/app-screen"
import { AppSidebar } from "@/features/shell/app-shell"

export const Route = createFileRoute("/apps/$server/$tool")({ component: AppRoute })

function AppRoute() {
  const { server, tool } = Route.useParams()

  return (
    <>
      <AppSidebar />
      <AppScreen key={`${server}/${tool}`} server={server} tool={tool} />
    </>
  )
}
