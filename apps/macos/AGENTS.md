# Mac app

Learned from OpenClaw `apps/macos/AGENTS.md`. Read [`../shared/AGENTS.md`](../shared/AGENTS.md) too.

- Native owns only what the server cannot: the Connection window (tabs Connection, Servers and About: the server's
  address and optional name, sign-in, sign-out, Test and the connection's status; saved servers; the icon and
  version), the session in
  the Keychain and its cookie in the WKWebView, the navigation policy, the menu bar item, the main menu, Sparkle 2 in-app updates, and the Node it carries (pairing this Mac, its process and its state in the menu; issue
  #2363, `docs/internals/node-and-disk.md`). The server's web client owns every product screen and setting: never add product UI or
  Client API data views in Swift.
- The app reaches the control plane only through the Client API (`api/openapi.yaml`), through `HypomnemaKit`.
- A Mac release is tagged `mac-v<version>` and never marked latest: the node installer reads `releases/latest`.
- Swift 6 language mode with complete concurrency checking, warnings as errors, in the app (`project.yml`:
  `SWIFT_VERSION` 6, `SWIFT_STRICT_CONCURRENCY` complete, `SWIFT_TREAT_WARNINGS_AS_ERRORS`) and in `HypomnemaKit`
  (`swiftLanguageModes: [.v6]`, `.treatAllWarnings(as: .error)`). Fix a diagnostic at its cause, never with
  `@preconcurrency`, `nonisolated(unsafe)` or `@unchecked Sendable` (owner, 2026-12-07).
- SwiftUI follows Apple's `swiftui-specialist` skill (Xcode 27): `@Observable` `@MainActor` models, a separate
  `View` for each section, private `@State`, no soft-deprecated API (such as `tabItem`; the Connection window's tabs
  are `NSTabViewController`'s toolbar style while the app supports macOS 14).
- The app icon is `Sources/Hypomnema/Resources/Hypomnema.icns`, made from the logo the Windows app uses
  (pull request #2306, `apps/windows/src-tauri/icons/icon.png`).
- The project is generated: `xcodegen generate --spec apps/macos/project.yml` (XcodeGen 2.46.0; the
  `.xcodeproj` is not committed). Edit `project.yml`, never the project.
- Build: `make macos-node` first (the universal `hypomnema-node` the build copies into `Contents/MacOS`), then
  `xcodebuild build -project apps/macos/Hypomnema.xcodeproj -scheme Hypomnema -destination platform=macOS`.
- Test: the shared package's `swift test` (see `../shared/AGENTS.md`), then the unit tests (`Tests/`: the Node's
  supervisor with a real child, the Node's menu rows drawn in each state, the main window when its page does not
  load and after it recovers) and the UI test, both by
  `xcodebuild test -project apps/macos/Hypomnema.xcodeproj -scheme Hypomnema -destination platform=macOS`, with
  `TEST_RUNNER_HYPOMNEMA_SERVER`, `TEST_RUNNER_HYPOMNEMA_USERNAME` and `TEST_RUNNER_HYPOMNEMA_PASSWORD` naming the
  server `UITests/stub-server.py` serves (`python3 apps/macos/UITests/stub-server.py 8765 owner stub-password`), and
  `TEST_RUNNER_HYPOMNEMA_NODE_SERVER`, `…_NODE_USERNAME` and `…_NODE_PASSWORD` naming a control plane the Node pairs
  with (CI: `web/tests/server` at `http://127.0.0.1:4180`, owner `owner`, password `browser tests`).
- Format and lint: `make swift-format`, then `make swift-lint` (swift-format, bundled with the Swift toolchain;
  config `apps/.swift-format`). CI runs `make swift-lint`.
- Workers have no Mac: the `Mac app` job of `.github/workflows/ci.yml` is where the app is built and tested. Push,
  read the job's log, fix.
- Screenshots: the UI test keeps each as an `XCTAttachment` named `<n>-<what>`; the job exports them from the result
  bundle with `xcrun xcresulttool export attachments` (the sandboxed test runner may not write outside its
  container) into the `hypomnema-macos-screenshots` artifact, beside the unsigned app in `hypomnema-macos-app`. Add a
  screen by adding a `screenshot("<nn>-<what>", of:)` call. A pull request that changes a screen commits the
  pictures under `docs/ui-checks/<issue>/` and shows them in its body (owner, 2026-12-08).
- Never run the app's tests, or the app under test, against the production control plane or the owner's account:
  use the stub server, or a control plane you started for the test.
- Unsigned: ad-hoc signature only, no Developer ID or notarization until the owner decides. In-app updates use
  Sparkle 2 with EdDSA-signed archives (`SUPublicEDKey` in `Info.plist`, `mac-stable` appcast feed).
