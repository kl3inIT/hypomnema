import Foundation

#if canImport(FoundationNetworking)
    import FoundationNetworking
#endif

/// The web session `POST /session` answered with: the cookie the server set, kept as the server set it, for the one
/// origin that set it (OpenClaw `docs/platforms/mac/remote.md:36-41`; Hypomnema's cookie is
/// `internal/controlplane/clientapi/session.go:104-114`).
public struct StoredSession: Codable, Equatable, Sendable {
    public var origin: URL
    public var name: String
    public var value: String
    public var expires: Date?
    public var secure: Bool

    public init(origin: URL, name: String, value: String, expires: Date?, secure: Bool) {
        self.origin = origin
        self.name = name
        self.value = value
        self.expires = expires
        self.secure = secure
    }

    /// The session from a response's Set-Cookie header, or nil when the header holds no session cookie.
    public init?(setCookie header: String, origin: URL) {
        let cookies = HTTPCookie.cookies(withResponseHeaderFields: ["Set-Cookie": header], for: origin)
        guard let cookie = cookies.first(where: { Self.cookieNames.contains($0.name) && !$0.value.isEmpty })
        else { return nil }
        self.init(
            origin: origin, name: cookie.name, value: cookie.value, expires: cookie.expiresDate,
            secure: cookie.isSecure)
    }

    /// The names the control plane gives its session cookie: `__Host-` over HTTPS (session.go:21-22).
    static let cookieNames: Set<String> = ["__Host-hypomnema_session", "hypomnema_session"]

    public func isExpired(at now: Date = Date()) -> Bool {
        expires.map { $0 <= now } ?? false
    }

    /// The cookie for the WebView: host-only (no Domain), Path=/, HttpOnly, and Secure as the server set it, so it
    /// is sent to the server's host alone.
    public var cookie: HTTPCookie? {
        var properties: [HTTPCookiePropertyKey: Any] = [
            .name: name,
            .value: value,
            .originURL: origin,
            .path: "/",
            HTTPCookiePropertyKey("HttpOnly"): "TRUE",
        ]
        #if canImport(Darwin)
            properties[.sameSitePolicy] = HTTPCookieStringPolicy.sameSiteLax.rawValue
        #endif
        if secure { properties[.secure] = "TRUE" }
        if let expires { properties[.expires] = expires }
        return HTTPCookie(properties: properties)
    }

    /// The Cookie header for the app's own requests to the server.
    public var cookieHeader: String { "\(name)=\(value)" }
}
