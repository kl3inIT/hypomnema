# Desktop and phone apps

On 2026-12-07 the owner asked for a desktop app to control the platform from his Mac and Windows machines, with the
platform still running when his computer is off, and later an iPhone app. This note reads how ten projects ship
desktop and phone apps next to a server, and which UI toolkits they use.

Revisions read, cloned into `.tmp/`: t3code, Orca `b8b0fa0a` (2026-12-07), Hermes (`hermes-agent-latest`), OpenClaw
`4db56b102` (2026-12-07; initially `43b561c8e`), goclaw `e10bb13` (2026-12-07), Omnara `390ca92` (2026-12-05), Coder,
hyprnote `2911cec` (2026-12-07; initially `80b5ceb`, 2026-11-17), Cap `bbe73fb` (2026-12-07; initially `4bac6f6`),
look `1e73180` (2026-12-03). Framework facts are from the official docs of Tauri, Slint and Dioxus (through Context7,
2026-12-07).

## One control plane or two

The owner's need decided this: the platform must keep working while his computer is off, so the control plane stays
on the server. The desktop app is a client of it and, while the computer is on, a Node that lets agents use the
computer's files and apps. No data is synchronized; the server holds it.

| Project | Desktop and server | Source |
|---|---|---|
| OpenClaw | The Mac app runs a local gateway or connects to a remote one (`local`, `remote`); in remote mode the Mac still offers its capabilities to the remote gateway as a node | `apps/macos/Sources/OpenClaw/AppState.swift:1612-1618`, `docs/platforms/mac/remote.md:14-21` |
| t3code | The desktop bundles a local server and adds remote environments; a remote-only setting runs no local server. Environments never share state ("not a sync promise") | `apps/desktop/src/settings/DesktopAppSettings.ts:31,72,99`, `docs/internals/01_architecture.md:25-28`, `docs/internals/05_remote.md:9-11` |
| Orca | A local backend in the app, plus paired remote servers (`orca serve`, a pairing code); each host keeps its own agents | `src/main/backend-desktop/backend-supervisor.ts:40`, `src/main/server/serve-pairing-output.ts`, `skill-guides/orca-cli.md:78` |
| Hermes | Runs `hermes serve` locally or connects to a remote gateway; switching a connection clears the other's state | `apps/desktop/README.md:123-218` |
| Omnara | No desktop app; a laptop runs the `omnarad` daemon against the server, which is the source of truth | `README.md:193-194`, `cmd/daemon/main.go` |
| Coder | Coder Desktop is a client (VPN and file sync) of one deployment; no local server | `docs/workspaces/desktop/index.md:21-40` |
| goclaw Lite | Embeds the gateway with SQLite; no remote server; a cut-down edition | `ui/desktop/app.go:56-77`, `README.md:100-109` |

None of them synchronizes data between two instances.

## UI toolkit

| Project | Desktop | Phone | Source |
|---|---|---|---|
| t3code | Electron wrapping its web UI | React Native | `AGENTS.md:118`, `apps/desktop/package.json:28,41` |
| Orca | Electron; native helpers in Swift (menu bar, computer use), Rust (file watcher sidecar) and C++ (Windows) | Expo / React Native, paired by QR | `package.json:335-336`, `native/`, `mobile/package.json:38,71` |
| Hermes | Electron | none read | `apps/desktop/package.json:129,198` |
| OpenClaw | Swift on macOS, embedding the web Control UI in a WebView by default (native chat is "experimental" on Mac); WinUI "Windows Hub" in its own repository; Tauri app (`apps/linux/src-tauri`) as the live reference hosting a remote server's web client (called the Windows backup; Windows publication currently off) | Swift, native chat and a node (camera, screen, location), on the App Store | `docs/platforms/mac/webchat.md:10-13`, `docs/platforms/windows.md:10-25,160,166-167`, `apps/linux/src-tauri/src/main.rs:1246,3156-3161`, `tray.rs:227-258`, `remote_gateway.rs:258-261`, `.github/workflows/linux-app-release.yml:21-28`, `docs/platforms/ios.md` |
| OpenClaw shared code | `apps/shared/OpenClawKit` (`OpenClawChatUI`, `OpenClawProtocol`) is used by both the Mac and the iPhone app; the Mac's native chat view reuses it | | `apps/shared/OpenClawKit/Sources/`, `apps/macos/Sources/OpenClaw/NativeConversationView.swift` |
| goclaw | Wails, with a desktop UI separate from its web UI | none | `ui/desktop`, `ui/web` |
| hyprnote | GPUI (`apps/desktop-gpui`); removed its Tauri app on 2026-11-29 (commit `3a94f14e`), and even before removal (`80b5ceb`) bundled its own frontend (`frontendDist: "../dist"`), not a server's web client | Expo | `apps/desktop-gpui`, `artifacts/plans/desktop-gpui-migration.md:14`, commit `3a94f14e`, `apps/desktop/src-tauri/tauri.conf.json:12` (at `80b5ceb`), `apps/mobile` |
| Cap | GPUI ("no Tauri, no webview"), replacing its Tauri app after 0.6.0 (Tauri source removed after 0.6.2); still uses Tauri's bundler and updater format, with its update feed on CrabNebula's CDN, not GitHub Releases | Swift (`apps/mobile-ios`) | `apps/desktop-gpui/README.md:3-8,88-104,153-160`, `apps/desktop-gpui/tauri.conf.json:9`; PR #3529 |
| look | A Rust core (`core/`) under a SwiftUI app on macOS (through a C ABI, `bridge/ffi`) and a GPUI shell on Windows and Linux; "no browser engine in the process"; the Mac app is the design source of truth | none | `docs/architecture.md:7-13`, `bridge/ffi/Cargo.toml:11`, `apps/linows/gpui/Cargo.toml:36` |

Framework facts:

- Tauri renders the web UI in the system's WebView: WebView2 (Chromium) on Windows, WKWebView on macOS
  (tauri.app, "Webview Versions", "Process Model").
- Slint draws its own widgets; its `native` style is an alias for `cupertino` on macOS and `fluent` on Windows, which
  emulate those looks (docs.slint.dev, "Widget Styles").
- Dioxus desktop renders in the system WebView; its native renderer (Blitz) is experimental (dioxuslabs.com, Desktop
  guide and Project Structure).
- GPUI is used from a fork of Zed by Cap (`apps/desktop-gpui/Cargo.toml:34`) and as the community crate `gpui-ce`
  0.3.0 by look, which patches it further (`apps/linows/Cargo.toml:72`).
- No Rust toolkit read here uses the real native controls of both macOS and Windows.

Why Cap left Tauri is not written in its README or in PR #3529. The code suggests two reasons, which are an
inference: playing video at 60 frames a second (the GPUI README measures playback), and patching Tauri's window layer
(`vendor/tao`, `vendor/tauri-nspanel`, removed with the Tauri app).

## Hypomnema today

- The control plane builds for Windows and macOS (`GOOS=windows` and `GOOS=darwin` `go build ./cmd/hypomnema` succeed
  on main, 2026-12-07) but is released for Linux only (`deploy/release/release-controlplane.sh:30`) and updates
  itself only under systemd (`internal/controlplane/selfupdate/update_other.go:10`).
- The node is released for Linux and macOS (`deploy/release/release-node.sh:16`), runs as a launchd service on macOS
  (issue #2154) and builds for Windows (`make cross-build-check`), but has no Windows release.
- The web client already has phone layouts, checked in CI.

## Decided

The owner chose (2026-12-07): the control plane stays on the server; Swift for the Mac and the iPhone, sharing one
Swift package (after OpenClaw's `OpenClawKit`); Tauri for Windows, wrapping the web client (after OpenClaw's
`apps/linux/src-tauri`, the live Tauri reference for hosting a remote server's web client); the Mac and Windows side
by side, the iPhone after. Electron was refused by the owner. The design is in issue #2266.

## Design corrections and "From" notes (2026-12-07)

From the architect's review of issue #2266 and the owner's 2026-12-07 design change, verified against the references:

- **Tauri references:** hyprnote removed its Tauri app on 2026-11-29 (commit `3a94f14e`; `apps/desktop-gpui`,
  `artifacts/plans/desktop-gpui-migration.md:14`) and previously bundled its own frontend
  (`apps/desktop/src-tauri/tauri.conf.json:12` at `80b5ceb`, `frontendDist: "../dist"`). Cap moved off Tauri after
  0.6.0 (`apps/desktop-gpui/README.md:155-158`) and its updater feed is CrabNebula's CDN, not GitHub Releases
  (`apps/desktop-gpui/tauri.conf.json:9`). OpenClaw `apps/linux/src-tauri` is the live Tauri reference for hosting a
  remote server's web client (`main.rs:1246,3156-3161`, `tray.rs:227-258`, `remote_gateway.rs:258-261`), with Windows
  release publication currently off (`.github/workflows/linux-app-release.yml:21-28`).
- **Desktop Node lifecycle:** OpenClaw's Mac node runs inside the app, not as a LaunchAgent
  (`docs/platforms/mac/bundled-gateway.md:296`: "The bundled private worker is not a Node LaunchAgent"), and its Tauri
  app runs the node as a child process bound to the app (`apps/linux/src-tauri/src/desktop_node_process.rs:263`). Per
  the owner's 2026-12-07 design change, Hypomnema's desktop app runs the Node as its child (closing the window keeps
  the app in the menu bar/tray so the Node keeps running; quitting stops it). The #2154 LaunchAgent (and a Windows
  Scheduled Task) is not used by the desktop app.
- **Sign-in and credential ownership:** In OpenClaw, the native side owns the credential and sets it on the WebView
  for that exact origin (`docs/platforms/mac/remote.md:36-41`), rather than reusing "the existing web session". Its
  Tauri app takes URL and token/password (`docs/platforms/windows.md:184-185`) and requires HTTPS/WSS for public hosts
  (`apps/linux/src-tauri/src/remote_gateway.rs:258-261`).
- **Tray and menu bar:** For the Windows tray, cite OpenClaw's Tauri tray (`apps/linux/src-tauri/src/tray.rs:227-258`,
  status line `:87-89`), not Windows Hub (`docs/platforms/windows.md:47`, a WinUI app in another repository). Orca's
  `native/menu-bar-macos/main.swift:57,121` is an Electron helper that draws a menu sent by its parent; it supports
  having a menu bar item, not its content. "Waiting questions" in the menu is not found in OpenClaw
  (`docs/platforms/mac/menu-bar.md:45-47`); the nearest precedent is pending approvals
  (`apps/macos/Sources/OpenClaw/StatusMenuHeaderView.swift:100-111`; Tauri `apps/linux/src-tauri/src/tray.rs:87-89`).
- **Release feed:** A desktop release must never be marked `latest` on GitHub Releases: both the node installer
  (`internal/controlplane/nodeapi/install.go:22`, `DefaultReleaseURL = ".../releases/latest/download"`) and node
  self-updater (`internal/node/update.go:69-70`) read manifests from `releases/latest/download`. OpenClaw's Tauri
  updater uses a fixed-tag feed (`apps/linux/src-tauri/src/updater/builder.rs:9-10`).

## Approved plan (2026-12-07)

Approved by the owner on issue #2266:

1. **Issue #2297 — Control plane:** a Node setting so it takes only work that explicitly names it (never chosen by
   free capacity).
2. **Issue #2298 — Windows app shell (Tauri):** `apps/windows` with connection page (`POST /session`, Windows
   credential store, WebView2 cookie scoped to that origin), the server's web client in WebView2, system tray, and the
   Windows CI surface.
3. **This docs fix (issue #2266, part 3):** correcting this research note and its "From" references.

Later:
- Bundling the Node as a child of the Windows app, after #2297, a Windows node release, and Windows builds of the
  fleet's agent CLIs.
- The Mac app, after a Mac is available to build/test on and the signing decision (Developer ID + Sparkle vs unsigned
  notify-only) is made.
