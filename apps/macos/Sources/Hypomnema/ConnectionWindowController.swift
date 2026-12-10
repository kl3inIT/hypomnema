import AppKit
import HypomnemaKit
import SwiftUI

/// The Connection window: the standard macOS settings layout, toolbar tabs at a fixed width (OpenClaw
/// `ConnectionWindow.swift`: Connection, Gateways, About). Built on `NSTabViewController`'s toolbar style, the
/// AppKit form of those tabs, because SwiftUI's `Tab` needs macOS 15 and `tabItem` is soft-deprecated.
final class ConnectionWindowController: NSWindowController {
    enum Pane: String, CaseIterable {
        case connection, servers, about

        /// The tab's label and SF Symbol.
        var tab: (String, String) {
            switch self {
            case .connection: ("Connection", "network")
            case .servers: ("Servers", "server.rack")
            case .about: ("About", "info.circle")
            }
        }
    }

    private let tabs = NSTabViewController()

    init(model: ConnectionModel) {
        tabs.tabStyle = .toolbar
        for pane in Pane.allCases {
            let controller = Self.controller(for: pane, model: model)
            let (label, symbol) = pane.tab
            // The selected tab's title becomes the window's, as in System Settings-style windows.
            controller.title = label
            let item = NSTabViewItem(viewController: controller)
            item.identifier = pane.rawValue
            item.label = label
            item.image = NSImage(systemSymbolName: symbol, accessibilityDescription: nil)
            tabs.addTabViewItem(item)
        }
        let window = NSWindow(contentViewController: tabs)
        window.styleMask = [.titled, .closable]
        window.setAccessibilityIdentifier("connection-window")
        window.center()
        super.init(window: window)
    }

    @available(*, unavailable)
    required init?(coder _: NSCoder) {
        fatalError("not used")
    }

    func select(_ pane: Pane) {
        tabs.selectedTabViewItemIndex = Pane.allCases.firstIndex(of: pane) ?? 0
    }

    private static func controller(for pane: Pane, model: ConnectionModel) -> NSViewController {
        switch pane {
        case .connection: NSHostingController(rootView: ConnectionPane(model: model).frame(width: 540, height: 560))
        case .servers: NSHostingController(rootView: ServersPane(model: model).frame(width: 540, height: 360))
        case .about: NSHostingController(rootView: AboutPane().frame(width: 540, height: 360))
        }
    }
}

// MARK: Connection

/// The address, an optional name, the sign-in and the status (OpenClaw `ConnectionSettingsView.swift`, the status
/// section and Test; `docs/platforms/mac/remote.md:17-22`).
private struct ConnectionPane: View {
    @Bindable var model: ConnectionModel
    @State private var username = ""
    @State private var password = ""

    var body: some View {
        Form {
            Section {
                StatusRow(status: model.status, testing: model.testing, address: model.address)
            }
            Section {
                TextField("Address", text: $model.address, prompt: Text("hypomnema.example.com"))
                    .accessibilityIdentifier("server")
                TextField("Name", text: $model.name, prompt: Text("Optional"))
                    .accessibilityIdentifier("server-name")
            } header: {
                Text("Server")
            } footer: {
                Text("An address without https:// or http:// uses https://.")
            }
            Section("Sign in") {
                TextField("User name", text: $username)
                    .textContentType(.username)
                    .accessibilityIdentifier("username")
                SecureField("Password", text: $password)
                    .textContentType(.password)
                    .accessibilityIdentifier("password")
            }
            if let problem = model.problem {
                Text(problem)
                    .foregroundStyle(.red)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("problem")
            }
            HStack {
                Button("Test") { model.test() }
                    .disabled(model.testing || model.address.isEmpty)
                    .accessibilityIdentifier("test")
                Spacer()
                if model.signingIn { ProgressView().controlSize(.small) }
                if model.canSignOut {
                    Button("Sign out") { model.signOut() }
                        .accessibilityIdentifier("sign-out")
                }
                Button("Sign in") {
                    model.signIn(username: username, password: password)
                    password = ""
                }
                .keyboardShortcut(.defaultAction)
                .disabled(model.signingIn || model.address.isEmpty || username.isEmpty || password.isEmpty)
                .accessibilityIdentifier("sign-in")
            }
        }
        .formStyle(.grouped)
    }
}

/// An icon, a title and a line saying what to do (OpenClaw `ConnectionSettingsView.swift`, `statusSection`).
private struct StatusRow: View {
    let status: ConnectionStatus?
    let testing: Bool
    let address: String

    var body: some View {
        HStack(spacing: 12) {
            Group {
                if testing {
                    ProgressView().controlSize(.small)
                } else {
                    Image(systemName: symbol)
                        .font(.system(size: 22, weight: .medium))
                        .foregroundStyle(tint)
                }
            }
            .frame(width: 32, height: 32)
            VStack(alignment: .leading, spacing: 2) {
                Text(title)
                    .font(.headline)
                    .accessibilityIdentifier("status-title")
                Text(subtitle)
                    .font(.subheadline)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 0)
        }
        .padding(.vertical, 4)
    }

    private var symbol: String {
        switch status {
        case nil: "questionmark.circle"
        case .connected: "checkmark.circle.fill"
        case .signedOut: "person.crop.circle.badge.xmark"
        case .sessionExpired: "clock.badge.exclamationmark"
        case .unreachable: "exclamationmark.triangle.fill"
        }
    }

    private var tint: Color {
        switch status {
        case nil: .secondary
        case .connected: .green
        case .signedOut, .sessionExpired: .orange
        case .unreachable: .red
        }
    }

    private var title: String {
        if testing { return "Testing…" }
        switch status {
        case nil: return address.isEmpty ? "Not connected" : "Not tested"
        case .connected: return "Connected"
        case .signedOut: return "Signed out"
        case .sessionExpired: return "Session expired"
        case .unreachable: return "Unreachable"
        }
    }

    private var subtitle: String {
        switch status {
        case nil: "Enter your server's address, then Test or Sign in."
        case .connected: "Signed in. The web client opens in the Hypomnema window."
        case .signedOut: "The server answers. Sign in with your user name and password."
        case .sessionExpired: "The server no longer takes this session. Sign in again."
        case .unreachable(let reason): reason
        }
    }
}

// MARK: Servers

/// Saved servers to switch between, with Add and Remove (OpenClaw `GatewaySettings.swift`, Saved Gateways).
private struct ServersPane: View {
    let model: ConnectionModel
    @State private var adding = false
    @State private var pendingRemoval: SavedServer?
    @State private var confirmingRemoval = false

    var body: some View {
        Form {
            Section {
                if model.servers.list.isEmpty {
                    Text("No servers saved. Add one here, or sign in under Connection.")
                        .foregroundStyle(.secondary)
                } else {
                    ForEach(model.servers.list) { server in
                        ServerRow(
                            server: server,
                            isCurrent: model.current.map { ServerAddress.sameOrigin($0, server.origin) } ?? false,
                            connect: { model.connect(server.origin) },
                            remove: {
                                pendingRemoval = server
                                confirmingRemoval = true
                            })
                    }
                }
            } header: {
                HStack {
                    Text("Saved servers")
                    Spacer()
                    Button {
                        adding = true
                    } label: {
                        Label("Add Server", systemImage: "plus")
                    }
                    .controlSize(.small)
                    .accessibilityIdentifier("add-server")
                }
            } footer: {
                Text("Each server keeps its own sign-in. Connect opens it in the Hypomnema window.")
            }
        }
        .formStyle(.grouped)
        .sheet(isPresented: $adding) {
            AddServerSheet(model: model)
        }
        .alert(
            "Remove \(pendingRemoval?.title ?? "server")?",
            isPresented: $confirmingRemoval,
            presenting: pendingRemoval
        ) { server in
            Button("Cancel", role: .cancel) {}
            Button("Remove", role: .destructive) { model.remove(server.origin) }
        } message: { _ in
            Text("Its saved sign-in is removed, and its window closes.")
        }
    }
}

private struct ServerRow: View {
    let server: SavedServer
    let isCurrent: Bool
    let connect: () -> Void
    let remove: () -> Void

    var body: some View {
        LabeledContent {
            HStack(spacing: 8) {
                if isCurrent {
                    Text("Current").foregroundStyle(.secondary)
                } else {
                    Button("Connect", action: connect)
                        .accessibilityIdentifier("connect-\(server.title)")
                }
                Button(role: .destructive, action: remove) {
                    Image(systemName: "trash")
                }
                .accessibilityLabel("Remove \(server.title)")
                .accessibilityIdentifier("remove-\(server.title)")
                .help("Remove \(server.title)")
            }
        } label: {
            Text(verbatim: server.title)
            Text(verbatim: ConnectionModel.display(server.origin))
        }
    }
}

/// OpenClaw's Add Gateway sheet: an address and an optional name (`GatewaySettings.swift`, `GatewayProfileEditor`).
private struct AddServerSheet: View {
    let model: ConnectionModel
    @Environment(\.dismiss) private var dismiss
    @State private var address = ""
    @State private var name = ""
    @State private var problem: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Add Server").font(.headline)
            Form {
                TextField("Address", text: $address, prompt: Text("hypomnema.example.com"))
                    .accessibilityIdentifier("new-server")
                TextField("Name", text: $name, prompt: Text("Optional"))
                    .accessibilityIdentifier("new-server-name")
            }
            if let problem {
                Text(problem).foregroundStyle(.red).fixedSize(horizontal: false, vertical: true)
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button("Add") {
                    problem = model.add(address: address, name: name)
                    if problem == nil { dismiss() }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(address.isEmpty)
                .accessibilityIdentifier("save-server")
            }
        }
        .padding(20)
        .frame(width: 400)
    }
}

// MARK: About

/// The app's icon, name and version (OpenClaw `AboutSettings.swift`).
private struct AboutPane: View {
    private let version: String = {
        let info = Bundle.main.infoDictionary ?? [:]
        let short = info["CFBundleShortVersionString"] as? String ?? "?"
        let build = info["CFBundleVersion"] as? String ?? "?"
        return "Version \(short) (\(build))"
    }()

    var body: some View {
        VStack(spacing: 14) {
            Image(nsImage: NSApplication.shared.applicationIconImage)
                .resizable()
                .frame(width: 96, height: 96)
                .accessibilityIdentifier("about-icon")
            Text("Hypomnema")
                .font(.system(size: 24, weight: .bold))
            Text(version)
                .foregroundStyle(.secondary)
                .textSelection(.enabled)
                .accessibilityIdentifier("about-version")
            Link(destination: URL(string: "https://github.com/kl3inIT/hypomnema")!) {
                Label("GitHub", systemImage: "chevron.left.forwardslash.chevron.right")
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .padding(24)
    }
}
