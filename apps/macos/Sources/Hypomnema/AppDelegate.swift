import AppKit
import HypomnemaKit
import SwiftUI

/// The app: a menu bar item, the Connection window, the server's web client in a window, and the Node it carries.
/// Closing the window keeps the app in the menu bar, and the Node running (OpenClaw
/// `apps/macos/Sources/OpenClaw/MenuBar.swift`, `applicationShouldTerminateAfterLastWindowClosed`;
/// `docs/platforms/mac/menu-bar.md`); quitting stops the Node.
@main
@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSMenuDelegate {
    private let keychain = SessionKeychain()
    private let updates = UpdateChecker()
    private var statusItem: NSStatusItem?
    private var updateItem: NSMenuItem?
    private lazy var model = makeModel()
    private let opener = CurrentServerOpener()
    private var connection: ConnectionWindowController?
    private var main: WebWindowController?
    private lazy var node = makeNode()
    private var nodeHeader: NSHostingView<NodeMenuHeader>?
    private var nodeItems: [NSMenuItem] = []
    private var pairing = false

    static func main() {
        let app = NSApplication.shared
        let delegate = AppDelegate()
        app.delegate = delegate
        app.setActivationPolicy(.regular)
        withExtendedLifetime(delegate) { app.run() }
    }

    private var savedServer: URL? { model.current }

    func applicationDidFinishLaunching(_: Notification) {
        NSApp.mainMenu = MainMenu.make(target: self)
        installStatusItem()
        updates.onChange = { [weak self] in self?.showAvailableUpdate() }
        updates.start()
        NSApp.activate(ignoringOtherApps: true)

        node.startIfWanted()
        openCurrent()
    }

    /// Quitting stops the Node before the app ends, as OpenClaw's desktop node dies with its app
    /// (`apps/linux/src-tauri/src/desktop_node_process.rs`).
    func applicationShouldTerminate(_: NSApplication) -> NSApplication.TerminateReply {
        switch node.phase {
        case .running:
            Task {
                await node.shutdown()
                NSApp.reply(toApplicationShouldTerminate: true)
            }
            return .terminateLater
        case .restarting:
            node.cancelRestart()
            return .terminateNow
        case .stopped, .gaveUp:
            return .terminateNow
        }
    }

    /// Opens the current server's web client when its kept session is still taken, else the Connection window.
    private func openCurrent() {
        opener.open(
            current: { [weak self] in
                guard let self, let server = self.savedServer, let session = self.model.currentSession else {
                    return nil
                }
                return (server, session)
            },
            showMain: { [weak self] session in self?.showMain(session) },
            showConnection: { [weak self] in self?.showConnection() })
    }

    func applicationShouldTerminateAfterLastWindowClosed(_: NSApplication) -> Bool {
        false
    }

    func applicationShouldHandleReopen(_: NSApplication, hasVisibleWindows _: Bool) -> Bool {
        openApp(nil)
        return false
    }

    // MARK: Actions

    @objc func openApp(_: Any?) {
        NSApp.activate(ignoringOtherApps: true)
        if let main {
            main.showWindow(nil)
        } else {
            showConnection()
        }
    }

    /// The GitHub App's page in the signed-in window, where `docs/github-app.md` registers and installs it.
    @objc func openGitHubApp(_: Any?) {
        guard let main, let server = savedServer else {
            showConnection()
            return
        }
        NSApp.activate(ignoringOtherApps: true)
        main.showWindow(nil)
        main.open(NavigationPolicy.gitHubAppSetup(on: server))
    }

    @objc func openConnection(_: Any?) {
        showConnection()
    }

    @objc func openAbout(_: Any?) {
        showConnection(.about)
    }

    @objc func checkForUpdates(_ sender: Any?) {
        updates.checkForUpdates(sender)
    }

    @objc func openRelease(_ sender: Any?) {
        updates.checkForUpdates(sender)
    }

    @objc func reload(_: Any?) {
        main?.webView.reload()
    }

    // MARK: The Node

    /// Pairs this Mac as a node of the current server, signed in as the owner: no token is shown or copied
    /// (the architect's answer 2 on #2266).
    @objc func pairThisMac(_: Any?) {
        guard let session = model.currentSession else {
            showConnection()
            let alert = NSAlert()
            alert.messageText = "Sign in to pair this Mac"
            alert.informativeText = "Sign in as the owner to the server this Mac will work for, then pair it."
            alert.runModal()
            return
        }
        guard !pairing else { return }
        pairing = true
        let name = NodePairing.nodeName(computerName: Host.current().localizedName ?? "")
        Task {
            defer { pairing = false }
            do {
                let paired = try await NodePairing(session: session).pair(name: name)
                try await node.pair(server: session.origin, token: paired.token)
            } catch {
                NSApp.activate(ignoringOtherApps: true)
                NSAlert(error: error).runModal()
            }
        }
    }

    @objc func startNode(_: Any?) {
        node.start()
    }

    @objc func stopNode(_: Any?) {
        Task { await node.stop() }
    }

    /// The web client's Machines page, where the node this Mac was paired as is listed.
    @objc func openMachines(_: Any?) {
        guard let main, let server = savedServer else {
            showConnection()
            return
        }
        NSApp.activate(ignoringOtherApps: true)
        main.showWindow(nil)
        main.open(NavigationPolicy.machines(on: server))
    }

    private func makeNode() -> NodeSupervisor {
        let files = FileManager.default
        let support =
            files.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? files.homeDirectoryForCurrentUser.appendingPathComponent("Library/Application Support")
        return NodeSupervisor(
            executable: Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS/hypomnema-node"),
            home: NodeHome.directory(applicationSupport: support),
            userHome: files.homeDirectoryForCurrentUser)
    }

    // MARK: Windows

    private func showConnection(_ pane: ConnectionWindowController.Pane = .connection) {
        let controller = connection ?? ConnectionWindowController(model: model)
        connection = controller
        if pane == .connection { model.showCurrent() }
        controller.select(pane)
        NSApp.activate(ignoringOtherApps: true)
        controller.showWindow(nil)
        controller.window?.makeKeyAndOrderFront(nil)
    }

    private func makeModel() -> ConnectionModel {
        let model = ConnectionModel(keychain: keychain)
        model.onSignedIn = { [weak self] session in self?.signedIn(session) }
        model.onSignOut = { [weak self] server in self?.signOut(server) }
        model.onSwitch = { [weak self] _ in
            self?.closeMain()
            self?.openCurrent()
        }
        model.onRemove = { [weak self] server in self?.signOut(server) }
        return model
    }

    private func signedIn(_ session: StoredSession) {
        opener.cancel()
        do {
            try keychain.save(session)
        } catch {
            NSAlert(error: error).runModal()
        }
        connection?.close()
        showMain(session)
    }

    /// Forgets a server's session here and on the server, and closes its window when it is open.
    private func signOut(_ server: URL) {
        if savedServer.map({ ServerAddress.sameOrigin($0, server) }) ?? true {
            opener.cancel()
        }
        let session = keychain.load(origin: server)
        keychain.delete(origin: server)
        if let main, ServerAddress.sameOrigin(main.server, server) { closeMain() }
        Task {
            if let session { await SessionClient(origin: server).signOut(session) }
            await WebWindowController.forget(server: server)
        }
    }

    private func closeMain() {
        main?.close()
        main = nil
    }

    private func showMain(_ session: StoredSession) {
        main?.close()
        let controller = WebWindowController(session: session)
        main = controller
        NSApp.activate(ignoringOtherApps: true)
        controller.showWindow(nil)
    }

    // MARK: Menu bar item

    private func installStatusItem() {
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        if let button = item.button {
            button.image = NSImage(systemSymbolName: "brain", accessibilityDescription: "Hypomnema")
            button.setAccessibilityIdentifier("hypomnema-status-item")
            button.toolTip = "Hypomnema"
        }
        let menu = NSMenu()
        menu.delegate = self
        addNodeItems(to: menu)
        let update = NSMenuItem(title: "", action: #selector(openRelease(_:)), keyEquivalent: "")
        update.target = self
        update.identifier = NSUserInterfaceItemIdentifier("status-update")
        update.isHidden = true
        menu.addItem(update)
        // Identifiers tell these apart from the main menu's own Quit in UI tests.
        let open = menu.addItem(withTitle: "Open Hypomnema", action: #selector(openApp(_:)), keyEquivalent: "")
        open.target = self
        open.identifier = NSUserInterfaceItemIdentifier("status-open")
        let connection = menu.addItem(
            withTitle: "Connection…", action: #selector(openConnection(_:)), keyEquivalent: "")
        connection.target = self
        connection.identifier = NSUserInterfaceItemIdentifier("status-connection")
        let gitHubApp = menu.addItem(
            withTitle: "GitHub App…", action: #selector(openGitHubApp(_:)), keyEquivalent: "")
        gitHubApp.target = self
        gitHubApp.identifier = NSUserInterfaceItemIdentifier("status-github-app")
        menu.addItem(.separator())
        let quit = menu.addItem(
            withTitle: "Quit Hypomnema", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "")
        quit.identifier = NSUserInterfaceItemIdentifier("status-quit")
        item.menu = menu
        statusItem = item
        updateItem = update
    }

    /// The Node's rows and its actions, first in the menu (OpenClaw `docs/platforms/mac/menu-bar.md:18`: the first
    /// status row shows the current state).
    private func addNodeItems(to menu: NSMenu) {
        let header = NSHostingView(rootView: NodeMenuHeader(supervisor: node))
        header.frame.size = header.fittingSize
        let status = NSMenuItem()
        status.view = header
        status.identifier = NSUserInterfaceItemIdentifier("node-status")
        menu.addItem(status)
        nodeHeader = header
        nodeItems = [
            ("Pair this Mac…", #selector(pairThisMac(_:)), "node-pair"),
            ("Stop the Node", #selector(stopNode(_:)), "node-stop"),
            ("Start the Node", #selector(startNode(_:)), "node-start"),
            ("Machines…", #selector(openMachines(_:)), "node-machines"),
        ].map { title, action, identifier in
            let item = menu.addItem(withTitle: title, action: action, keyEquivalent: "")
            item.target = self
            item.identifier = NSUserInterfaceItemIdentifier(identifier)
            return item
        }
        menu.addItem(.separator())
    }

    func menuNeedsUpdate(_: NSMenu) {
        node.refresh()
        if let nodeHeader { nodeHeader.frame.size = nodeHeader.fittingSize }
        let summary = node.summary
        let canPair = summary.canPair(currentServer: savedServer, pairedServer: node.pairedServer)
        let running = summary.state != .notPaired && summary.state != .stopped && summary.state != .failed
        for item in nodeItems {
            switch item.identifier?.rawValue {
            case "node-pair": item.isHidden = !canPair
            case "node-stop": item.isHidden = !running
            case "node-start": item.isHidden = summary.state != .stopped && summary.state != .failed
            case "node-machines": item.isHidden = summary.state == .notPaired
            default: break
            }
        }
    }

    private func showAvailableUpdate() {
        switch updates.state {
        case .idle:
            updateItem?.isHidden = true
        case .available(let version):
            updateItem?.title = "Update to Hypomnema \(version)…"
            updateItem?.isHidden = false
        case .readyToInstall(let version):
            updateItem?.title = "Install and Relaunch Hypomnema \(version)…"
            updateItem?.isHidden = false
        }
    }
}
