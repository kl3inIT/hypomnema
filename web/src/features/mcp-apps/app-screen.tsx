import { AppWindow, RotateCw } from "lucide-react"

import { callMcpAppViewTool } from "@/api/generated/sdk.gen"
import type { McpAppEntryName, McpAppView } from "@/api/generated/types.gen"
import { PageHeader } from "@/components/page-header"
import { PanelErrorBoundary } from "@/components/panel-error-boundary"
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { ApprovalCard } from "@/features/approvals/approval-card"
import { errorText } from "@/lib/server-error"

import { AppFrame } from "./mcp-app-frame"
import { useAppEntries, useOpenApp, useOpenedApp, useOwnApprovals } from "./use-app-entries"

// AppScreen is a page of an MCP server the owner opened from the menu (issue #3081), at full size, in no chat. The
// address alone never opens it: a reload shows what was kept, or offers to open. Its server's name stays above it,
// and a call of the owner's that asks shows its card between the two, since no chat would.
export function AppScreen({ server, tool }: McpAppEntryName) {
  const entries = useAppEntries()
  const open = useOpenApp({ server, tool })
  const { isOpening, opened } = useOpenedApp({ server, tool })
  const cards = useOwnApprovals(server)

  const view = isOpening ? undefined : opened.data?.view
  const listed = entries.data?.find((e) => e.server === server && e.tool === tool)
  const title = view?.title ?? listed?.title ?? tool

  return (
    <main className="flex h-full min-w-0 flex-1 flex-col">
      <PageHeader title={<bdi>{title}</bdi>}>
        <span className="min-w-0 truncate text-xs text-muted-foreground">from mcp:{server}</span>
        {view && (
          <div className="ms-auto shrink-0">
            <Button variant="outline" size="sm" onClick={open}>
              <RotateCw data-icon="inline-start" />
              Open again
            </Button>
          </div>
        )}
      </PageHeader>
      {cards.length > 0 && (
        <div className="flex max-h-3/5 shrink-0 flex-col gap-3 overflow-y-auto border-t p-3 sm:px-5">
          {cards.map((approval) => (
            <ApprovalCard key={approval.id} approval={approval} />
          ))}
        </div>
      )}
      {view ? (
        <PanelErrorBoundary name={title} resetKey={view.id}>
          <Page key={`${view.id} ${view.opened_at}`} view={view} />
        </PanelErrorBoundary>
      ) : isOpening || opened.isPending ? (
        <output className="flex flex-1 items-center justify-center gap-2 p-6 text-sm text-muted-foreground">
          <Spinner aria-hidden />
          {!isOpening
            ? "Loading…"
            : cards.length > 0
              ? "Waiting for your approval above."
              : `Asking mcp:${server}…`}
        </output>
      ) : (
        <NotOpen
          title={title}
          server={server}
          tool={tool}
          waiting={opened.data?.waiting}
          error={opened.error ? errorText(opened.error) : opened.data?.error}
          open={open}
        />
      )}
    </main>
  )
}

function Page({ view }: { view: McpAppView }) {
  return (
    <section aria-label={`App: ${view.title}`} className="min-h-0 flex-1 border-t">
      <AppFrame
        fill
        app={view}
        callTool={async (name, args) =>
          (
            await callMcpAppViewTool({
              path: { mcp_app_view_id: view.id },
              body: { name, arguments: args },
            })
          ).data
        }
      />
    </section>
  )
}

function NotOpen({
  title,
  server,
  tool,
  waiting = false,
  error,
  open,
}: McpAppEntryName & {
  title: string
  waiting?: boolean
  error?: string
  open: () => void
}) {
  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <AppWindow />
        </EmptyMedia>
        <EmptyTitle>
          <bdi>{title}</bdi>{" "}
          {waiting ? "waits for your approval" : error ? "did not open" : "is not open"}
        </EmptyTitle>
        <EmptyDescription role={error ? "alert" : undefined}>
          {error ?? `Opening it calls ${tool} on mcp:${server}.`}
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Button onClick={open}>{error ? "Try again" : "Open"}</Button>
      </EmptyContent>
    </Empty>
  )
}
