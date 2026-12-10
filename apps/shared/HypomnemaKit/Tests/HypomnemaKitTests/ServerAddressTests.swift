import XCTest

@testable import HypomnemaKit

final class ServerAddressTests: XCTestCase {
    func testKeepsOnlyTheOrigin() throws {
        XCTAssertEqual(
            try ServerAddress.origin("https://Hypomnema.example.com/").absoluteString,
            "https://hypomnema.example.com/")
        XCTAssertEqual(
            try ServerAddress.origin(" hypomnema.example.com:8443 ").absoluteString,
            "https://hypomnema.example.com:8443/")
        XCTAssertEqual(
            try ServerAddress.origin("https://hypomnema.example.com:443").absoluteString,
            "https://hypomnema.example.com/")
        XCTAssertEqual(try ServerAddress.origin("http://127.0.0.1:8080").absoluteString, "http://127.0.0.1:8080/")
    }

    func testRefusesCredentialsQueriesPathsAndOtherSchemes() {
        for raw in [
            "https://user:pw@hypomnema.example.com",
            "https://hypomnema.example.com/?token=x",
            "https://hypomnema.example.com/#x",
            "https://hypomnema.example.com/app",
            "ftp://hypomnema.example.com",
            "file:///etc/hosts",
            "",
        ] {
            XCTAssertThrowsError(try ServerAddress.origin(raw), raw)
        }
    }

    func testPlainHTTPOnlyForPrivateHosts() {
        for host in [
            "127.0.0.1", "localhost", "10.0.0.7", "172.16.0.8", "192.168.0.9", "100.64.0.10",
            "studio.local", "zm.example.ts.net", "[::1]", "[fd00::1]",
        ] {
            XCTAssertNoThrow(try ServerAddress.origin("http://\(host):8080"), host)
        }
        for host in ["1.2.3.4", "100.128.0.1", "172.32.0.1", "hypomnema.example.com", "[2001:db8::1]"] {
            XCTAssertThrowsError(try ServerAddress.origin("http://\(host):8080"), host) { error in
                XCTAssertEqual(error as? ServerAddress.Problem, .publicPlaintext, host)
            }
        }
    }

    func testSameOriginComparesSchemeHostAndPort() throws {
        let server = try ServerAddress.origin("https://zm.example.com")
        XCTAssertTrue(ServerAddress.sameOrigin(URL(string: "https://zm.example.com:443/runs")!, server))
        XCTAssertFalse(ServerAddress.sameOrigin(URL(string: "http://zm.example.com/")!, server))
        XCTAssertFalse(ServerAddress.sameOrigin(URL(string: "https://zm.example.com:8443/")!, server))
        XCTAssertFalse(ServerAddress.sameOrigin(URL(string: "https://evil.zm.example.com/")!, server))
    }
}
