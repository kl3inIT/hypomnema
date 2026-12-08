import Foundation

/// Where the Node the app carries keeps what it has (issue #2363): its configuration and token, state, worktrees and
/// its own agent CLIs live outside the app's bundle, in Application Support, so that a new version of the app finds
/// them (the Codex review's P1-2 on #2266; OpenClaw keeps its app's node state outside the bundle,
/// `docs/platforms/macos.md:218-221`).
public enum NodeHome {
    /// The node's home under a user's Application Support folder.
    public static func directory(applicationSupport: URL) -> URL {
        applicationSupport.appendingPathComponent("Hypomnema", isDirectory: true)
            .appendingPathComponent("Node", isDirectory: true)
    }

    /// The longest path of a Unix socket's file macOS takes (its `sun_path` holds 104 bytes with the closing zero).
    public static let maxSocketPath = 103
    /// What a worker's socket adds to the home: `/run/<dispatch id>/in.sock`, with a 30-character id.
    public static let socketSuffix = "/run/dsp_00000000000000000000000000/in.sock".utf8.count

    /// The path the Node is given as its home. A worker's socket lives under it, so a home whose path is too long for
    /// one is given as a short link in the user's home instead, which the Node keeps for its sockets while it resolves
    /// the rest (`internal/node/runner/supervisor.go`, `socketDir`; issue #859).
    public static func pathForNode(home: URL, userHome: URL) -> URL {
        if home.path.utf8.count + socketSuffix <= maxSocketPath { return home }
        return userHome.appendingPathComponent(".hypomnema-mac-node", isDirectory: false)
    }

    /// The control plane URL the Node in `home` is paired to, read from its `config.json` (`internal/node/node.go`,
    /// `Config.URL`), or nil when unpaired or unreadable (issue #2385).
    public static func pairedServer(home: URL) -> URL? {
        struct Config: Decodable { let url: String? }
        guard let data = try? Data(contentsOf: home.appendingPathComponent("config.json")),
            let config = try? JSONDecoder().decode(Config.self, from: data),
            let raw = config.url, !raw.isEmpty
        else { return nil }
        return URL(string: raw)
    }
}
