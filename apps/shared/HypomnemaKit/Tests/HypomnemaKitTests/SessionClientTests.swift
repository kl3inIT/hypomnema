import Foundation
import HTTPTypes
import OpenAPIRuntime
import XCTest

@testable import HypomnemaKit

/// A stand-in for the network: the real generated client and middleware run, and the server's answer is given.
private actor FakeTransport: ClientTransport {
    let answer: (HTTPResponse, String?)
    private(set) var requests: [(HTTPRequest, String?, URL)] = []

    init(_ status: HTTPResponse.Status, headers: HTTPFields = [:], body: String? = nil) {
        answer = (HTTPResponse(status: status, headerFields: headers), body)
    }

    func send(_ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID _: String) async throws
        -> (HTTPResponse, HTTPBody?)
    {
        var sent: String?
        if let body { sent = try await String(collecting: body, upTo: 1 << 20) }
        requests.append((request, sent, baseURL))
        return (answer.0, answer.1.map { HTTPBody($0) })
    }
}

private struct DownTransport: ClientTransport {
    func send(_: HTTPRequest, body _: HTTPBody?, baseURL _: URL, operationID _: String) async throws
        -> (HTTPResponse, HTTPBody?)
    {
        throw URLError(.cannotConnectToHost)
    }
}

final class SessionClientTests: XCTestCase {
    let origin = URL(string: "https://zm.example.com/")!

    func testSignInPostsTheCredentialsAndKeepsTheCookie() async throws {
        let transport = FakeTransport(
            .noContent,
            headers: [
                .setCookie: "__Host-hypomnema_session=abc; Path=/; HttpOnly; Secure; SameSite=Lax"
            ])
        let session = try await SessionClient(origin: origin, transport: transport)
            .signIn(username: "owner", password: "pw")
        XCTAssertEqual(session.value, "abc")
        XCTAssertEqual(session.origin, origin)
        let sent = await transport.requests.first
        let (request, body, baseURL) = try XCTUnwrap(sent)
        XCTAssertEqual(request.method, .post)
        XCTAssertEqual(baseURL.absoluteString, "https://zm.example.com/api/v1")
        XCTAssertEqual(request.path, "/session")
        let credentials = try JSONSerialization.jsonObject(with: Data(XCTUnwrap(body).utf8)) as? [String: String]
        XCTAssertEqual(credentials, ["username": "owner", "password": "pw"])
        XCTAssertNil(request.headerFields[.cookie])
    }

    func testAWrongPasswordSaysWhatTheServerSaid() async {
        let transport = FakeTransport(
            .unauthorized, headers: [.contentType: "application/json"],
            body: #"{"code":"unauthorized","message":"wrong name or password"}"#)
        do {
            _ = try await SessionClient(origin: origin, transport: transport).signIn(username: "owner", password: "x")
            XCTFail("signed in")
        } catch {
            XCTAssertEqual(error as? SessionClient.Failure, .rejected("wrong name or password"))
        }
    }

    func testASignInWithoutACookieFails() async {
        let transport = FakeTransport(.noContent)
        do {
            _ = try await SessionClient(origin: origin, transport: transport).signIn(username: "owner", password: "x")
            XCTFail("signed in")
        } catch {
            XCTAssertEqual(error as? SessionClient.Failure, .noSession)
        }
    }

    func testAKeptSessionIsCheckedWithItsCookie() async throws {
        let session = StoredSession(
            origin: origin, name: "__Host-hypomnema_session", value: "abc", expires: nil, secure: true)
        let ok = FakeTransport(
            .ok, headers: [.contentType: "application/json"], body: #"{"id":"u1","name":"owner","kind":"owner"}"#)
        let valid = await SessionClient(origin: origin, transport: ok).isValid(session)
        XCTAssertTrue(valid)
        let request = await ok.requests.first
        XCTAssertEqual(request?.0.headerFields[.cookie], "__Host-hypomnema_session=abc")
        XCTAssertEqual(request?.0.path, "/me")
        XCTAssertEqual(request?.2.absoluteString, "https://zm.example.com/api/v1")

        let gone = FakeTransport(
            .unauthorized, headers: [.contentType: "application/json"],
            body: #"{"code":"unauthorized","message":"sign in"}"#)
        let stillValid = await SessionClient(origin: origin, transport: gone).isValid(session)
        XCTAssertFalse(stillValid)
    }

    func testTheStatusSaysWhetherTheServerTakesTheSession() async {
        let session = StoredSession(
            origin: origin, name: "__Host-hypomnema_session", value: "abc", expires: nil, secure: true)
        let me = FakeTransport(
            .ok, headers: [.contentType: "application/json"], body: #"{"id":"u1","name":"owner","kind":"owner"}"#)
        let refused = FakeTransport(
            .unauthorized, headers: [.contentType: "application/json"],
            body: #"{"code":"unauthorized","message":"sign in"}"#)

        let connected = await SessionClient(origin: origin, transport: me).status(of: session)
        XCTAssertEqual(connected, .connected)
        let expired = await SessionClient(origin: origin, transport: refused).status(of: session)
        XCTAssertEqual(expired, .sessionExpired)
        let signedOut = await SessionClient(origin: origin, transport: refused).status(of: nil)
        XCTAssertEqual(signedOut, .signedOut)
        let lastRequest = await refused.requests.last
        XCTAssertNil(lastRequest?.0.headerFields[.cookie])
    }

    func testAnExpiredCookieIsExpiredWithoutAsking() async {
        let session = StoredSession(
            origin: origin, name: "hypomnema_session", value: "abc", expires: Date(timeIntervalSince1970: 0),
            secure: false)
        let me = FakeTransport(.ok)
        let status = await SessionClient(origin: origin, transport: me).status(of: session)
        XCTAssertEqual(status, .sessionExpired)
        let asked = await me.requests
        XCTAssertTrue(asked.isEmpty)
    }

    func testAServerThatIsDownOrIsNotHypomnemaIsUnreachable() async {
        let down = await SessionClient(origin: origin, transport: DownTransport()).status(of: nil)
        guard case .unreachable = down else { return XCTFail("got \(down)") }
        let other = await SessionClient(origin: origin, transport: FakeTransport(.notFound)).status(of: nil)
        XCTAssertEqual(other, .unreachable("The server answered 404."))
        let bare = await SessionClient(origin: origin, transport: FakeTransport(.unauthorized)).status(of: nil)
        XCTAssertEqual(bare, .signedOut, "a 401 without a body still answers")
    }
}
