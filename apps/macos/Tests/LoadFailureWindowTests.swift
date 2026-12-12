import AppKit
import Darwin
import HypomnemaKit
import XCTest

@testable import Hypomnema

/// The main window, made as the app makes it, when its server does not answer: it shows Retry instead of staying
/// white (issue #2668).
final class LoadFailureWindowTests: XCTestCase {
    /// A port of this Mac that nothing listens on: bound to take a free one, then closed.
    private func closedPort() throws -> UInt16 {
        let fd = Darwin.socket(AF_INET, SOCK_STREAM, 0)
        XCTAssertGreaterThanOrEqual(fd, 0)
        defer { Darwin.close(fd) }
        var address = sockaddr_in()
        address.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        address.sin_family = sa_family_t(AF_INET)
        address.sin_addr.s_addr = inet_addr("127.0.0.1")
        var length = socklen_t(MemoryLayout<sockaddr_in>.size)
        let bound = withUnsafeMutablePointer(to: &address) { pointer in
            pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) { address in
                Darwin.bind(fd, address, length) == 0 && Darwin.getsockname(fd, address, &length) == 0
            }
        }
        XCTAssertTrue(bound)
        return UInt16(bigEndian: address.sin_port)
    }

    @MainActor
    private func visibleButtons(in view: NSView) -> [NSButton] {
        guard !view.isHidden else { return [] }
        let own = (view as? NSButton).map { [$0] } ?? []
        return own + view.subviews.flatMap { visibleButtons(in: $0) }
    }

    @MainActor
    func testAServerThatDoesNotAnswerShowsRetry() async throws {
        let port = try closedPort()
        let origin = try XCTUnwrap(URL(string: "http://127.0.0.1:\(port)/"))
        let session = StoredSession(
            origin: origin, name: "hypomnema_session", value: "window-test", expires: nil, secure: false)
        let controller = WebWindowController(session: session)
        controller.showWindow(nil)
        let content = try XCTUnwrap(controller.window?.contentView)

        let deadline = ContinuousClock.now + .seconds(30)
        while !visibleButtons(in: content).contains(where: { $0.title == "Retry" }) {
            guard ContinuousClock.now < deadline else {
                XCTFail("the window shows no Retry after its load failed")
                break
            }
            try await Task.sleep(for: .milliseconds(100))
        }
        controller.close()
        await WebWindowController.forget(server: origin)
    }
}
