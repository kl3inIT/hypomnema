import Foundation

/// What the Node the app runs says in its home (`internal/node/appstatus.go`, `app-status.json`).
public struct NodeStatusFile: Codable, Equatable, Sendable {
    public struct CLI: Codable, Equatable, Sendable {
        public var name: String
        /// `installing`, `ready` or `failed`.
        public var state: String
        public var version: String?
        public var wanted: String?
        public var error: String?

        public init(name: String, state: String, version: String? = nil, wanted: String? = nil, error: String? = nil) {
            self.name = name
            self.state = state
            self.version = version
            self.wanted = wanted
            self.error = error
        }
    }

    public var pid: Int32
    public var connected: Bool
    public var error: String?
    public var workers: Int
    public var clis: [CLI]

    public init(pid: Int32, connected: Bool, error: String? = nil, workers: Int = 0, clis: [CLI] = []) {
        self.pid = pid
        self.connected = connected
        self.error = error
        self.workers = workers
        self.clis = clis
    }

    public static let fileName = "app-status.json"

    /// The file in the node's home, or nil when it is not there or cannot be read.
    public static func read(home: URL) -> NodeStatusFile? {
        guard let data = try? Data(contentsOf: home.appendingPathComponent(fileName)) else { return nil }
        return try? JSONDecoder().decode(NodeStatusFile.self, from: data)
    }
}

/// Where the app's Node process is.
public enum NodeProcessPhase: Equatable, Sendable {
    /// Not running: never started, or the owner stopped it.
    case stopped
    /// Running as this process.
    case running(pid: Int32)
    /// It ended by itself and starts again soon; why it ended.
    case restarting(String)
    /// It ended too often and is left stopped; why it ended last.
    case gaveUp(String)
}

/// What the menu bar item says of the Node (issue #2363), after OpenClaw's status rows
/// (`docs/platforms/mac/menu-bar.md:18-24`, `StatusMenuHeaderView.swift`): its state, why when something is wrong, the
/// workers it runs, and the agent CLIs it is still installing or could not.
public struct NodeSummary: Equatable, Sendable {
    public enum State: Equatable, Sendable {
        case notPaired
        case starting
        case connected
        case reconnecting
        case stopped
        case failed
    }

    public var state: State
    /// Why: what the state needs said, such as the error a connection failed with.
    public var detail: String?
    public var workers: Int
    public var installing: [String]
    /// Agent CLIs whose install failed, with why.
    public var failed: [String]

    public init(
        state: State, detail: String? = nil, workers: Int = 0, installing: [String] = [], failed: [String] = []
    ) {
        self.state = state
        self.detail = detail
        self.workers = workers
        self.installing = installing
        self.failed = failed
    }

    /// The summary of a Node: whether it is paired, where its process is, and what it said last. A status file of
    /// another process, one before this one, is not read.
    public init(paired: Bool, phase: NodeProcessPhase, status: NodeStatusFile?) {
        guard paired else {
            self.init(state: .notPaired)
            return
        }
        switch phase {
        case .stopped:
            self.init(state: .stopped)
        case .gaveUp(let why):
            self.init(state: .failed, detail: why)
        case .restarting(let why):
            self.init(state: .starting, detail: "Restarting after: \(why)")
        case .running(let pid):
            guard let status, status.pid == pid else {
                self.init(state: .starting)
                return
            }
            let state: State =
                status.connected ? .connected : (status.error?.isEmpty == false ? .reconnecting : .starting)
            self.init(
                state: state, detail: status.connected ? nil : status.error, workers: status.workers,
                installing: status.clis.filter { $0.state == "installing" }.map(\.name),
                failed: status.clis.filter { $0.state == "failed" }.map {
                    "\($0.name): \($0.error ?? "the install failed")"
                })
        }
    }

    /// The state in a few words.
    public var title: String {
        switch state {
        case .notPaired: "Not paired"
        case .starting: "Starting…"
        case .connected: "Connected"
        case .reconnecting: "Offline, reconnecting…"
        case .stopped: "Stopped"
        case .failed: "Error"
        }
    }

    /// The workers it runs, said while it runs.
    public var workersLine: String? {
        switch state {
        case .connected, .reconnecting:
            workers == 1 ? "1 worker running" : "\(workers) workers running"
        default: nil
        }
    }

    /// The agent CLIs it is still downloading.
    public var installingLine: String? {
        installing.isEmpty ? nil : "Downloading \(installing.joined(separator: ", "))"
    }

    /// Whether the menu offers "Pair this Mac…": when unpaired, after giving up, or when the app switched to a
    /// different server than the one the Node is paired to (issue #2385).
    public func canPair(currentServer: URL?, pairedServer: URL?) -> Bool {
        if state == .notPaired || state == .failed { return true }
        guard let currentServer, let pairedServer else { return false }
        return !ServerAddress.sameOrigin(currentServer, pairedServer)
    }
}
