# Windows app

- Native owns the Connection window (`ui/`: tabs Connection, Servers, About, after OpenClaw's Mac
  `ConnectionWindow.swift`), the saved servers and their sessions in the Windows credential store and the WebView2
  cookie, with every request to another port or scheme of the server's host refused so the cookie reaches its
  exact origin alone (`src/session.rs`, `src/webview2.rs`), the link policy (`src/navigation.rs`), the tray (the Node's
  rows, update notice/action, Open, Connection…, Check for Updates…, Quit), and in-app updates through the Tauri
  updater plugin (`src/updates.rs`, `latest.json` on the fixed `windows-stable` tag, signed with `tauri signer
  generate`, never marked latest so the node feed keeps working).
- Known limit: an MCP OAuth server on another port or scheme of the control plane's host opens in the default
  browser, so its return to `/api/v1/integrations/mcp/oauth/callback` needs a session in that browser too; signed in
  only in the app, the callback answers 401.
- The app carries the Node (issue #2365): `src/node.rs` runs the bundled `hypomnema-node.exe` (`externalBin`
  `binaries/hypomnema-node`, built by CI's `Build the Node the app carries` step; build it the same way locally into
  `src-tauri/binaries/hypomnema-node-x86_64-pc-windows-msvc.exe` before any cargo command) in the Job Object of
  `src/job.rs`, `src/pairing.rs` pairs the computer through the Client API, and `src/node_state.rs` holds the tray's
  rows and the restart policy, the same states and words as the Mac app's (`apps/shared/HypomnemaKit`,
  `NodeStatus.swift`); change both together. Home: `%LOCALAPPDATA%\Hypomnema\Node`.
- The server's web client (`web/`) owns every product screen and setting; `ui/` holds the Connection window alone. The app
  reaches the control plane only through the Client API, as `web/` does.
- The server's pages get no Tauri command: `capabilities/connection.json` grants the commands to the bundled page
  alone. A new command is declared in `build.rs` and granted there, never to a remote origin.
- Run from `apps/windows/src-tauri`. Build: `cargo build`. Test: `cargo test`. Lint:
  `cargo clippy --all-targets -- -D warnings`. Format: `cargo fmt --check`. The installer:
  `npx --yes @tauri-apps/cli@2.13.0 build --ci`. All of them need Windows; on Linux, `cargo check --target
  x86_64-pc-windows-msvc` checks types only. CI's `Windows app` job runs all of these.
- Screenshots: CI's smoke test (`tests/smoke.mjs`, run by `.github/workflows/ci.yml` `Windows app`) drives the built
  app over WebView2's DevTools port and saves each step's PNG to the `hypomnema-windows-screenshots` artifact; add a
  step there for a changed screen. Elevated processes ignore `WEBVIEW2_*` variables, so CI turns the port on with
  the machine-wide WebView2 policy key.
- Never run the app's tests or the smoke test against the production control plane (`hypomnema.vadan.app`) or a
  real account: use `web/tests/server` behind `tests/front.mjs`, `tests/fake-server.mjs` and `tests/fake-github.mjs`
  on localhost, as the smoke test does.
