import Foundation
import XCTest

@testable import HypomnemaKit

final class NodeRestartPolicyTests: XCTestCase {
    func testANodeThatEndsIsStartedAgainAfterADelayThatDoublesUpToTenSeconds() {
        var policy = NodeRestartPolicy()
        let delays = (1...5).map { _ in policy.nodeEnded(ranFor: .seconds(2)) }
        XCTAssertEqual(
            delays,
            [
                .restart(after: .seconds(1)), .restart(after: .seconds(2)), .restart(after: .seconds(4)),
                .restart(after: .seconds(8)), .restart(after: .seconds(10)),
            ])
        XCTAssertEqual(policy.nodeEnded(ranFor: .seconds(2)), .giveUp(exits: 6), "the sixth end in a row")
    }

    func testANodeThatRanForAMinuteStartsTheCountAgain() {
        var policy = NodeRestartPolicy()
        for _ in 1...5 { _ = policy.nodeEnded(ranFor: .seconds(1)) }
        XCTAssertEqual(policy.nodeEnded(ranFor: .seconds(90)), .restart(after: .seconds(1)))
    }

    func testTheOwnerStartingItAgainStartsTheCountAgain() {
        var policy = NodeRestartPolicy()
        for _ in 1...6 { _ = policy.nodeEnded(ranFor: .zero) }
        policy.reset()
        XCTAssertEqual(policy.nodeEnded(ranFor: .zero), .restart(after: .seconds(1)))
    }
}

final class NodeSummaryTests: XCTestCase {
    func testEachStateOfTheNode() {
        XCTAssertEqual(NodeSummary(paired: false, phase: .stopped, status: nil).state, .notPaired)
        XCTAssertEqual(NodeSummary(paired: true, phase: .stopped, status: nil).state, .stopped)
        XCTAssertEqual(
            NodeSummary(paired: true, phase: .gaveUp("the node token was refused"), status: nil),
            NodeSummary(state: .failed, detail: "the node token was refused"))
        XCTAssertEqual(NodeSummary(paired: true, phase: .restarting("exit 1"), status: nil).state, .starting)
        XCTAssertEqual(NodeSummary(paired: true, phase: .running(pid: 7), status: nil).state, .starting)

        let connected = NodeStatusFile(
            pid: 7, connected: true, workers: 2,
            clis: [
                .init(name: "claude", state: "failed", wanted: "2.1.340", error: "status 503"),
                .init(name: "omp", state: "installing", wanted: "14.1.0"),
                .init(name: "opencode", state: "ready", version: "1.0.0"),
            ])
        let summary = NodeSummary(paired: true, phase: .running(pid: 7), status: connected)
        XCTAssertEqual(
            summary,
            NodeSummary(state: .connected, workers: 2, installing: ["omp"], failed: ["claude: status 503"]))
        XCTAssertEqual(summary.workersLine, "2 workers running")
        XCTAssertEqual(summary.installingLine, "Downloading omp")

        XCTAssertEqual(
            NodeSummary(paired: true, phase: .running(pid: 8), status: connected).state, .starting,
            "the status of the process before is not this one's")

        let lost = NodeStatusFile(pid: 7, connected: false, error: "saying hello: connection refused", workers: 1)
        XCTAssertEqual(
            NodeSummary(paired: true, phase: .running(pid: 7), status: lost),
            NodeSummary(state: .reconnecting, detail: "saying hello: connection refused", workers: 1))
    }

    func testTheNodesFileIsRead() throws {
        let home = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: home, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: home) }
        XCTAssertNil(NodeStatusFile.read(home: home))

        // As internal/node/appstatus.go writes it.
        try Data(
            #"{"pid":42,"connected":true,"workers":1,"clis":[{"name":"omp","state":"ready","version":"14.1.0"}],"updated_at":"2026-12-08T00:00:00Z"}"#
                .utf8
        ).write(to: home.appendingPathComponent("app-status.json"))
        XCTAssertEqual(
            NodeStatusFile.read(home: home),
            NodeStatusFile(
                pid: 42, connected: true, workers: 1, clis: [.init(name: "omp", state: "ready", version: "14.1.0")]))
    }

    func testCanPairAllowsRePairingWhenSwitchedToAnotherServer() {
        let serverA = URL(string: "https://a.example.com")!
        let serverB = URL(string: "https://b.example.com")!

        XCTAssertTrue(NodeSummary(state: .notPaired).canPair(currentServer: serverA, pairedServer: nil))
        XCTAssertTrue(NodeSummary(state: .failed).canPair(currentServer: serverA, pairedServer: serverA))
        XCTAssertFalse(NodeSummary(state: .connected).canPair(currentServer: serverA, pairedServer: serverA))
        XCTAssertFalse(NodeSummary(state: .stopped).canPair(currentServer: serverA, pairedServer: serverA))
        XCTAssertTrue(NodeSummary(state: .connected).canPair(currentServer: serverB, pairedServer: serverA))
        XCTAssertTrue(NodeSummary(state: .stopped).canPair(currentServer: serverB, pairedServer: serverA))
        XCTAssertFalse(NodeSummary(state: .connected).canPair(currentServer: serverA, pairedServer: nil))
    }
}

final class NodeHomeTests: XCTestCase {
    func testTheHomeIsInApplicationSupport() {
        let support = URL(fileURLWithPath: "/Users/dat/Library/Application Support")
        XCTAssertEqual(
            NodeHome.directory(applicationSupport: support).path,
            "/Users/dat/Library/Application Support/Hypomnema/Node")
    }

    func testAHomeTooLongForAWorkersSocketIsGivenAsAShortLink() {
        let user = URL(fileURLWithPath: "/Users/dat")
        let short = URL(fileURLWithPath: "/Users/dat/Library/Application Support/Hypomnema/Node")
        XCTAssertEqual(NodeHome.pathForNode(home: short, userHome: user), short)

        let longUser = URL(fileURLWithPath: "/Users/phanhongdatlongname")
        let long = URL(fileURLWithPath: "/Users/phanhongdatlongname/Library/Application Support/Hypomnema/Node")
        XCTAssertEqual(
            NodeHome.pathForNode(home: long, userHome: longUser).path, "/Users/phanhongdatlongname/.hypomnema-mac-node")
    }

    func testPairedServerIsReadFromConfig() throws {
        let home = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: home, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: home) }
        XCTAssertNil(NodeHome.pairedServer(home: home))

        try Data(#"{"url":"https://a.example.com/","token":"secret"}"#.utf8)
            .write(to: home.appendingPathComponent("config.json"))
        XCTAssertEqual(NodeHome.pairedServer(home: home), URL(string: "https://a.example.com/")!)
    }
}
