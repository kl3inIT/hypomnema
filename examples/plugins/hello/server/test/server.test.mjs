import assert from "node:assert/strict"
import { spawn } from "node:child_process"
import { once } from "node:events"
import { request } from "node:http"
import { after, before, test } from "node:test"
import { createInterface } from "node:readline"
import { fileURLToPath } from "node:url"
import { Script } from "node:vm"

import { Client, StreamableHTTPClientTransport } from "@modelcontextprotocol/client"

let server
let url

before(async () => {
  server = spawn(process.execPath, [fileURLToPath(new URL("../server.mjs", import.meta.url))], {
    env: { ...process.env, PORT: "0", HOST: "127.0.0.1" },
    stdio: ["ignore", "pipe", "inherit"],
  })
  const [line] = await once(createInterface(server.stdout), "line")
  url = new URL(line.replace("listening on ", ""))
})

after(async () => {
  server.kill()
  await once(server, "exit")
})

// Both ways of speaking MCP over HTTP: the 2025 handshake and the stateless 2026-07-28.
for (const mode of ["legacy", { pin: "2026-07-28" }]) {
  const era = mode === "legacy" ? "2025" : "2026-07-28"

  test(`${era}: the tools declare the page and the entrypoint, and both answer`, async (t) => {
    const client = new Client({ name: "test", version: "1" }, { versionNegotiation: { mode } })
    await client.connect(new StreamableHTTPClientTransport(url))
    t.after(() => client.close())

    const tools = Object.fromEntries((await client.listTools()).tools.map((x) => [x.name, x]))
    assert.deepEqual(Object.keys(tools).sort(), ["open_hello", "say_hello"])

    const open = tools.open_hello
    assert.equal(open.title, "Hello")
    assert.equal(open.annotations.readOnlyHint, true)
    assert.equal(open.inputSchema.required, undefined, "an entrypoint's tool accepts {}")
    assert.equal(open._meta.ui.resourceUri, "ui://hello/page.html")
    assert.deepEqual(open._meta.ui.entrypoints, [{ type: "global" }])
    assert.deepEqual(open._meta["openai/ui"].entrypoints, [{ type: "global" }])

    assert.deepEqual(tools.say_hello._meta.ui.visibility, ["app"])
    assert.equal(tools.say_hello.annotations.readOnlyHint, true)

    for (let i = 0; i < 2; i++) {
      const opened = await client.callTool({ name: "open_hello", arguments: {} })
      assert.equal(opened.structuredContent.message, "Hello from the plugin's server.")
    }

    const said = await client.callTool({ name: "say_hello", arguments: { name: "Ada" } })
    assert.equal(said.structuredContent.message, "Hello, Ada!")
    assert.deepEqual(said.content, [{ type: "text", text: "Hello, Ada!" }])

    const unnamed = await client.callTool({ name: "say_hello", arguments: {} })
    assert.equal(unnamed.structuredContent.message, "Hello, stranger!")

    const [content] = (await client.readResource({ uri: "ui://hello/page.html" })).contents
    assert.equal(content.mimeType, "text/html;profile=mcp-app")
    assert.equal(content._meta.ui.csp, undefined, "the page asks for no origin")
    assert.doesNotMatch(content.text, /https?:\/\/|\ssrc=|\shref=|@import|url\(/i, "the page loads nothing")
    new Script(content.text.match(/<script>([\s\S]*)<\/script>/)[1]) // throws on a syntax error
  })
}

async function status(headers) {
  const req = request(url, { method: "POST", headers })
  req.end("{}")
  const [res] = await once(req, "response")
  res.resume()
  return res.statusCode
}

test("a request under a host name it does not know is refused", async () => {
  assert.equal(await status({ host: "rebound.example" }), 403)
})

// A host that sends no Origin is served: every call above is one.
test("a request from a web page of another origin is refused", async () => {
  assert.equal(await status({ origin: "https://other.example" }), 403)
  assert.equal(await status({ origin: "null" }), 403)
  assert.notEqual(await status({ origin: "http://localhost:3000" }), 403)
})
