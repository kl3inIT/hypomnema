import XCTest

@testable import HypomnemaKit

#if canImport(FoundationNetworking)
    import FoundationNetworking
#endif

final class StoredSessionTests: XCTestCase {
    let origin = URL(string: "https://zm.example.com/")!

    func testReadsTheServersSessionCookie() throws {
        // The header internal/controlplane/clientapi/session.go's cookieFor writes over HTTPS.
        let header =
            "__Host-hypomnema_session=c2VjcmV0; Path=/; Expires=Wed, 06 Jan 2027 10:00:00 GMT; "
            + "HttpOnly; Secure; SameSite=Lax"
        let session = try XCTUnwrap(StoredSession(setCookie: header, origin: origin))
        XCTAssertEqual(session.name, "__Host-hypomnema_session")
        XCTAssertEqual(session.value, "c2VjcmV0")
        XCTAssertTrue(session.secure)
        XCTAssertEqual(session.expires, Date(timeIntervalSince1970: 1_799_229_600))
        XCTAssertEqual(session.cookieHeader, "__Host-hypomnema_session=c2VjcmV0")
    }

    func testIgnoresOtherCookies() {
        XCTAssertNil(StoredSession(setCookie: "theme=dark; Path=/", origin: origin))
        XCTAssertNil(StoredSession(setCookie: "hypomnema_session=; Path=/; Max-Age=0", origin: origin))
    }

    func testTheWebViewCookieIsForTheServersHostAlone() throws {
        let session = StoredSession(
            origin: origin, name: "__Host-hypomnema_session", value: "s", expires: Date(timeIntervalSinceNow: 3600),
            secure: true)
        let cookie = try XCTUnwrap(session.cookie)
        XCTAssertEqual(cookie.domain, "zm.example.com")
        XCTAssertEqual(cookie.path, "/")
        XCTAssertTrue(cookie.isSecure)
        XCTAssertTrue(cookie.isHTTPOnly)
        XCTAssertFalse(cookie.isSessionOnly)
        // A host-only cookie: no leading dot, so no subdomain receives it.
        XCTAssertFalse(cookie.domain.hasPrefix("."))
    }

    func testExpiry() {
        let now = Date()
        var session = StoredSession(origin: origin, name: "hypomnema_session", value: "s", expires: nil, secure: false)
        XCTAssertFalse(session.isExpired(at: now))
        session.expires = now.addingTimeInterval(-1)
        XCTAssertTrue(session.isExpired(at: now))
    }
}
