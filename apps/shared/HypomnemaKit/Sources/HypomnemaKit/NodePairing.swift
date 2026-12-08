import Foundation
import HTTPTypes
import HypomnemaAPI
import OpenAPIRuntime

/// The node a computer was paired as, with the token its Node connects with. The token goes to the Node's process and
/// is never shown.
public struct PairedNode: Equatable, Sendable {
    public let id: String
    public let name: String
    public let token: String
}

/// Pairs the computer the app runs on as a node of the control plane it is signed in to, through the Client API as the
/// owner (issue #2363; the architect's answer 2 on #2266, after OpenClaw's administrator-minted enrollment,
/// `docs/gateway/pairing.md:81-103`): a new node taking only the work that names it (`CreateNode` with `named_only`),
/// or, when a node of the computer's name is there already, as after a reinstall, a new token for it
/// (`CreateNodeToken`), since node names are unique.
public struct NodePairing: Sendable {
    /// What the token made for a node that was there already is called, as `hypomnema nodes token list` shows it.
    public static let tokenName = "mac-app"
    /// The longest node name the control plane takes.
    public static let maxName = 64

    private let client: Client
    private let transport: any ClientTransport
    private let apiURL: URL
    private let cookie: String

    public init(session: StoredSession, transport: (any ClientTransport)? = nil) {
        let resolved = transport ?? APIClient.defaultTransport()
        self.transport = resolved
        apiURL = session.origin.appendingPathComponent("api/v1")
        cookie = session.cookieHeader
        client = APIClient.make(origin: session.origin, transport: resolved, cookie: session.cookieHeader)
    }

    /// The name a computer pairs under: its own, as the owner named it, trimmed to what the control plane takes.
    public static func nodeName(computerName: String) -> String {
        let name = computerName.trimmingCharacters(in: .whitespacesAndNewlines)
        return String((name.isEmpty ? "Mac" : name).prefix(maxName))
    }

    public func pair(name: String) async throws -> PairedNode {
        if let existing = try await node(named: name) {
            if !existing.namedOnly {
                try await setNamedOnly(nodeID: existing.id)
            }
            switch try await client.createNodeToken(
                path: .init(nodeId: existing.id), body: .json(.init(name: Self.tokenName)))
            {
            case .created(let created):
                let token = try created.body.json
                return PairedNode(id: existing.id, name: existing.name, token: token.token)
            case .default(let statusCode, let response):
                throw SessionClient.Failure.rejected(APIClient.message(response, statusCode: statusCode))
            }
        }
        switch try await client.createNode(body: .json(.init(name: name, namedOnly: true))) {
        case .created(let created):
            let body = try created.body.json
            guard let token = body.token else { throw SessionClient.Failure.rejected("The server sent no token.") }
            return PairedNode(id: body.node.id, name: body.node.name, token: token)
        case .default(let statusCode, let response):
            throw SessionClient.Failure.rejected(APIClient.message(response, statusCode: statusCode))
        }
    }

    private func node(named name: String) async throws -> Components.Schemas.Node? {
        switch try await client.listNodes() {
        case .ok(let ok):
            return try ok.body.json.data.first { $0.name == name }
        case .default(let statusCode, let response):
            throw SessionClient.Failure.rejected(APIClient.message(response, statusCode: statusCode))
        }
    }

    /// Ensures an existing node of this computer's name takes only the work that names it (`UpdateNode`,
    /// `PATCH /api/v1/nodes/{node_id}`), as when re-pairing over a legacy LaunchAgent install or a node whose
    /// `named_only` was turned off (issue #2385).
    private func setNamedOnly(nodeID: String) async throws {
        let escaped = nodeID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? nodeID
        var request = HTTPRequest(method: .patch, scheme: nil, authority: nil, path: "/nodes/\(escaped)")
        request.headerFields[.accept] = "application/json"
        request.headerFields[.contentType] = "application/json; charset=utf-8"
        request.headerFields[.cookie] = cookie
        let body = HTTPBody(Data(#"{"named_only":true}"#.utf8))
        let (response, responseBody) = try await transport.send(
            request, body: body, baseURL: apiURL, operationID: "UpdateNode")
        if response.status == .ok { return }
        if let responseBody,
            let data = try? await Data(collecting: responseBody, upTo: 64 * 1024),
            let error = try? JSONDecoder().decode(Components.Schemas._Error.self, from: data),
            !error.message.isEmpty
        {
            throw SessionClient.Failure.rejected(error.message)
        }
        throw SessionClient.Failure.rejected("The server answered \(response.status.code).")
    }
}
