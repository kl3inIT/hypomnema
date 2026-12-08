"""A stand-in for the control plane in the macOS CI job (issue #2316): it answers the Client API routes the app
calls, as internal/controlplane/clientapi/session.go does over plain HTTP, and serves pages that say whether the
request carried the session cookie the app set: the root, and the GitHub App's page and install callback
(internal/controlplane/clientapi/githubapp.go). The root page's "Expire the session" link makes the server stop
taking the session until the next sign-in, as a session the control plane revoked or timed out.

Usage: python3 stub-server.py PORT USERNAME PASSWORD
"""

import json
import sys
import socketserver
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

PORT, USERNAME, PASSWORD = int(sys.argv[1]), sys.argv[2], sys.argv[3]
SECRET = "stub-session-secret"
COOKIE = "hypomnema_session"
expired = False


class Handler(BaseHTTPRequestHandler):
    def signed_in(self):
        cookies = [c.strip() for c in self.headers.get("Cookie", "").split(";")]
        return not expired and f"{COOKIE}={SECRET}" in cookies

    def send(self, status, body=b"", content_type="application/json", headers=()):
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        if body:
            self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def error(self, status, code, message):
        self.send(status, json.dumps({"code": code, "message": message}).encode())

    def do_POST(self):
        global expired
        if self.path != "/api/v1/session":
            return self.error(404, "not_found", "no such route")
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))) or b"{}")
        if body != {"username": USERNAME, "password": PASSWORD}:
            return self.error(401, "unauthorized", "wrong user name or password")
        expired = False
        cookie = f"{COOKIE}={SECRET}; Path=/; Expires=Fri, 01 Jan 2100 00:00:00 GMT; HttpOnly; SameSite=Lax"
        self.send(204, headers=[("Set-Cookie", cookie)])

    def do_DELETE(self):
        self.send(204, headers=[("Set-Cookie", f"{COOKIE}=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax")])

    def do_GET(self):
        global expired
        url = urlparse(self.path)
        if url.path == "/test/expire":
            expired = True
            return self.send(303, headers=[("Location", "/")])
        if url.path == "/api/v1/integrations/github/app/installed":
            # GitHub's return after an install; the real handler reads the installations and redirects to the page.
            if not self.signed_in():
                return self.error(401, "unauthorized", "sign in")
            return self.send(303, headers=[("Location", "/api/v1/integrations/github/app/setup?done=installed")])
        if url.path == "/api/v1/integrations/github/app/setup":
            if not self.signed_in():
                return self.error(401, "unauthorized", "sign in")
            done = parse_qs(url.query).get("done") == ["installed"]
            title = f"Installed, signed in as {USERNAME}" if done else f"GitHub App page, signed in as {USERNAME}"
            page = f"""<!doctype html><html><head><title>GitHub App</title></head><body><h1>{title}</h1>
<p><a href="/api/v1/integrations/github/app/installed?installation_id=1&setup_action=install"
>Install it on repositories, or change which</a>
</p></body></html>"""
            return self.send(200, page.encode(), "text/html; charset=utf-8")
        if self.path == "/api/v1/me":
            if not self.signed_in():
                return self.error(401, "unauthorized", "sign in")
            return self.send(200, json.dumps({"id": "u1", "name": USERNAME, "kind": "owner"}).encode())
        if self.path != "/":
            return self.error(404, "not_found", "no such page")
        who = f"Signed in as {USERNAME}" if self.signed_in() else "Not signed in"
        page = f"""<!doctype html><html><head><title>Hypomnema</title>
<style>body{{font:16px -apple-system,sans-serif;margin:48px;color:#1d1d1f}}h1{{font-size:28px}}</style></head>
<body><h1>{who}</h1><p>The stand-in control plane of the macOS CI job.</p>
<p><a href="https://example.com/">An external link</a></p>
<p><a href="/test/expire">Expire the session</a></p></body></html>"""
        self.send(200, page.encode(), "text/html; charset=utf-8")

    def log_message(self, format, *args):
        sys.stderr.write("stub: " + format % args + "\n")


class Server(ThreadingHTTPServer):
    # HTTPServer.server_bind resolves the host's name, which makes macOS ask whether Python may find devices on
    # the local network and covers the screen in the CI pictures.
    def server_bind(self):
        socketserver.TCPServer.server_bind(self)
        self.server_name, self.server_port = "127.0.0.1", self.server_address[1]


Server(("127.0.0.1", PORT), Handler).serve_forever()
