import type { CallToolResult } from "@modelcontextprotocol/client"
import type { AppBridge } from "@modelcontextprotocol/ext-apps/app-bridge"
import { useEffect, useRef, useState } from "react"

import type { McpApp, McpAppToolResult } from "@/api/generated/types.gen"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"

import { connectApp, hostContext } from "./mcp-app-bridge"
import { appSandbox, firstAppHeight } from "./mcp-app-state"

// FramedApp is what a page's frame needs of an app, of a chat or opened from the menu.
type FramedApp = Pick<McpApp, "title" | "frame_url" | "csp" | "tool_input" | "tool_result">

// theme is the web client's theme as drawn, which the page is told to follow (apps.mdx "Theming").
function theme(): "light" | "dark" {
  return document.documentElement.classList.contains("dark") ? "dark" : "light"
}

// AppFrame is the page in its frame. Its address is the one first read: the bridge is connected, then the frame
// loads it, once; an address read again later does not reload the page.
// callTool runs a tool of the page's server through the control plane. fill gives the page the whole of its container,
// for a page of its own; without it the frame is as tall as the page asks.
export function AppFrame({
  app: read,
  callTool: call,
  fill = false,
}: {
  app: FramedApp
  callTool: (name: string, args: Record<string, unknown>) => Promise<McpAppToolResult>
  fill?: boolean
}) {
  const [app] = useState(read)
  const [callTool] = useState(() => call)
  const frame = useRef<HTMLIFrameElement>(null)
  const [height, setHeight] = useState(firstAppHeight)
  const [failed, setFailed] = useState<string>()
  const [link, setLink] = useState<{ url: string; answer: (open: boolean) => void }>()

  useEffect(() => {
    const el = frame.current
    if (!el) return

    let closed = false
    let bridge: AppBridge | undefined

    // What the page is told when the theme or the chat's width changes, as LibreChat's useAppBridge observes them.
    const themes = new MutationObserver(
      () => void bridge?.sendHostContextChange({ theme: theme() }),
    )
    const widths = new ResizeObserver(() => {
      const { containerDimensions } = hostContext(theme(), el.getBoundingClientRect(), fill)
      void bridge?.sendHostContextChange({ containerDimensions })
    })

    connectApp(el, {
      input: app.tool_input,
      result: app.tool_result as CallToolResult,
      csp: {
        connectDomains: app.csp.connect_domains,
        resourceDomains: app.csp.resource_domains,
        frameDomains: app.csp.frame_domains,
        baseUriDomains: app.csp.base_uri_domains,
      },
      theme: theme(),
      fill,
      callTool: async (name, args) => {
        const data = await callTool(name, args)

        return data.error !== undefined
          ? { content: [{ type: "text", text: data.error }], isError: true }
          : ((data.result ?? { content: [] }) as CallToolResult)
      },
      openLink: (url) => new Promise((answer) => setLink({ url, answer })),
      onHeight: (h) => {
        if (!closed) setHeight(h)
      },
    })
      .then((b) => {
        if (closed) return void b.close()

        bridge = b
        themes.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] })
        widths.observe(el)
        el.src = new URL(app.frame_url, window.location.origin).href
      })
      .catch((error: unknown) => {
        if (!closed) setFailed(error instanceof Error ? error.message : String(error))
      })

    return () => {
      closed = true
      themes.disconnect()
      widths.disconnect()
      void bridge?.close()
    }
  }, [app, callTool, fill])

  if (failed) {
    return (
      <p role="alert" className="p-3 text-sm text-muted-foreground">
        The app could not start: {failed}
      </p>
    )
  }

  return (
    <>
      <iframe
        ref={frame}
        title={app.title}
        sandbox={appSandbox}
        referrerPolicy="no-referrer"
        style={{ height: fill ? "100%" : height }}
        className="block w-full border-0"
      />
      <AlertDialog
        open={link !== undefined}
        onOpenChange={(open) => {
          if (!open) {
            link?.answer(false)
            setLink(undefined)
          }
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Open external link?</AlertDialogTitle>
            <AlertDialogDescription>
              The app {app.title} asks to open this page in a new tab:
            </AlertDialogDescription>
          </AlertDialogHeader>
          <p className="font-mono text-xs break-all text-foreground">{link?.url}</p>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => {
                if (!link) return
                window.open(link.url, "_blank", "noopener,noreferrer")
                link.answer(true)
                setLink(undefined)
              }}
            >
              Open link
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
