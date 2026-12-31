# Hello plugin

The smallest plugin with a page of its own: a greeting from a remote MCP server, in the
[Agent Plugins 1.0.0](https://github.com/agentplugins/agent-plugins-spec/blob/main/spec/1.0.0.md) format, with an
[MCP Apps](https://github.com/modelcontextprotocol/ext-apps) page. Copy this folder into a repository of your own and
change it: it uses nothing outside itself.

## Files

| File | What it is for |
|---|---|
| `plugin.json` | The package's manifest |
| `mcp.json` | Where its MCP server is (`streamable-http` only). Change the address to where you host it |
| `skills/hello/SKILL.md` | Tells an agent when to use the plugin |
| `server/server.mjs` | The server: the page as a `ui://` resource, `open_hello` and `say_hello` |
| `server/page.html` | The page: speaks the MCP Apps bridge by hand and loads nothing |
| `server/test/` | Calls the server over HTTP, and checks the package against the 1.0.0 schemas and rules |

`open_hello` takes no arguments, changes nothing, and declares a `global` entrypoint: a host may offer the page in its
own UI and open it without a model's call. `say_hello` is what the page's button calls; only the page sees it.
Entrypoints are in the **draft** of MCP Apps (`specification/draft/apps.mdx`, "Entrypoints"), not in the 2026-01-26
version, so a host may ignore them. They are declared under `_meta.ui` and, for hosts that read OpenAI's earlier key,
under `_meta["openai/ui"]`.

## Run

Node 22.12 or later.

```sh
cd server
npm ci
npm start        # listening on http://127.0.0.1:3001/mcp
npm test
```

| Variable | Meaning | Default |
|---|---|---|
| `PORT` | Port; `0` takes a free one, named on the first line printed | `3001` |
| `HOST` | Address to listen on | `127.0.0.1` |
| `ALLOWED_HOSTS` | Host names to answer besides this machine's, as `Host` and as a browser's `Origin`, comma-separated | none |

## Use it from Hypomnema

Hypomnema connects only to a public HTTPS address, so the server has to be hosted to be used: put it behind a reverse
proxy that ends TLS, set `ALLOWED_HOSTS` to the public host name, and write `https://<host>/mcp` in `mcp.json`. The
server asks for no credential and keeps nothing.

Once it is connected (Settings, Integrations, MCP servers), the page is in the web client's menu under
**Apps from MCP servers**, with the name you gave the server. Pressing it calls `open_hello` with `{}` and shows the
page; a reload shows the same answer without calling again. The page's button calls `say_hello` as you, under the
answer you set for that tool: when that is "ask", the approval card stands above the page.

## In a test

A test of a host starts the server as a process and speaks to it over HTTP; it imports nothing from here. After
`npm ci`, run `node server.mjs` with `PORT=0` and read the address from the line `listening on <url>`. A host that
takes HTTPS only is given a TLS server of the test's own that forwards to that address and sends the address as `Host`.
