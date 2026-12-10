import Foundation
import HypomnemaKit
import Observation

/// Runs the Node the app carries as its child (issue #2363), as OpenClaw's apps run their node
/// (`apps/linux/src-tauri/src/desktop_node_process.rs`, `apps/macos/Sources/OpenClaw/NodeMode/MacNodeHostWorker.swift`):
/// started with the app once the Mac is paired, started again with a bounded backoff when it ends by itself, and
/// stopped, SIGTERM then SIGKILL after a grace, when the owner stops it or the app quits. Its workers run in shims that
/// outlive it, and the next Node takes them back (`internal/node/update.go:18-30`).
@MainActor
@Observable
final class NodeSupervisor {
    /// How long the Node has to end after SIGTERM before it is killed: OpenClaw's desktop node gets 30 seconds
    /// (`desktop_node_process.rs`, `stop`), as the systemd unit of a server's node does (`TimeoutStopSec=30s`).
    static let stopGrace: Duration = .seconds(30)
    private static let stoppedByOwnerKey = "nodeStoppedByOwner"
    private static let maxLogBytes = 10 << 20

    private(set) var phase: NodeProcessPhase = .stopped
    private(set) var status: NodeStatusFile?
    private(set) var paired: Bool
    private(set) var pairedServer: URL?

    var summary: NodeSummary { NodeSummary(paired: paired, phase: phase, status: status) }

    /// The bundled `hypomnema-node`.
    @ObservationIgnored let executable: URL
    /// The Node's home, and the path it is given for it (a short link when the home's path is too long for a socket).
    @ObservationIgnored let home: URL
    @ObservationIgnored let nodeHome: URL
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private var policy: NodeRestartPolicy
    @ObservationIgnored private var process: Process?
    @ObservationIgnored private var startedAt = ContinuousClock.now
    /// Where the running Node's lines begin in its log.
    @ObservationIgnored private var logStart: UInt64 = 0
    /// Set while the app ends the Node on purpose, so that its end is not taken for a crash.
    @ObservationIgnored private var stopping = false
    @ObservationIgnored private var restart: Task<Void, Never>?
    @ObservationIgnored private var poll: Task<Void, Never>?

    init(
        executable: URL, home: URL, userHome: URL, policy: NodeRestartPolicy = NodeRestartPolicy(),
        defaults: UserDefaults = .standard
    ) {
        self.executable = executable
        self.home = home
        nodeHome = NodeHome.pathForNode(home: home, userHome: userHome)
        self.policy = policy
        self.defaults = defaults
        paired = FileManager.default.fileExists(atPath: home.appendingPathComponent("config.json").path)
        pairedServer = NodeHome.pairedServer(home: home)
    }

    private var logFile: URL { home.appendingPathComponent("node.log") }

    /// At the app's start: the Node runs when the Mac is paired and the owner did not stop it.
    func startIfWanted() {
        if paired && !defaults.bool(forKey: Self.stoppedByOwnerKey) { launch() }
    }

    /// The owner starts the Node.
    func start() {
        defaults.set(false, forKey: Self.stoppedByOwnerKey)
        policy.reset()
        launch()
    }

    /// The owner stops the Node; it stays stopped, also at the app's next start, until the owner starts it.
    func stop() async {
        defaults.set(true, forKey: Self.stoppedByOwnerKey)
        await end()
    }

    /// The app quits: the Node ends with it and starts with it next time.
    func shutdown() async {
        await end()
    }

    /// Cancels a pending restart synchronously (e.g. while quitting during `.restarting`, issue #2385).
    func cancelRestart() {
        restart?.cancel()
        restart = nil
        if case .restarting = phase { phase = .stopped }
    }

    /// Hands a new node's token to the Node and starts it: `hypomnema-node init --app` writes its configuration with
    /// the token from its environment, so that it is never on a command line, on screen or in a file the owner
    /// handles (the architect's answer 2 on #2266).
    func pair(server: URL, token: String) async throws {
        await end()
        try prepareHome()
        var environment = ProcessInfo.processInfo.environment
        environment["HYPOMNEMA_NODE_TOKEN"] = token
        let output = try await Self.run(
            executable,
            arguments: ["init", "--url", server.absoluteString, "--home", nodeHome.path, "--app"],
            environment: environment)
        guard output.status == 0 else { throw NodeFailure(output.text) }
        paired = true
        pairedServer = NodeHome.pairedServer(home: home) ?? server
        start()
    }

    /// Reads what the Node said last.
    func refresh() {
        status = NodeStatusFile.read(home: home)
    }

    // MARK: The process

    private func launch() {
        guard paired, process == nil else { return }
        restart?.cancel()
        restart = nil
        do {
            try prepareHome()
            let log = try openLog()
            logStart = try log.offset()
            let child = Process()
            child.executableURL = executable
            child.arguments = ["run", "--home", nodeHome.path]
            child.standardOutput = log
            child.standardError = log
            child.standardInput = FileHandle.nullDevice
            child.terminationHandler = { [weak self] ended in
                let pid = ended.processIdentifier
                let code = ended.terminationStatus
                let signaled = ended.terminationReason == .uncaughtSignal
                let supervisor = self
                Task { @MainActor in supervisor?.ended(pid: pid, code: code, signaled: signaled) }
            }
            try child.run()
            try? log.close()
            process = child
            startedAt = .now
            phase = .running(pid: child.processIdentifier)
            status = nil
            watch()
        } catch {
            phase = .gaveUp("The node could not start: \(error.localizedDescription)")
        }
    }

    private func ended(pid: Int32, code: Int32, signaled: Bool) {
        guard let process, process.processIdentifier == pid else { return }
        self.process = nil
        poll?.cancel()
        poll = nil
        if stopping {
            phase = .stopped
            return
        }
        let why = reason(code: code, signaled: signaled)
        switch policy.nodeEnded(ranFor: ContinuousClock.now - startedAt) {
        case .restart(let delay):
            phase = .restarting(why)
            restart = Task { [weak self] in
                try? await Task.sleep(for: delay)
                guard !Task.isCancelled else { return }
                self?.launch()
            }
        case .giveUp:
            phase = .gaveUp(why)
        }
    }

    /// Ends the running Node: SIGTERM, then SIGKILL after the grace.
    private func end() async {
        restart?.cancel()
        restart = nil
        guard let process else {
            phase = .stopped
            return
        }
        stopping = true
        defer { stopping = false }
        process.terminate()
        let deadline = ContinuousClock.now + Self.stopGrace
        while self.process === process, ContinuousClock.now < deadline {
            try? await Task.sleep(for: .milliseconds(100))
        }
        if self.process === process {
            kill(process.processIdentifier, SIGKILL)
            while self.process === process { try? await Task.sleep(for: .milliseconds(50)) }
        }
        phase = .stopped
    }

    /// Reads the Node's status while it runs, every two seconds, as it writes it.
    private func watch() {
        poll?.cancel()
        poll = Task { [weak self] in
            while !Task.isCancelled {
                self?.refresh()
                try? await Task.sleep(for: .seconds(2))
            }
        }
    }

    /// Why the Node ended: the line it said last on its way out (`hypomnema-node: …`), else its exit.
    private func reason(code: Int32, signaled: Bool) -> String {
        if let line = Self.lastError(in: logFile, after: logStart) { return line }
        return signaled ? "The node was killed (signal \(code))." : "The node ended with code \(code)."
    }

    static func lastError(in log: URL, after start: UInt64) -> String? {
        guard let handle = try? FileHandle(forReadingFrom: log) else { return nil }
        defer { try? handle.close() }
        let size = (try? handle.seekToEnd()) ?? 0
        try? handle.seek(toOffset: max(start, size > 16_384 ? size - 16_384 : 0))
        guard let data = try? handle.readToEnd(), let text = String(data: data, encoding: .utf8) else { return nil }
        let prefix = "hypomnema-node: "
        return text.split(separator: "\n").last { $0.hasPrefix(prefix) }.map { String($0.dropFirst(prefix.count)) }
    }

    private func prepareHome() throws {
        let files = FileManager.default
        try files.createDirectory(at: home, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        guard nodeHome != home else { return }
        if (try? files.destinationOfSymbolicLink(atPath: nodeHome.path)) == home.path { return }
        try? files.removeItem(at: nodeHome)
        try files.createSymbolicLink(at: nodeHome, withDestinationURL: home)
    }

    /// The Node's log, appended to, and set aside once it is large.
    private func openLog() throws -> FileHandle {
        let files = FileManager.default
        if let size = try? files.attributesOfItem(atPath: logFile.path)[.size] as? Int, size > Self.maxLogBytes {
            let old = home.appendingPathComponent("node.log.1")
            try? files.removeItem(at: old)
            try? files.moveItem(at: logFile, to: old)
        }
        if !files.fileExists(atPath: logFile.path) {
            files.createFile(atPath: logFile.path, contents: nil, attributes: [.posixPermissions: 0o600])
        }
        let handle = try FileHandle(forWritingTo: logFile)
        try handle.seekToEnd()
        return handle
    }

    struct Output: Sendable {
        let status: Int32
        let text: String
    }

    /// Runs a short command of the node's and returns how it ended and what it printed.
    static func run(_ executable: URL, arguments: [String], environment: [String: String]) async throws -> Output {
        let child = Process()
        child.executableURL = executable
        child.arguments = arguments
        child.environment = environment
        let pipe = Pipe()
        child.standardOutput = pipe
        child.standardError = pipe
        child.standardInput = FileHandle.nullDevice
        let reader = pipe.fileHandleForReading
        return try await withCheckedThrowingContinuation { continuation in
            child.terminationHandler = { ended in
                let data = (try? reader.readToEnd()) ?? Data()
                let text = String(data: data, encoding: .utf8) ?? ""
                continuation.resume(
                    returning: Output(
                        status: ended.terminationStatus, text: text.trimmingCharacters(in: .whitespacesAndNewlines)))
            }
            do {
                try child.run()
            } catch {
                child.terminationHandler = nil
                continuation.resume(throwing: error)
            }
        }
    }
}

/// What the node said when it refused to do something, as the alert shows it.
struct NodeFailure: LocalizedError {
    let message: String

    init(_ message: String) {
        self.message = message.isEmpty ? "The node could not be configured." : message
    }

    var errorDescription: String? { message }
}
