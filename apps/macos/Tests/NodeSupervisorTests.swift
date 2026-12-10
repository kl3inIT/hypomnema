import Foundation
import HypomnemaKit
import XCTest

@testable import Hypomnema

/// The supervisor with a real child: a stand-in for `hypomnema-node` that takes `init` and `run` as the node does,
/// writes its status as `internal/node/appstatus.go` does, and stays up until it is stopped or killed (issue #2363).
final class NodeSupervisorTests: XCTestCase {
    private func makeDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("node-\(UUID().uuidString.prefix(8))")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    /// The stand-in node. `run` says it is connected under its own pid and sleeps; `fail` in the home makes it end at
    /// once, as a node whose token was refused does.
    private func fakeNode(in dir: URL) throws -> URL {
        let script = dir.appendingPathComponent("hypomnema-node")
        try """
        #!/bin/sh
        case "$1" in
        init)
          printf '%s' "$*" > "$5/init-args"
          printf '%s' "$HYPOMNEMA_NODE_TOKEN" > "$5/init-token"
          printf '{}' > "$5/config.json"
          echo "configuration written to $5" ;;
        run)
          if [ -f "$3/fail" ]; then echo "hypomnema-node: the node token was refused" >&2; exit 1; fi
          printf '{"pid":%d,"connected":true,"workers":1,"clis":[]}' $$ > "$3/app-status.json"
          exec sleep 600 ;;
        esac
        """.write(to: script, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: script.path)
        return script
    }

    @MainActor
    private func supervisor(_ policy: NodeRestartPolicy) throws -> NodeSupervisor {
        let dir = try makeDir()
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "node-tests-\(UUID().uuidString)"))
        return NodeSupervisor(
            executable: try fakeNode(in: dir), home: dir.appendingPathComponent("home"), userHome: dir,
            policy: policy, defaults: defaults)
    }

    @MainActor
    private func eventually(_ what: String, timeout: Duration = .seconds(10), _ check: () -> Bool) async {
        let deadline = ContinuousClock.now + timeout
        while !check() {
            guard ContinuousClock.now < deadline else {
                XCTFail("timed out waiting: \(what)")
                return
            }
            try? await Task.sleep(for: .milliseconds(50))
        }
    }

    @MainActor
    private func pid(_ supervisor: NodeSupervisor) -> Int32? {
        if case .running(let pid) = supervisor.phase { return pid }
        return nil
    }

    @MainActor
    func testPairingHandsTheTokenOverAndTheNodeRunsUntilStoppedAndStartsAgainWhenKilled() async throws {
        let node = try supervisor(NodeRestartPolicy(initialDelay: .milliseconds(100), maximumDelay: .milliseconds(200)))
        XCTAssertEqual(node.summary.state, .notPaired)

        try await node.pair(server: URL(string: "http://127.0.0.1:4180/")!, token: "hyp_node_v1_secret")
        XCTAssertEqual(node.pairedServer, URL(string: "http://127.0.0.1:4180/")!)
        let home = node.home
        XCTAssertEqual(
            try String(contentsOf: home.appendingPathComponent("init-token"), encoding: .utf8), "hyp_node_v1_secret")
        let args = try String(contentsOf: home.appendingPathComponent("init-args"), encoding: .utf8)
        XCTAssertFalse(args.contains("hyp_node_v1_secret"), "the token is not on the command line: \(args)")
        XCTAssertTrue(args.hasSuffix("--app"), args)

        await eventually("connected") {
            node.refresh()
            return node.summary.state == .connected
        }
        XCTAssertEqual(node.summary.workersLine, "1 worker running")
        let first = try XCTUnwrap(pid(node))

        // Killed, it is started again.
        kill(first, SIGKILL)
        await eventually("a new node") { pid(node).map { $0 != first } ?? false }
        let second = try XCTUnwrap(pid(node))

        // Stopped by the owner, it ends and stays stopped, also at the app's next start.
        await node.stop()
        XCTAssertEqual(node.phase, .stopped)
        XCTAssertEqual(kill(second, 0), -1, "the node process is gone")
        try await Task.sleep(for: .milliseconds(500))
        XCTAssertEqual(node.phase, .stopped, "a stop is not taken for a crash")
        node.startIfWanted()
        XCTAssertEqual(node.phase, .stopped)

        // Started again, it ends with the app.
        node.start()
        let third = try XCTUnwrap(pid(node))
        await node.shutdown()
        XCTAssertEqual(node.phase, .stopped)
        XCTAssertEqual(kill(third, 0), -1)
    }

    @MainActor
    func testANodeThatKeepsEndingIsLeftStoppedWithWhy() async throws {
        let node = try supervisor(
            NodeRestartPolicy(maximumRestarts: 2, initialDelay: .milliseconds(50), maximumDelay: .milliseconds(50)))
        try await node.pair(server: URL(string: "http://127.0.0.1:4180/")!, token: "hyp_node_v1_secret")
        XCTAssertEqual(node.pairedServer, URL(string: "http://127.0.0.1:4180/")!)
        await node.stop()
        FileManager.default.createFile(atPath: node.home.appendingPathComponent("fail").path, contents: nil)

        node.start()
        await eventually("given up") { node.summary.state == .failed }
        XCTAssertEqual(node.summary.detail, "the node token was refused")
    }

    @MainActor
    func testCancelRestartStopsPendingRestartTask() async throws {
        let node = try supervisor(
            NodeRestartPolicy(maximumRestarts: 3, initialDelay: .milliseconds(250), maximumDelay: .milliseconds(250)))
        try await node.pair(server: URL(string: "http://127.0.0.1:4180/")!, token: "hyp_node_v1_secret")
        await node.stop()
        FileManager.default.createFile(atPath: node.home.appendingPathComponent("fail").path, contents: nil)

        node.start()
        await eventually("restarting") {
            if case .restarting = node.phase { return true }
            return false
        }

        node.cancelRestart()
        XCTAssertEqual(node.phase, .stopped)
        try await Task.sleep(for: .milliseconds(400))
        XCTAssertEqual(node.phase, .stopped, "cancelled restart does not launch a new child")
    }
}
