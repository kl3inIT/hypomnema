// The HTTPS in front of the control plane for the Windows smoke test, as a reverse proxy is on a server: it ends
// TLS and passes each request and WebSocket to the control plane's plain HTTP with X-Forwarded-Proto and
// X-Forwarded-For, which internal/controlplane/clientapi/session.go reads. Usage:
//   node front.mjs <server.pfx> <pfx passphrase> <port> <upstream port>
import { readFileSync } from "node:fs";
import { request } from "node:http";
import { createServer } from "node:https";
import { connect } from "node:net";

const [pfx, passphrase, port, upstream] = process.argv.slice(2);

const forwarded = (req) => ({
  ...req.headers,
  "x-forwarded-proto": "https",
  "x-forwarded-for": req.socket.remoteAddress,
});

const server = createServer({ pfx: readFileSync(pfx), passphrase }, (req, res) => {
  const out = request(
    { host: "127.0.0.1", port: Number(upstream), method: req.method, path: req.url, headers: forwarded(req) },
    (answer) => {
      res.writeHead(answer.statusCode, answer.rawHeaders);
      answer.pipe(res);
    },
  );
  out.on("error", (error) => {
    res.writeHead(502);
    res.end(String(error.message));
  });
  req.pipe(out);
});

server.on("upgrade", (req, socket, head) => {
  const out = connect(Number(upstream), "127.0.0.1", () => {
    const headers = Object.entries(forwarded(req)).flatMap(([name, value]) =>
      (Array.isArray(value) ? value : [value]).map((one) => `${name}: ${one}\r\n`),
    );
    out.write(`${req.method} ${req.url} HTTP/1.1\r\n${headers.join("")}\r\n`);
    out.write(head);
    out.pipe(socket);
    socket.pipe(out);
  });
  out.on("error", () => socket.destroy());
  socket.on("error", () => out.destroy());
});

server.listen(Number(port), "127.0.0.1", () => console.log(`listening on ${port}`));
