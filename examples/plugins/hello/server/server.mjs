// The hello plugin's MCP server: Streamable HTTP at /mcp, with one page (page.html).
import { readFileSync } from "node:fs"
import { createServer } from "node:http"

import { hostHeaderValidation, originValidation, toNodeHandler } from "@modelcontextprotocol/node"
import {
  createMcpHandler,
  localhostAllowedHostnames,
  localhostAllowedOrigins,
  McpServer,
} from "@modelcontextprotocol/server"
import * as z from "zod"

const pageURI = "ui://hello/page.html"
const pageType = "text/html;profile=mcp-app" // the MIME type of an MCP App's page
const pageMeta = { ui: { prefersBorder: true } }
const page = readFileSync(new URL("page.html", import.meta.url), "utf8")

// Neither tool reads or writes anything but its own arguments and the clock.
const annotations = {
  readOnlyHint: true,
  destructiveHint: false,
  idempotentHint: true,
  openWorldHint: false,
}

// "global": the user may open the page from the host's own UI, which calls the tool with {}. From the MCP Apps
// draft (specification/draft/apps.mdx, "Entrypoints"); "openai/ui" is the earlier key for the same list.
const entrypoints = [{ type: "global" }]

function greeting(message) {
  const result = { message, time: new Date().toISOString() }

  return { content: [{ type: "text", text: message }], structuredContent: result }
}

function helloServer() {
  const server = new McpServer({ name: "hello", version: "1.0.0" })

  server.registerResource(
    "hello-page",
    pageURI,
    { title: "Hello page", mimeType: pageType, _meta: pageMeta },
    () => ({ contents: [{ uri: pageURI, mimeType: pageType, text: page, _meta: pageMeta }] }),
  )

  server.registerTool(
    "open_hello",
    {
      title: "Hello",
      description: "Say hello and show the hello page. Changes nothing.",
      inputSchema: z.object({}),
      annotations,
      _meta: {
        ui: { resourceUri: pageURI, entrypoints },
        "openai/ui": { entrypoints },
      },
    },
    () => greeting("Hello from the plugin's server."),
  )

  server.registerTool(
    "say_hello",
    {
      title: "Say hello",
      description: "Greet a name. The hello page's button calls it. Changes nothing.",
      inputSchema: z.object({ name: z.string().max(80).optional() }),
      annotations,
      _meta: { ui: { visibility: ["app"] } }, // for the page only, not for the model
    },
    ({ name }) => greeting(`Hello, ${name?.trim() || "stranger"}!`),
  )

  return server
}

// A request is served only under a host name we know, so a web page cannot reach a local server by DNS rebinding.
// A web page of another origin is refused too; a host that is not a browser sends no Origin and passes.
// Behind a reverse proxy, name its public host in ALLOWED_HOSTS.
const allowedHosts = process.env.ALLOWED_HOSTS?.split(",").map((h) => h.trim()) ?? []
const validHost = hostHeaderValidation([...localhostAllowedHostnames(), ...allowedHosts])
const validOrigin = originValidation([...localhostAllowedOrigins(), ...allowedHosts])
const mcp = toNodeHandler(createMcpHandler(helloServer))

const http = createServer((req, res) => {
  if (!validHost(req, res) || !validOrigin(req, res)) return

  if (new URL(req.url, "http://localhost").pathname !== "/mcp") {
    res.writeHead(404).end()
    return
  }

  void mcp(req, res)
})

http.listen(Number(process.env.PORT ?? 3001), process.env.HOST ?? "127.0.0.1", () => {
  const { address, port } = http.address()
  const host = address.includes(":") ? `[${address}]` : address
  console.log(`listening on http://${host}:${port}/mcp`)
})

for (const signal of ["SIGINT", "SIGTERM"]) {
  process.on(signal, () => {
    http.close(() => process.exit(0))
    http.closeAllConnections()
  })
}
