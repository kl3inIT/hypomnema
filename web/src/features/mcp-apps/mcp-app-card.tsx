import { AppWindow } from "lucide-react"

import { callMcpAppTool } from "@/api/generated/sdk.gen"
import type { McpAppCard } from "@/api/generated/types.gen"
import { PanelErrorBoundary } from "@/components/panel-error-boundary"
import { Skeleton } from "@/components/ui/skeleton"
import { problemOf } from "@/lib/server-error"

import { AppFrame } from "./mcp-app-frame"
import { firstAppHeight, useMCPApp } from "./mcp-app-state"

// MCPAppView is the app of an MCP server's tool a Bot called, in its chat (issue #1772, decision 19): the tool's
// title and server over its page, live in a sandboxed frame at the chat's width, as tall as the page asks within its
// bounds. It is read from what the control plane kept, so a reload or the chat opened again shows it as it was.
export function MCPAppView({ chat, card }: { chat: string; card: McpAppCard }) {
  return (
    <PanelErrorBoundary name={card.title} resetKey={card.id}>
      <MCPAppViewInner chat={chat} card={card} />
    </PanelErrorBoundary>
  )
}

function MCPAppViewInner({ chat, card }: { chat: string; card: McpAppCard }) {
  const app = useMCPApp(chat, card.id)
  const showBorder = app.data?.prefers_border !== false

  return (
    <div className="pb-4">
      <section
        aria-label={`App: ${card.title}`}
        className={
          showBorder
            ? "w-full min-w-0 overflow-hidden rounded-xl border bg-card shadow-xs"
            : "w-full min-w-0 overflow-hidden rounded-xl bg-card"
        }
      >
        <header className="flex min-w-0 items-center gap-2 border-b px-3 py-2">
          <AppWindow className="size-4 shrink-0 text-icon-muted" aria-hidden="true" />
          <span className="truncate text-sm font-medium text-foreground">{card.title}</span>
          <span className="truncate text-xs text-muted-foreground">
            {card.server} · {card.tool}
          </span>
        </header>
        {app.data ? (
          <AppFrame
            key={app.data.id}
            app={app.data}
            callTool={async (name, args) =>
              (
                await callMcpAppTool({
                  path: { chat_id: chat, mcp_app_id: card.id },
                  body: { name, arguments: args },
                })
              ).data
            }
          />
        ) : app.error ? (
          <p role="alert" className="p-3 text-sm text-muted-foreground">
            {problemOf(app.error).message}
          </p>
        ) : (
          <div className="flex p-3" style={{ height: firstAppHeight }}>
            <Skeleton style={{ flex: 1 }} />
          </div>
        )}
      </section>
    </div>
  )
}
