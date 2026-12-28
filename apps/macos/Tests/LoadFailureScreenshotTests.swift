import AppKit
import HypomnemaKit
import Network
import WebKit
import XCTest
import os

@testable import Hypomnema

/// A network path the test moves by hand.
@MainActor
private final class ManualPath: NetworkPathWatching {
    private var continuation: AsyncStream<Bool>.Continuation?

    func updates() -> AsyncStream<Bool> {
        let (stream, continuation) = AsyncStream<Bool>.makeStream()
        self.continuation = continuation
        return stream
    }

    func send(_ satisfied: Bool) {
        continuation?.yield(satisfied)
    }
}

/// A web server on this Mac that drops every connection while it is offline and serves one page once online.
private final class FlakyServer: Sendable {
    private let listener: NWListener
    private let online = OSAllocatedUnfairLock(initialState: false)

    init() throws {
        listener = try NWListener(using: .tcp, on: .any)
    }

    /// Starts listening and returns the port.
    func start(page: String) async throws -> UInt16 {
        let body = Data(page.utf8)
        let head = [
            "HTTP/1.1 200 OK", "Content-Type: text/html; charset=utf-8", "Content-Length: \(body.count)",
            "Connection: close",
        ]
        var response = Data((head.joined(separator: "\r\n") + "\r\n\r\n").utf8)
        response.append(body)
        let online = online
        listener.newConnectionHandler = { [response] connection in
            connection.start(queue: .global())
            guard online.withLock({ $0 }) else {
                connection.cancel()
                return
            }
            connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { _, _, _, _ in
                connection.send(content: response, completion: .contentProcessed { _ in connection.cancel() })
            }
        }
        let listener = listener
        return try await withCheckedThrowingContinuation { continuation in
            listener.stateUpdateHandler = { state in
                switch state {
                case .ready:
                    listener.stateUpdateHandler = nil
                    continuation.resume(returning: listener.port?.rawValue ?? 0)
                case .failed(let error):
                    listener.stateUpdateHandler = nil
                    continuation.resume(throwing: error)
                default:
                    break
                }
            }
            listener.start(queue: .global())
        }
    }

    func setOnline(_ value: Bool) {
        online.withLock { $0 = value }
    }

    func stop() {
        listener.cancel()
    }
}

/// Stands between the web view and its window controller, keeping each navigation callback for a failure's report.
private final class NavigationRecorder: NSObject, WKNavigationDelegate {
    private let controller: WebWindowController
    private let started = ContinuousClock.now
    private(set) var callbacks: [String] = []

    init(_ controller: WebWindowController) {
        self.controller = controller
    }

    private func record(_ callback: String, _ navigation: WKNavigation?, _ detail: String = "") {
        let id = navigation.map { String(describing: ObjectIdentifier($0)) } ?? "nil"
        callbacks.append("+\(ContinuousClock.now - started) \(callback) navigation=\(id) \(detail)")
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        let policy = await controller.webView(webView, decidePolicyFor: action)
        record("decidePolicyFor", nil, "url=\(String(describing: action.request.url)) policy=\(policy.rawValue)")
        return policy
    }

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation?) {
        record("didStartProvisionalNavigation", navigation, "url=\(String(describing: webView.url))")
        controller.webView(webView, didStartProvisionalNavigation: navigation)
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation?) {
        record("didCommit", navigation)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation?) {
        record("didFinish", navigation)
        controller.webView(webView, didFinish: navigation)
    }

    func webView(
        _ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation?, withError error: any Error
    ) {
        record("didFailProvisionalNavigation", navigation, "error=\(error as NSError)")
        controller.webView(webView, didFailProvisionalNavigation: navigation, withError: error)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation?, withError error: any Error) {
        record("didFail", navigation, "error=\(error as NSError)")
        controller.webView(webView, didFail: navigation, withError: error)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        record("webContentProcessDidTerminate", nil)
        controller.webViewWebContentProcessDidTerminate(webView)
    }
}

/// The main window when the web client does not load, and after the network comes back (issue #2668), at the
/// window's default size and at its minimum, kept as the pull request's screenshots.
final class LoadFailureScreenshotTests: XCTestCase {
    private static let page = """
        <!doctype html><html><head><meta charset="utf-8"><title>Hypomnema</title></head>
        <body style="font: 15px -apple-system, sans-serif; margin: 40px; color: #1d1d1f">
        <h1 style="font-size: 24px">Hypomnema</h1><p>The web client loaded once the network came back.</p>
        </body></html>
        """

    @MainActor
    private func eventually(
        _ what: String, timeout: Duration = .seconds(30), report: () -> String, _ check: () -> Bool
    ) async {
        let deadline = ContinuousClock.now + timeout
        while !check() {
            guard ContinuousClock.now < deadline else {
                XCTFail("timed out waiting: \(what)\n\(report())")
                return
            }
            try? await Task.sleep(for: .milliseconds(50))
        }
    }

    @MainActor
    private func attach(_ image: NSImage, _ name: String) {
        let attachment = XCTAttachment(image: image)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }

    @MainActor
    func testTheFailedLoadAndItsRecovery() async throws {
        let server = try FlakyServer()
        let port = try await server.start(page: Self.page)
        defer { server.stop() }
        let origin = try XCTUnwrap(URL(string: "http://127.0.0.1:\(port)/"))
        let session = StoredSession(
            origin: origin, name: "hypomnema_session", value: "screenshot", expires: nil, secure: false)
        let sizes: [(String, NSSize?)] = [("", NSSize(width: 1280, height: 820)), ("-480", nil)]
        for (index, (suffix, size)) in sizes.enumerated() {
            server.setOnline(false)
            let path = ManualPath()
            let controller = WebWindowController(session: session, path: path, reloadBackoff: .zero)
            let window = try XCTUnwrap(controller.window)
            if let size {
                window.setContentSize(size)
            } else {
                window.setFrame(NSRect(origin: window.frame.origin, size: window.minSize), display: true)
            }
            controller.showWindow(nil)
            let recovery = try XCTUnwrap(controller.recovery)
            // Set before the first load, which the controller starts in a task of its own.
            let recorder = NavigationRecorder(controller)
            controller.webView.navigationDelegate = recorder
            let report = {
                (["window \(index) \(window.frame.size), recovery state: \(recovery.state)"] + recorder.callbacks)
                    .joined(separator: "\n")
            }

            await eventually("the load fails", report: report) { recovery.state == .failed(origin) }
            let content = try XCTUnwrap(window.contentView)
            content.layoutSubtreeIfNeeded()
            let bitmap = try XCTUnwrap(content.bitmapImageRepForCachingDisplay(in: content.bounds))
            content.cacheDisplay(in: content.bounds, to: bitmap)
            let offline = NSImage(size: content.bounds.size)
            offline.addRepresentation(bitmap)
            attach(offline, String(format: "%02d-load-offline%@", 50 + index, suffix))

            server.setOnline(true)
            path.send(false)
            path.send(true)
            await eventually("the page loads again", report: report) { recovery.state == .loaded }
            let failure = try XCTUnwrap(content.subviews.first { $0 is LoadFailureView })
            XCTAssertTrue(failure.isHidden)
            let recovered = try await controller.webView.takeSnapshot(configuration: nil)
            attach(recovered, String(format: "%02d-load-recovered%@", 52 + index, suffix))
            controller.close()
        }
        await WebWindowController.forget(server: origin)
    }
}
