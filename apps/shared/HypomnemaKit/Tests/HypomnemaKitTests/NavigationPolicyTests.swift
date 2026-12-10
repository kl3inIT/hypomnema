import XCTest

@testable import HypomnemaKit

final class NavigationPolicyTests: XCTestCase {
    let server = URL(string: "https://zm.example.com/")!

    private func url(_ raw: String) -> URL { URL(string: raw)! }

    func testTheServerStaysInTheWindow() {
        var policy = NavigationPolicy(server: server)
        XCTAssertEqual(policy.navigation(to: url("https://zm.example.com/runs/1")), .allow)
        XCTAssertEqual(policy.navigation(to: url("about:blank")), .allow)
    }

    func testOtherOriginsOpenInTheBrowser() {
        var policy = NavigationPolicy(server: server)
        for raw in [
            "https://docs.example.com/",
            "http://zm.example.com/",
            "https://zm.example.com:8443/",
            "https://evil.zm.example.com/",
            "https://github.com/kl3inIT/hypomnema/pull/1",
            "mailto:owner@example.com",
        ] {
            XCTAssertEqual(policy.navigation(to: url(raw)), .openExternal, raw)
        }
        XCTAssertEqual(policy.navigation(to: url("file:///etc/hosts")), .deny)
        XCTAssertEqual(policy.navigation(to: url("javascript:alert(1)")), .deny)
        XCTAssertEqual(policy.navigation(to: url("https://user:pw@zm.example.com/")), .deny)
    }

    func testAGitHubAppInstallStaysInTheWindowUntilItReturns() {
        var policy = NavigationPolicy(server: server)
        for raw in [
            "https://github.com/apps/hypomnema-zm/installations/new",
            "https://github.com/login?return_to=%2Fapps%2Fhypomnema-zm",
            "https://github.com/sessions/two-factor",
            "https://github.com/apps/hypomnema-zm/installations/select_target",
        ] {
            XCTAssertEqual(policy.navigation(to: url(raw)), .allow, raw)
        }
        XCTAssertEqual(
            policy.navigation(
                to: url("https://zm.example.com/api/v1/integrations/github/app/installed?installation_id=1")),
            .allow)
        // Back on the server, the flow is over.
        XCTAssertEqual(policy.navigation(to: url("https://github.com/sessions/two-factor")), .openExternal)
    }

    func testTheGitHubAppPageIsOnTheServerAndStaysInTheWindow() {
        XCTAssertEqual(
            NavigationPolicy.gitHubAppSetup(on: server).absoluteString,
            "https://zm.example.com/api/v1/integrations/github/app/setup")
        XCTAssertEqual(
            NavigationPolicy.gitHubAppSetup(on: url("http://127.0.0.1:8080/")).absoluteString,
            "http://127.0.0.1:8080/api/v1/integrations/github/app/setup")
        var policy = NavigationPolicy(server: server)
        XCTAssertEqual(policy.navigation(to: NavigationPolicy.gitHubAppSetup(on: server)), .allow)
    }

    func testTheMachinesPageIsOnTheServerAndStaysInTheWindow() {
        XCTAssertEqual(
            NavigationPolicy.machines(on: url("http://127.0.0.1:4180/")).absoluteString,
            "http://127.0.0.1:4180/settings/machines")
        var policy = NavigationPolicy(server: server)
        XCTAssertEqual(policy.navigation(to: NavigationPolicy.machines(on: server)), .allow)
    }

    func testGitHubAppRegistrationStartsAReturningFlow() {
        for raw in [
            "https://github.com/settings/apps/new?state=abc",
            "https://github.com/organizations/acme/settings/apps/new?state=abc",
        ] {
            var policy = NavigationPolicy(server: server)
            XCTAssertEqual(policy.navigation(to: url(raw)), .allow, raw)
            XCTAssertTrue(policy.returning, raw)
        }
    }

    func testAnMCPSignInOpensAnInAppWindowAndOnlyForThisServer() {
        let policy = NavigationPolicy(server: server)
        let callback = "https%3A%2F%2Fzm.example.com%2Fapi%2Fv1%2Fintegrations%2Fmcp%2Foauth%2Fcallback"
        XCTAssertEqual(
            policy.newWindow(for: url("https://auth.example.com/authorize?redirect_uri=\(callback)")),
            .signIn)
        XCTAssertEqual(
            policy.newWindow(for: url("https://auth.example.com/authorize?redirect_uri=\(callback)%2Fab12")),
            .signIn)
        let elsewhere = "https%3A%2F%2Fevil.example.com%2Fapi%2Fv1%2Fintegrations%2Fmcp%2Foauth%2Fcallback"
        XCTAssertEqual(
            policy.newWindow(for: url("https://auth.example.com/authorize?redirect_uri=\(elsewhere)")),
            .openExternal)
        let otherPath = "https%3A%2F%2Fzm.example.com%2Fsomewhere"
        XCTAssertEqual(
            policy.newWindow(for: url("https://auth.example.com/authorize?redirect_uri=\(otherPath)")),
            .openExternal)
        XCTAssertEqual(
            policy.newWindow(for: url("http://auth.example.com/authorize?redirect_uri=\(callback)")),
            .openExternal)
    }

    func testNewWindowsOpenInTheBrowser() {
        let policy = NavigationPolicy(server: server)
        XCTAssertEqual(policy.newWindow(for: url("https://docs.example.com/")), .openExternal)
        XCTAssertEqual(policy.newWindow(for: url("https://zm.example.com/artifacts/1")), .openExternal)
        XCTAssertEqual(policy.newWindow(for: url("mailto:owner@example.com")), .openExternal)
        XCTAssertEqual(policy.newWindow(for: url("file:///etc/hosts")), .deny)
    }

    func testASignInWindowFollowsTheProvider() {
        var policy = NavigationPolicy.returning(to: server)
        XCTAssertEqual(policy.navigation(to: url("https://auth.example.com/login")), .allow)
        XCTAssertEqual(
            policy.navigation(to: url("https://zm.example.com/api/v1/integrations/mcp/oauth/callback")),
            .allow)
        XCTAssertEqual(policy.navigation(to: url("https://docs.example.com/")), .openExternal)
    }
}
