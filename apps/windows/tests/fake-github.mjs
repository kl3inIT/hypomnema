// A stand-in for github.com and api.github.com, for the Windows smoke test only: registering the owner's GitHub
// App from its manifest and installing it, as the control plane's pages send the owner through them
// (internal/controlplane/githubapp, the calls internal/controlplane/githubapp/githubapptest answers in Go tests).
// WebView2 and the control plane reach it through its HTTP proxy, which tunnels those two hosts to it and refuses
// every other, so nothing reaches the real GitHub. Usage:
//   node fake-github.mjs <server.pfx> <pfx passphrase> <https port> <proxy port>
import { generateKeyPairSync, randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { createServer as createHttp } from "node:http";
import { createServer } from "node:https";
import { connect } from "node:net";

const [pfx, passphrase, port, proxyPort] = process.argv.slice(2);
const APP_ID = 4242;
const SLUG = "hypomnema-owner";
const INSTALLATION = 77;
const OWNER = "owner-login";
const { privateKey } = generateKeyPairSync("rsa", {
  modulusLength: 2048,
  privateKeyEncoding: { type: "pkcs1", format: "pem" },
  publicKeyEncoding: { type: "spki", format: "pem" },
});
// The manifests posted, by the code GitHub hands back; the last one registered.
const manifests = new Map();
let registered;

const page = (res, title, body) => {
  res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
  res.end(
    `<!doctype html><title>${title}</title><style>body{font:15px system-ui;margin:2rem}` +
      `a.button{display:inline-block;padding:.4rem .9rem;background:#1f883d;color:#fff;border-radius:6px;` +
      `text-decoration:none}</style><p><b>github.com</b> (the smoke test's stand-in)</p>${body}`,
  );
};

const json = (res, status, body) => {
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(body));
};

const escape = (text) => text.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);

function web(req, res, url, body) {
  if (req.method === "POST" && url.pathname === "/settings/apps/new") {
    const manifest = JSON.parse(new URLSearchParams(body).get("manifest") ?? "{}");
    const code = randomBytes(8).toString("hex");
    manifests.set(code, manifest);
    const back = new URL(manifest.redirect_url);
    back.searchParams.set("code", code);
    back.searchParams.set("state", url.searchParams.get("state") ?? "");
    return page(
      res,
      "Create GitHub App",
      `<h1>Create GitHub App for ${OWNER}</h1><p>Permissions: ${escape(Object.keys(manifest.default_permissions ?? {}).join(", "))}</p>` +
        `<a class="button" id="create" href="${escape(back.href)}">Create GitHub App</a>`,
    );
  }
  if (req.method === "GET" && url.pathname === `/apps/${SLUG}/installations/new` && registered) {
    const back = new URL(registered.setup_url);
    back.searchParams.set("installation_id", String(INSTALLATION));
    back.searchParams.set("setup_action", "install");
    return page(
      res,
      `Install ${SLUG}`,
      `<h1>Install ${SLUG}</h1><p>on ${OWNER}/hypomnema</p>` +
        `<a class="button" id="install" href="${escape(back.href)}">Install</a>`,
    );
  }
  res.writeHead(404, { "Content-Type": "text/plain" });
  res.end("not found");
}

function api(req, res, url) {
  const auth = req.headers.authorization ?? "";
  const conversion = url.pathname.match(/^\/app-manifests\/([0-9a-f]+)\/conversions$/);
  if (req.method === "POST" && conversion && manifests.has(conversion[1])) {
    registered = manifests.get(conversion[1]);
    manifests.delete(conversion[1]);
    return json(res, 201, {
      id: APP_ID,
      slug: SLUG,
      html_url: `https://github.com/apps/${SLUG}`,
      owner: { login: OWNER, id: 164090677 },
      pem: privateKey,
      webhook_secret: randomBytes(16).toString("hex"),
    });
  }
  if (req.method === "GET" && url.pathname.startsWith("/users/")) return json(res, 200, { id: 4343 });
  if (req.method === "GET" && url.pathname === "/app/installations" && auth.startsWith("Bearer ey")) {
    return json(res, 200, [{ id: INSTALLATION, account: { login: OWNER } }]);
  }
  if (req.method === "POST" && url.pathname === `/app/installations/${INSTALLATION}/access_tokens`) {
    return json(res, 201, { token: "ghs_smoke", expires_at: new Date(Date.now() + 3600_000).toISOString() });
  }
  if (req.method === "GET" && url.pathname === "/installation/repositories" && auth.includes("ghs_smoke")) {
    return json(res, 200, { repositories: [{ id: 1001, full_name: `${OWNER}/hypomnema` }] });
  }
  json(res, 404, { message: "Not Found" });
}

createServer({ pfx: readFileSync(pfx), passphrase }, (req, res) => {
  let body = "";
  req.on("data", (chunk) => (body += chunk));
  req.on("end", () => {
    const host = (req.headers.host ?? "").replace(/:\d+$/, "");
    const url = new URL(req.url, `https://${host}`);
    console.log(req.method, host, url.pathname);
    if (host === "github.com") web(req, res, url, body);
    else if (host === "api.github.com") api(req, res, url);
    else json(res, 421, { message: "not GitHub" });
  });
}).listen(Number(port), "127.0.0.1", () => {
  const proxy = createHttp((req, res) => {
    res.writeHead(403);
    res.end();
  });
  proxy.on("connect", (req, socket, head) => {
    if (!["github.com:443", "api.github.com:443"].includes(req.url)) {
      socket.end("HTTP/1.1 403 Forbidden\r\n\r\n");
      return;
    }
    const out = connect(Number(port), "127.0.0.1", () => {
      socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      out.write(head);
      out.pipe(socket);
      socket.pipe(out);
    });
    out.on("error", () => socket.destroy());
    socket.on("error", () => out.destroy());
  });
  proxy.listen(Number(proxyPort), "127.0.0.1", () => console.log(`listening on ${port} and ${proxyPort}`));
});
