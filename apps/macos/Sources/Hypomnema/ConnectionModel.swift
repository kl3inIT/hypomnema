import Foundation
import HypomnemaKit
import Observation

/// What the Connection window shows and does: the form, the connection's status, and the saved servers. The app
/// delegate acts on what it decides (OpenClaw `ConnectionSettingsView.swift` and `GatewaySettings.swift`).
@MainActor
@Observable
final class ConnectionModel {
    private static let serversKey = "servers"
    private static let legacyServerKey = "server"

    typealias StatusProbe = @Sendable (URL, StoredSession?) async -> ConnectionStatus

    var address = "" {
        didSet {
            guard address != oldValue else { return }
            cancelTest()
            status = nil
            problem = nil
        }
    }
    var name = ""
    /// The status of the address in the form, once tested; nil before.
    private(set) var status: ConnectionStatus?
    private(set) var testing = false
    private(set) var signingIn = false
    var problem: String?
    private(set) var servers: SavedServers

    @ObservationIgnored private let keychain: SessionKeychain
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let probeStatus: StatusProbe
    @ObservationIgnored private var testTask: Task<Void, Never>?
    @ObservationIgnored private var testGeneration = 0
    @ObservationIgnored var onSignedIn: (StoredSession) -> Void = { _ in }
    @ObservationIgnored var onSignOut: (URL) -> Void = { _ in }
    @ObservationIgnored var onSwitch: (URL) -> Void = { _ in }
    @ObservationIgnored var onRemove: (URL) -> Void = { _ in }

    init(
        keychain: SessionKeychain,
        defaults: UserDefaults = .standard,
        probeStatus: @escaping StatusProbe = { origin, session in
            await SessionClient(origin: origin).status(of: session)
        }
    ) {
        self.keychain = keychain
        self.defaults = defaults
        self.probeStatus = probeStatus
        if let data = defaults.data(forKey: Self.serversKey) {
            servers = SavedServers(data: data)
        } else if let raw = defaults.string(forKey: Self.legacyServerKey),
            let origin = try? ServerAddress.origin(raw)
        {
            var migrated = SavedServers()
            migrated.save(SavedServer(origin: origin, name: nil))
            migrated.current = origin
            servers = migrated
            persist()
            defaults.removeObject(forKey: Self.legacyServerKey)
        } else {
            servers = SavedServers()
        }
    }

    var current: URL? { servers.current }

    /// The kept session of the current server, unless it has expired.
    var currentSession: StoredSession? {
        guard let current, let session = keychain.load(origin: current), !session.isExpired() else { return nil }
        return session
    }

    /// Whether the form's address is the current server's and a session is kept for it.
    var canSignOut: Bool {
        guard let current, let origin = try? ServerAddress.origin(address) else { return false }
        return ServerAddress.sameOrigin(current, origin) && keychain.load(origin: current) != nil
    }

    /// Fills the form with the current server and tests it.
    func showCurrent() {
        cancelTest()
        problem = nil
        status = nil
        guard let current else { return }
        address = Self.display(current)
        name = servers.server(current)?.name ?? ""
        test()
    }

    func test() {
        cancelTest()
        problem = nil
        status = nil
        let origin: URL
        do {
            origin = try ServerAddress.origin(address)
        } catch {
            problem = String(describing: error)
            return
        }
        let session = keychain.load(origin: origin)
        let generation = testGeneration
        let probe = probeStatus
        testing = true
        testTask = Task { [weak self] in
            let result = await probe(origin, session)
            guard let self, !Task.isCancelled, self.testGeneration == generation else { return }
            self.status = result
            self.testing = false
            self.testTask = nil
        }
    }

    func signIn(username: String, password: String) {
        cancelTest()
        problem = nil
        let origin: URL
        do {
            origin = try ServerAddress.origin(address)
        } catch {
            problem = String(describing: error)
            return
        }
        signingIn = true
        Task {
            defer { signingIn = false }
            do {
                let session = try await SessionClient(origin: origin).signIn(username: username, password: password)
                remember(SavedServer(origin: origin, name: name), current: true)
                cancelTest()
                status = .connected
                onSignedIn(session)
            } catch let failure as SessionClient.Failure {
                problem = failure.description
            } catch {
                problem = "Could not reach \(origin.host ?? "the server"): \(error.localizedDescription)"
            }
        }
    }

    func signOut() {
        guard let current else { return }
        cancelTest()
        onSignOut(current)
        status = .signedOut
    }

    /// Saves a server from the Servers tab's Add sheet; nil when saved, else what is wrong with the address.
    func add(address: String, name: String) -> String? {
        do {
            remember(SavedServer(origin: try ServerAddress.origin(address), name: name), current: false)
            return nil
        } catch {
            return String(describing: error)
        }
    }

    func connect(_ origin: URL) {
        remember(servers.server(origin) ?? SavedServer(origin: origin, name: nil), current: true)
        onSwitch(origin)
        showCurrent()
    }

    func remove(_ origin: URL) {
        let wasCurrent = current.map { ServerAddress.sameOrigin($0, origin) } ?? false
        servers.remove(origin)
        persist()
        onRemove(origin)
        if wasCurrent {
            cancelTest()
            address = ""
            name = ""
            status = nil
        }
    }

    private func cancelTest() {
        testGeneration += 1
        testTask?.cancel()
        testTask = nil
        testing = false
    }

    private func remember(_ server: SavedServer, current: Bool) {
        servers.save(server)
        if current { servers.current = server.origin }
        persist()
    }

    private func persist() {
        defaults.set(try? servers.data(), forKey: Self.serversKey)
    }

    static func display(_ origin: URL) -> String {
        var text = origin.absoluteString
        if text.hasSuffix("/") { text.removeLast() }
        return text
    }
}
