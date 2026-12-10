import Foundation

/// The control plane's address as the owner types it in the Connection window.
///
/// Adapted from OpenClaw `apps/linux/src-tauri/src/remote_gateway.rs` (`normalize_gateway_url`, `is_private_host`,
/// `is_private_address`; MIT, Copyright (c) 2026 OpenClaw Foundation): plain HTTP is only for loopback and private
/// networks, and the address holds no credentials, query or fragment.
public enum ServerAddress {
    public enum Problem: Error, Equatable, CustomStringConvertible {
        case invalid
        case scheme
        case extras
        case path
        case publicPlaintext

        public var description: String {
            switch self {
            case .invalid: "Enter the server's address, such as https://hypomnema.example.com."
            case .scheme: "The address must start with https:// or http://."
            case .extras: "The address must not hold a name, password, query or fragment."
            case .path: "Give the server's address without a path: the web client is at its root."
            case .publicPlaintext:
                "A public server needs https://. Plain http:// is only for this computer and private networks."
            }
        }
    }

    /// The origin of the control plane, such as `https://hypomnema.example.com`: the only origin the session cookie
    /// is set for and the only one the window keeps.
    public static func origin(_ raw: String) throws -> URL {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw Problem.invalid }
        let withScheme = trimmed.contains("://") ? trimmed : "https://" + trimmed
        guard let components = URLComponents(string: withScheme), let scheme = components.scheme?.lowercased()
        else { throw Problem.invalid }
        guard scheme == "http" || scheme == "https" else { throw Problem.scheme }
        guard let host = components.host?.lowercased(), !host.isEmpty else { throw Problem.invalid }
        guard components.user == nil, components.password == nil, components.query == nil,
            components.fragment == nil
        else { throw Problem.extras }
        guard components.path.isEmpty || components.path == "/" else { throw Problem.path }
        if scheme == "http", !isPrivateHost(host) { throw Problem.publicPlaintext }
        if let port = components.port, !(1...65535).contains(port) { throw Problem.invalid }

        var origin = URLComponents()
        origin.scheme = scheme
        origin.host = host
        let defaultPort = scheme == "https" ? 443 : 80
        if let port = components.port, port != defaultPort { origin.port = port }
        origin.path = "/"
        guard let url = origin.url else { throw Problem.invalid }
        return url
    }

    /// Whether two URLs share scheme, host and port.
    public static func sameOrigin(_ lhs: URL, _ rhs: URL) -> Bool {
        guard let left = originKey(lhs), let right = originKey(rhs) else { return false }
        return left == right
    }

    public static func isPrivateHost(_ raw: String) -> Bool {
        let host = raw.trimmingCharacters(in: CharacterSet(charactersIn: "[]")).lowercased()
        if host == "localhost" || host.hasSuffix(".local") || host.hasSuffix(".ts.net") { return true }
        if let octets = ipv4(host) {
            let (a, b) = (octets[0], octets[1])
            return a == 127 || a == 10 || (a == 172 && (16...31).contains(b)) || (a == 192 && b == 168)
                || (a == 169 && b == 254) || (a == 100 && (64...127).contains(b))
        }
        if let first = ipv6FirstSegment(host) {
            return host == "::1" || first & 0xFE00 == 0xFC00 || first & 0xFFC0 == 0xFE80
        }
        return false
    }

    private static func originKey(_ url: URL) -> String? {
        guard let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https",
            let host = url.host?.lowercased(), !host.isEmpty
        else { return nil }
        let port = url.port ?? (scheme == "https" ? 443 : 80)
        return "\(scheme)://\(host):\(port)"
    }

    private static func ipv4(_ host: String) -> [Int]? {
        let parts = host.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 4 else { return nil }
        var octets: [Int] = []
        for part in parts {
            guard !part.isEmpty, part.count <= 3, part.allSatisfy(\.isASCII), let value = Int(part),
                (0...255).contains(value)
            else { return nil }
            octets.append(value)
        }
        return octets
    }

    private static func ipv6FirstSegment(_ host: String) -> Int? {
        guard host.contains(":"), host.allSatisfy({ $0.isHexDigit || $0 == ":" || $0 == "." }) else { return nil }
        if host.hasPrefix("::") { return 0 }
        guard let first = host.split(separator: ":").first, first.count <= 4 else { return nil }
        return Int(first, radix: 16)
    }
}
