import Foundation

/// A server the owner saved in the Connection window's Servers tab: its origin and an optional name (OpenClaw
/// `GatewaySettings.swift`, Saved Gateways; `docs/platforms/mac/remote.md:20-22`, the optional **Name**).
public struct SavedServer: Codable, Equatable, Identifiable, Sendable {
    public var origin: URL
    public var name: String?

    public init(origin: URL, name: String?) {
        self.origin = origin
        let trimmed = name?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        self.name = trimmed.isEmpty ? nil : trimmed
    }

    public var id: String { origin.absoluteString }

    /// The name, or the host and any port when it has none.
    public var title: String {
        if let name { return name }
        let host = origin.host ?? origin.absoluteString
        return origin.port.map { "\(host):\($0)" } ?? host
    }
}

/// The saved servers and the one the app is connected to; their sessions are kept per origin in the Keychain.
public struct SavedServers: Codable, Equatable, Sendable {
    public private(set) var list: [SavedServer] = []
    public var current: URL?

    public init() {}

    /// The list from its data, or an empty list when the data cannot be read.
    public init(data: Data) {
        self = (try? JSONDecoder().decode(Self.self, from: data)) ?? Self()
    }

    public func data() throws -> Data {
        try JSONEncoder().encode(self)
    }

    public func server(_ origin: URL) -> SavedServer? {
        list.first { ServerAddress.sameOrigin($0.origin, origin) }
    }

    /// Adds a server, or renames it in place when its origin is saved already.
    public mutating func save(_ server: SavedServer) {
        if let index = list.firstIndex(where: { ServerAddress.sameOrigin($0.origin, server.origin) }) {
            list[index] = server
        } else {
            list.append(server)
        }
    }

    public mutating func remove(_ origin: URL) {
        list.removeAll { ServerAddress.sameOrigin($0.origin, origin) }
        if let current, ServerAddress.sameOrigin(current, origin) { self.current = nil }
    }
}
