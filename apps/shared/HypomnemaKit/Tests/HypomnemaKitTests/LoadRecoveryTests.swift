import Foundation
import XCTest

@testable import HypomnemaKit

/// A network path the test moves by hand; it knows whether anyone still watches it.
@MainActor
private final class FakePath: NetworkPathWatching {
    private var continuation: AsyncStream<Bool>.Continuation?
    private(set) var subscriptions = 0
    private(set) var watching = false

    func updates() -> AsyncStream<Bool> {
        let (stream, continuation) = AsyncStream<Bool>.makeStream()
        subscriptions += 1
        watching = true
        continuation.onTermination = { [weak self] _ in
            Task { @MainActor in self?.watching = false }
        }
        self.continuation = continuation
        return stream
    }

    func send(_ satisfied: Bool) {
        continuation?.yield(satisfied)
    }
}

/// What the web view stands in for: each load is a new navigation, as WKWebView.load returns one.
@MainActor
private final class Loads {
    final class Navigation {}

    private(set) var urls: [URL] = []
    private(set) var navigations: [Navigation] = []
    var last: Navigation? { navigations.last }

    func load(_ url: URL) -> AnyObject? {
        let navigation = Navigation()
        urls.append(url)
        navigations.append(navigation)
        return navigation
    }
}

final class LoadRecoveryTests: XCTestCase {
    private let origin = URL(string: "https://hypomnema.example.com/")!

    @MainActor
    private func make(path: FakePath = FakePath()) -> (LoadRecovery, Loads) {
        let loads = Loads()
        let recovery = LoadRecovery(origin: origin, path: path, backoff: .zero) { loads.load($0) }
        return (recovery, loads)
    }

    @MainActor
    private func eventually(_ what: String, timeout: Duration = .seconds(5), _ check: () -> Bool) async {
        let deadline = ContinuousClock.now + timeout
        while !check() {
            guard ContinuousClock.now < deadline else {
                XCTFail("timed out waiting: \(what)")
                return
            }
            try? await Task.sleep(for: .milliseconds(10))
        }
    }

    /// Lets the main actor run what is queued on it, so a reload that should not come has had its chance.
    @MainActor
    private func settle() async {
        for _ in 0..<20 { await Task.yield() }
        try? await Task.sleep(for: .milliseconds(50))
    }

    @MainActor
    func testOfflineFailureOfTheCurrentNavigationShowsTheFailedState() {
        let (recovery, loads) = make()
        recovery.load(origin)
        recovery.didFail(loads.last, error: URLError(.notConnectedToInternet))
        XCTAssertEqual(recovery.state, .failed(origin))
    }

    @MainActor
    func testACancelledNavigationChangesNothing() {
        let (recovery, loads) = make()
        recovery.load(origin)
        recovery.didFail(loads.last, error: URLError(.cancelled))
        recovery.didFail(loads.last, error: NSError(domain: NSURLErrorDomain, code: NSURLErrorCancelled))
        XCTAssertEqual(recovery.state, .loading)
        XCTAssertEqual(loads.urls, [origin])
    }

    @MainActor
    func testAFailureOfANavigationThatIsNoLongerCurrentIsIgnored() {
        let (recovery, loads) = make()
        recovery.load(origin)
        let stale = loads.last
        let page = origin.appendingPathComponent("inbox")
        recovery.load(page)
        recovery.didFail(stale, error: URLError(.notConnectedToInternet))
        XCTAssertEqual(recovery.state, .loading)
        recovery.didFail(loads.last, error: URLError(.notConnectedToInternet))
        XCTAssertEqual(recovery.state, .failed(page))
    }

    @MainActor
    func testTheNetworkComingBackReloadsOnceAndNotAfterTheLoadFinished() async {
        let path = FakePath()
        let (recovery, loads) = make(path: path)
        recovery.load(origin)
        recovery.didFail(loads.last, error: URLError(.notConnectedToInternet))
        await eventually("the path is watched") { path.watching }

        path.send(false)
        path.send(true)
        await eventually("the page is loaded again") { loads.urls.count == 2 }
        XCTAssertEqual(loads.urls, [origin, origin])
        XCTAssertEqual(recovery.state, .retrying(origin))
        await settle()
        XCTAssertEqual(loads.urls.count, 2, "one satisfied path is one reload")

        recovery.didFinish(loads.last)
        XCTAssertEqual(recovery.state, .loaded)
        await eventually("the path is no longer watched") { !path.watching }
        path.send(false)
        path.send(true)
        await settle()
        XCTAssertEqual(loads.urls.count, 2, "no reload once the page has loaded")
    }

    @MainActor
    func testAReloadThatFailsAgainKeepsTheFailedStateAndRetryStillLoads() async {
        let path = FakePath()
        let (recovery, loads) = make(path: path)
        recovery.load(origin)
        recovery.didFail(loads.last, error: URLError(.cannotFindHost))
        await eventually("the path is watched") { path.watching }
        path.send(true)
        await eventually("the page is loaded again") { loads.urls.count == 2 }
        recovery.didFail(loads.last, error: URLError(.cannotFindHost))
        XCTAssertEqual(recovery.state, .failed(origin))
        XCTAssertEqual(path.subscriptions, 1)

        recovery.retry()
        XCTAssertEqual(recovery.state, .retrying(origin))
        XCTAssertEqual(loads.urls, [origin, origin, origin])
        recovery.didFinish(loads.last)
        XCTAssertEqual(recovery.state, .loaded)
    }

    @MainActor
    func testAWebContentCrashReloadsOnceAndASecondShowsTheFailedState() {
        let (recovery, loads) = make()
        recovery.load(origin)
        recovery.didFinish(loads.last)
        let page = origin.appendingPathComponent("runs")

        recovery.contentProcessDidTerminate(at: page)
        XCTAssertEqual(loads.urls, [origin, page])
        XCTAssertEqual(recovery.state, .loading)

        recovery.contentProcessDidTerminate(at: nil)
        XCTAssertEqual(recovery.state, .failed(page))
        XCTAssertEqual(loads.urls.count, 2)
    }

    @MainActor
    func testASecondCrashWithTheNetworkUpKeepsRetryUntilThePathReturns() async {
        let path = FakePath()
        let (recovery, loads) = make(path: path)
        recovery.load(origin)
        recovery.didFinish(loads.last)
        recovery.contentProcessDidTerminate(at: nil)
        recovery.contentProcessDidTerminate(at: nil)
        XCTAssertEqual(recovery.state, .failed(origin))
        await eventually("the path is watched") { path.watching }

        path.send(true)
        await settle()
        XCTAssertEqual(recovery.state, .failed(origin), "a path that was up all along is not the network coming back")
        XCTAssertEqual(loads.urls.count, 2)

        path.send(false)
        path.send(true)
        await eventually("the page is loaded again") { loads.urls.count == 3 }
        XCTAssertEqual(recovery.state, .retrying(origin))
    }

    @MainActor
    func testAFailureAfterARedirectRetriesThePageThatFailed() {
        let (recovery, loads) = make()
        recovery.load(origin)
        let redirected = origin.appendingPathComponent("redirected")
        recovery.didFail(
            loads.last, error: URLError(.notConnectedToInternet, userInfo: [NSURLErrorFailingURLErrorKey: redirected]))
        XCTAssertEqual(recovery.state, .failed(redirected))
        recovery.retry()
        XCTAssertEqual(loads.urls, [origin, redirected])
    }

    @MainActor
    func testACrashAfterTheReloadLoadedIsReloadedAgain() {
        let (recovery, loads) = make()
        recovery.load(origin)
        recovery.contentProcessDidTerminate(at: nil)
        recovery.didFinish(loads.last)
        recovery.contentProcessDidTerminate(at: nil)
        XCTAssertEqual(loads.urls, [origin, origin, origin])
        XCTAssertEqual(recovery.state, .loading)
    }
}
