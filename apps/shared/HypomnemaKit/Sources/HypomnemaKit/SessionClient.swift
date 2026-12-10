import Foundation
import HTTPTypes
import HypomnemaAPI
import OpenAPIRuntime
import OpenAPIURLSession

#if canImport(FoundationNetworking)
    import FoundationNetworking
#endif

/// The connection to one server, as the Connection window's status row shows it.
public enum ConnectionStatus: Equatable, Sendable {
    /// The server takes the session.
    case connected
    /// The server answers and no session is kept for it.
    case signedOut
    /// The server answers but no longer takes the kept session.
    case sessionExpired
    /// The server did not answer as a Hypomnema control plane; why.
    case unreachable(String)
}

/// Signs in to the control plane through the Client API, as the web client does (`POST /session`,
/// `api/openapi.yaml`), and checks a kept session with `GET /me`.
public struct SessionClient: Sendable {
    public enum Failure: Error, Equatable, CustomStringConvertible {
        /// The server answered with an error; its message.
        case rejected(String)
        /// The server signed in but set no session cookie.
        case noSession

        public var description: String {
            switch self {
            case .rejected(let message): message
            case .noSession: "The server signed in but sent no session cookie."
            }
        }
    }

    public let origin: URL
    private let transport: any ClientTransport

    /// - Parameter transport: how requests travel; by default an ephemeral URLSession that keeps no cookies of its
    ///   own and follows no redirect, so the session is never sent to another origin.
    public init(origin: URL, transport: (any ClientTransport)? = nil) {
        self.origin = origin
        self.transport = transport ?? APIClient.defaultTransport()
    }

    public func signIn(username: String, password: String) async throws -> StoredSession {
        let output = try await client(cookie: nil).createSession(
            body: .json(.init(username: username, password: password)))
        switch output {
        case .noContent(let response):
            guard let header = response.headers.setCookie,
                let session = StoredSession(setCookie: header, origin: origin)
            else { throw Failure.noSession }
            return session
        case .default(let statusCode, let response):
            throw Failure.rejected(Self.message(response, statusCode: statusCode))
        }
    }

    /// Whether the server still takes the session: false only when it says the session is not valid, so a server
    /// that cannot be reached does not sign the owner out.
    public func isValid(_ session: StoredSession) async -> Bool {
        do {
            switch try await client(cookie: session.cookieHeader).getMe() {
            case .ok: return true
            case .default(let statusCode, _): return statusCode != 401 && statusCode != 403
            }
        } catch {
            return true
        }
    }

    /// What the Connection window shows: whether the server answers, and whether it takes the session. A session
    /// whose cookie has expired is expired without asking (OpenClaw `ConnectionSettingsView.swift`, the status row
    /// and Test; `RemoteGatewayProbe.swift`).
    public func status(of session: StoredSession?, at now: Date = Date()) async -> ConnectionStatus {
        if let session, session.isExpired(at: now) { return .sessionExpired }
        let statusCode: Int
        do {
            switch try await client(cookie: session?.cookieHeader).getMe() {
            case .ok: return session == nil ? .signedOut : .connected
            case .default(let code, _): statusCode = code
            }
        } catch let error as ClientError {
            // An answer the client could not read, such as another server's HTML page, still has its status.
            guard let response = error.response else {
                return .unreachable(error.underlyingError.localizedDescription)
            }
            statusCode = response.status.code
        } catch {
            return .unreachable(error.localizedDescription)
        }
        if statusCode == 401 || statusCode == 403 { return session == nil ? .signedOut : .sessionExpired }
        return .unreachable("The server answered \(statusCode).")
    }

    /// Ends the session on the server (`DELETE /session`); a server that cannot be reached is not an error, as the
    /// app forgets the session either way.
    public func signOut(_ session: StoredSession) async {
        _ = try? await client(cookie: session.cookieHeader).deleteSession()
    }

    private func client(cookie: String?) -> Client {
        APIClient.make(origin: origin, transport: transport, cookie: cookie)
    }

    private static func message(_ response: Components.Responses._Error, statusCode: Int) -> String {
        APIClient.message(response, statusCode: statusCode)
    }
}
