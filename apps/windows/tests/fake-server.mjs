// A stand-in for the control plane's session routes, for the Windows smoke test's second server only: POST /api/v1/session sets
// the session cookie as internal/controlplane/clientapi/session.go does over HTTPS, DELETE ends it, GET /api/v1/me
// answers by it, and every other page says whether the request carried it, as the owner's pages check it.
import { randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { createServer } from "node:https";

const [pfx, passphrase, port] = process.argv.slice(2);
const sessions = new Set();
const COOKIE = "__Host-hypomnema_session";

function cookieOf(req) {
  const cookies = Object.fromEntries(
    (req.headers.cookie ?? "").split(/;\s*/).filter(Boolean).map((pair) => pair.split(/=(.*)/s, 2)),
  );
  return cookies[COOKIE];
}

const signedIn = (req) => sessions.has(cookieOf(req));

createServer({ pfx: readFileSync(pfx), passphrase }, (req, res) => {
  const url = new URL(req.url, "https://localhost");
  // Any session cookie is logged, even another server's, so the smoke test sees one sent where it must not go.
  const carried = /hypomnema_session=/.test(req.headers.cookie ?? "") ? "(cookie)" : "";
  console.log(req.method, url.pathname, signedIn(req) ? "(signed in)" : "", carried);
  if (req.method === "POST" && url.pathname === "/api/v1/session") {
    let body = "";
    req.on("data", (chunk) => (body += chunk));
    req.on("end", () => {
      const { username, password } = JSON.parse(body || "{}");
      if (username !== "owner" || password !== "correct horse") {
        res.writeHead(401, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ code: "unauthorized", message: "wrong name or password" }));
        return;
      }
      const secret = randomBytes(16).toString("hex");
      sessions.add(secret);
      const expires = new Date(Date.now() + 30 * 24 * 3600 * 1000).toUTCString();
      res.writeHead(204, {
        "Set-Cookie": `${COOKIE}=${secret}; Path=/; Expires=${expires}; HttpOnly; Secure; SameSite=Lax`,
      });
      res.end();
    });
    return;
  }
  if (req.method === "DELETE" && url.pathname === "/api/v1/session") {
    sessions.delete(cookieOf(req));
    res.writeHead(204);
    res.end();
    return;
  }
  if (url.pathname === "/api/v1/me") {
    res.writeHead(signedIn(req) ? 200 : 401, { "Content-Type": "application/json" });
    res.end(signedIn(req) ? '{"kind":"owner"}' : '{"code":"unauthorized","message":"sign in"}');
    return;
  }
  const state = signedIn(req) ? "signed in" : "signed out";
  res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
  res.end(
    `<!doctype html><title>Fake Hypomnema</title><h1 id="state">${state}</h1><p id="path">${url.pathname}</p>` +
      `<p><a id="external" href="https://example.com/">An external link</a></p>`,
  );
}).listen(Number(port), "127.0.0.1", () => console.log(`listening on ${port}`));
