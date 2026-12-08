# Shared Swift package

Learned from OpenClaw `apps/macos/AGENTS.md` and `apps/shared/OpenClawKit`.

- `HypomnemaKit` is what the Apple apps share (the Mac app now, the iPhone app later): the generated Client API
  client (`Sources/HypomnemaAPI/Generated`), sign-in through `POST /session`, the session in the Keychain, the server
  address rule and the WebView's navigation policy. No AppKit, UIKit or WebKit here; Keychain code
  stays behind `#if canImport(Security)` so the rest builds and tests on Linux too.
- The generated client is never edited by hand: add an operation to `HypomnemaKit/openapi-generator-config.yaml`,
  then `make swift-api-generate`; `make swift-api-check` fails when it is stale. The generator is pinned in
  `tools/Package.swift`, outside the apps' package graph.
- Build: `swift build --package-path apps/shared/HypomnemaKit`. Test: `swift test --package-path
  apps/shared/HypomnemaKit`. Both need Swift 6.2 (swift-openapi-runtime's minimum); on Linux, a toolchain from
  swift.org works.
- Format and lint: `make swift-format`, then `make swift-lint`; CI runs `make swift-lint`.
- Tests use a fake `ClientTransport`, never a real server; never point them at the production control plane.
