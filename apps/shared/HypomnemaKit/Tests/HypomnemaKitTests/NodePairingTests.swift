import Foundation
import HTTPTypes
import OpenAPIRuntime
import XCTest

@testable import HypomnemaKit

/// A stand-in for the control plane's node routes: the real generated client runs, and each request is answered by
/// its path, as `internal/controlplane/clientapi/nodes.go` would.
private actor NodesServer: ClientTransport {
    var nodes: [[String: Any]]
    struct Sent: Sendable {
        let method: HTTPRequest.Method
        let path: String
        let name: String?
        let namedOnly: Bool?
        let cookie: String?
    }

    private(set) var requests: [Sent] = []

    init(nodes: [[String: Any]] = []) {
        self.nodes = nodes
    }

    func send(_ request: HTTPRequest, body: HTTPBody?, baseURL _: URL, operationID _: String) async throws
        -> (HTTPResponse, HTTPBody?)
    {
        var sent: [String: Any]?
        if let body {
            sent = try JSONSerialization.jsonObject(with: await Data(collecting: body, upTo: 1 << 20)) as? [String: Any]
        }
        let path = request.path ?? ""
        requests.append(
            Sent(
                method: request.method, path: path, name: sent?["name"] as? String,
                namedOnly: sent?["named_only"] as? Bool, cookie: request.headerFields[.cookie]))
        switch (request.method, path) {
        case (.get, "/nodes"):
            return answer(.ok, ["data": nodes])
        case (.post, "/nodes"):
            let node = Self.node(id: "nod_new", name: sent?["name"] as? String ?? "", namedOnly: true)
            nodes.append(node)
            return answer(.created, ["node": node, "token": "hyp_node_v1_first"])
        case (.patch, let nodePath) where nodePath.hasPrefix("/nodes/"):
            let id = String(nodePath.dropFirst("/nodes/".count))
            let updated = Self.node(id: id, name: "Dat's MacBook", namedOnly: sent?["named_only"] as? Bool ?? false)
            return answer(.ok, updated)
        case (.post, let tokens) where tokens.hasSuffix("/tokens"):
            return answer(.created, ["id": "ntk_2", "name": sent?["name"] ?? "", "token": "hyp_node_v1_again"])
        default:
            return answer(.notFound, ["code": "not_found", "message": "no such route"])
        }
    }

    private func answer(_ status: HTTPResponse.Status, _ json: [String: Any]) -> (HTTPResponse, HTTPBody?) {
        let data = try! JSONSerialization.data(withJSONObject: json)
        return (HTTPResponse(status: status, headerFields: [.contentType: "application/json"]), HTTPBody(data))
    }

    static func node(id: String, name: String, namedOnly: Bool) -> [String: Any] {
        let resources: [String: Any] = ["cpu_millis": 0, "memory_bytes": 0]
        return [
            "id": id, "name": name, "status": "active", "named_only": namedOnly, "reserved": resources,
            "allocatable": resources, "requested": resources, "runtimes": [], "connected": false, "active": 0,
            // Go writes fractional seconds when the time has them.
            "created_at": id == "nod_new" ? "2026-12-08T02:44:52.009Z" : "2026-12-08T00:00:00Z",
        ]
    }
}

final class NodePairingTests: XCTestCase {
    let session = StoredSession(
        origin: URL(string: "https://zm.example.com/")!, name: "hypomnema_session", value: "abc", expires: nil,
        secure: true)

    func testAComputerPairsAsANewNodeThatTakesOnlyTheWorkThatNamesIt() async throws {
        let server = NodesServer()
        let paired = try await NodePairing(session: session, transport: server).pair(name: "Dat's MacBook")
        XCTAssertEqual(paired, PairedNode(id: "nod_new", name: "Dat's MacBook", token: "hyp_node_v1_first"))

        let requests = await server.requests
        XCTAssertEqual(requests.map(\.path), ["/nodes", "/nodes"])
        XCTAssertEqual(requests.last?.namedOnly, true)
        XCTAssertEqual(requests.last?.name, "Dat's MacBook")
        XCTAssertEqual(requests.map(\.cookie), ["hypomnema_session=abc", "hypomnema_session=abc"])
    }

    func testAReinstalledComputerPairsAgainWithTheNodeOfItsName() async throws {
        let server = NodesServer(nodes: [NodesServer.node(id: "nod_mac", name: "Dat's MacBook", namedOnly: true)])
        let paired = try await NodePairing(session: session, transport: server).pair(name: "Dat's MacBook")
        XCTAssertEqual(paired, PairedNode(id: "nod_mac", name: "Dat's MacBook", token: "hyp_node_v1_again"))

        let requests = await server.requests
        XCTAssertEqual(requests.map(\.path), ["/nodes", "/nodes/nod_mac/tokens"])
        XCTAssertEqual(requests.last?.name, NodePairing.tokenName)
    }

    func testRePairingAnExistingNonNamedOnlyNodeTurnsNamedOnlyBackOn() async throws {
        let server = NodesServer(nodes: [NodesServer.node(id: "nod_mac", name: "Dat's MacBook", namedOnly: false)])
        let paired = try await NodePairing(session: session, transport: server).pair(name: "Dat's MacBook")
        XCTAssertEqual(paired, PairedNode(id: "nod_mac", name: "Dat's MacBook", token: "hyp_node_v1_again"))

        let requests = await server.requests
        XCTAssertEqual(requests.map(\.method), [.get, .patch, .post])
        XCTAssertEqual(requests.map(\.path), ["/nodes", "/nodes/nod_mac", "/nodes/nod_mac/tokens"])
        XCTAssertEqual(requests[1].namedOnly, true)
        XCTAssertEqual(requests[1].cookie, "hypomnema_session=abc")
        XCTAssertEqual(requests.last?.name, NodePairing.tokenName)
    }

    func testARefusalSaysWhatTheServerSaid() async {
        let server = FailingServer()
        do {
            _ = try await NodePairing(session: session, transport: server).pair(name: "Mac")
            XCTFail("paired without the owner's session")
        } catch {
            XCTAssertEqual(error as? SessionClient.Failure, .rejected("only the owner adds nodes"))
        }
    }

    func testTheNodeIsNamedAfterTheComputer() {
        XCTAssertEqual(NodePairing.nodeName(computerName: "  Dat's MacBook Pro \n"), "Dat's MacBook Pro")
        XCTAssertEqual(NodePairing.nodeName(computerName: ""), "Mac")
        XCTAssertEqual(NodePairing.nodeName(computerName: String(repeating: "m", count: 80)).count, 64)
    }
}

private struct FailingServer: ClientTransport {
    func send(_: HTTPRequest, body _: HTTPBody?, baseURL _: URL, operationID _: String) async throws
        -> (HTTPResponse, HTTPBody?)
    {
        (
            HTTPResponse(status: .forbidden, headerFields: [.contentType: "application/json"]),
            HTTPBody(#"{"code":"forbidden","message":"only the owner adds nodes"}"#)
        )
    }
}
