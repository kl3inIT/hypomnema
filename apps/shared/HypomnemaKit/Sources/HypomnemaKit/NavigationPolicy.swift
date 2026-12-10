import Foundation

/// Where a navigation in the app's web windows may go.
///
/// From OpenClaw: other origins open in the default browser
/// (`apps/macos/Sources/OpenClaw/ControlUIDocumentHost+NavigationPolicy.swift:179-182`, `newWindowAction`), and an
/// identity provider's redirects, links and forms stay in the window once a sign-in has left the dashboard, "so its
/// cookies authenticate the returning page" (`shouldAllowIdentityNavigation`, same file, lines 119-131). Which flows
/// return to Hypomnema is Hypomnema's own: the GitHub App's registration and installation pages
/// (`internal/controlplane/githubapp/githubapp.go:86`, `app.go:145`) and a remote MCP server's OAuth sign-in, whose
/// `redirect_uri` is the control plane's callback (`internal/controlplane/integration/mcpoauth.go:54`).
public struct NavigationPolicy: Sendable {
    public enum Decision: Equatable, Sendable {
        /// Load it in this window.
        case allow
        /// Leave this window where it is and open the address in the default browser.
        case openExternal
        /// Load nothing.
        case deny
    }

    public enum NewWindow: Equatable, Sendable {
        /// An in-app window, sharing the session, for a sign-in that returns to the server.
        case signIn
        case openExternal
        case deny
    }

    static let mcpCallbackPath = "/api/v1/integrations/mcp/oauth/callback"
    /// The control plane's own page for registering and installing the GitHub App (`docs/github-app.md`,
    /// `internal/controlplane/clientapi/githubapp.go`).
    static let gitHubAppSetupPath = "/api/v1/integrations/github/app/setup"

    /// The GitHub App's page on server, an origin from `ServerAddress.origin`.
    public static func gitHubAppSetup(on server: URL) -> URL {
        var components = URLComponents(url: server, resolvingAgainstBaseURL: false) ?? URLComponents()
        components.path = gitHubAppSetupPath
        return components.url ?? server
    }

    /// The web client's Machines page on server, where the owner sees the node a computer was paired as (issue #2363).
    public static func machines(on server: URL) -> URL {
        var components = URLComponents(url: server, resolvingAgainstBaseURL: false) ?? URLComponents()
        components.path = "/settings/machines"
        return components.url ?? server
    }

    public let server: URL
    /// Whether a flow that returns to the server has left it and not come back yet.
    public private(set) var returning: Bool

    /// The main window, showing server.
    public init(server: URL) {
        self.server = server
        self.returning = false
    }

    /// A window opened for a sign-in that comes back to server.
    public static func returning(to server: URL) -> NavigationPolicy {
        var policy = NavigationPolicy(server: server)
        policy.returning = true
        return policy
    }

    /// A main-frame navigation's decision. Subframes are the page's own business: WebKit keeps them in the page.
    public mutating func navigation(to url: URL) -> Decision {
        if url.absoluteString == "about:blank" { return .allow }
        guard Self.isWebURL(url) else { return Self.isExternalScheme(url) ? .openExternal : .deny }
        if ServerAddress.sameOrigin(url, server) {
            returning = false
            return .allow
        }
        if returning || Self.returns(url, to: server) {
            returning = true
            return .allow
        }
        return .openExternal
    }

    /// What a request for a new window (a link with target=_blank, window.open) becomes.
    public func newWindow(for url: URL) -> NewWindow {
        if Self.isWebURL(url) {
            return Self.returns(url, to: server) ? .signIn : .openExternal
        }
        return Self.isExternalScheme(url) ? .openExternal : .deny
    }

    static func isWebURL(_ url: URL) -> Bool {
        guard let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https" else { return false }
        return url.host?.isEmpty == false && url.user == nil && url.password == nil
    }

    static func isExternalScheme(_ url: URL) -> Bool {
        let scheme = url.scheme?.lowercased()
        return scheme == "mailto" || scheme == "tel"
    }

    /// Whether the address starts a flow that ends back on the server, carrying its session cookie.
    static func returns(_ url: URL, to server: URL) -> Bool {
        guard url.scheme?.lowercased() == "https",
            let components = URLComponents(url: url, resolvingAgainstBaseURL: false)
        else { return false }
        if url.host?.lowercased() == "github.com" {
            let segments = components.path.split(separator: "/").map(String.init)
            switch segments.count {
            case 3: return segments == ["settings", "apps", "new"]
            case 4: return segments[0] == "apps" && segments[2] == "installations" && segments[3] == "new"
            case 5: return segments[0] == "organizations" && Array(segments[2...]) == ["settings", "apps", "new"]
            default: return false
            }
        }
        return (components.queryItems ?? []).contains { item in
            guard item.name == "redirect_uri", let value = item.value, let redirect = URL(string: value),
                ServerAddress.sameOrigin(redirect, server)
            else { return false }
            let path = URLComponents(url: redirect, resolvingAgainstBaseURL: false)?.path ?? ""
            return path == mcpCallbackPath || path.hasPrefix(mcpCallbackPath + "/")
        }
    }
}
