import Foundation

/// Whether the network path is usable: the current state first, then each change (NWPathMonitor's
/// `status == .satisfied` in the app; OpenClaw `GatewayNetworkPath.swift:57-83`, injected for tests as in
/// `GatewayChannel.swift:76,145`).
@MainActor
public protocol NetworkPathWatching {
    func updates() -> AsyncStream<Bool>
}

/// What the main window does when the web client does not load: a failed navigation shows the failed state, which a
/// Retry or the network coming back loads again; a crashed WebContent process is reloaded once (issue #2668).
///
/// From OpenClaw: a failed navigation goes to one failure path (`ChatInlineWidgetView.swift:753-760`), failures of a
/// navigation that is no longer the current one are ignored (iOS `AuthenticatedControlUIWebView.swift:639-651`), and a
/// WebContent crash reloads once, a second going to the failure path (`ChatInlineWidgetView.swift:790-797`).
/// WKNavigationDelegate reports main-frame navigations only, so every failure here is the page's.
@MainActor
public final class LoadRecovery {
    public enum State: Equatable, Sendable {
        case loading
        case loaded
        /// The page at the URL did not load; the window shows why, with Retry.
        case failed(URL)
        /// The failed page is being loaded again; the window still shows the failure until it loads.
        case retrying(URL)
    }

    public private(set) var state: State = .loading {
        didSet {
            if state != oldValue { onChange?(state) }
        }
    }
    public var onChange: ((State) -> Void)?

    private let origin: URL
    private let path: any NetworkPathWatching
    private let backoff: Duration
    private let loader: (URL) -> AnyObject?
    /// The navigation whose outcome counts; a WKNavigation in the app.
    private var current: AnyObject?
    private var lastURL: URL?
    private var reloadedAfterCrash = false
    private var watch: Task<Void, Never>?
    private var pendingReload: Task<Void, Never>?
    private var pathSatisfied = false

    /// - Parameters:
    ///   - backoff: how long a satisfied path waits before the reload: a path can be satisfied before DNS answers.
    ///   - load: loads a URL in the web view and returns its navigation.
    public init(
        origin: URL, path: any NetworkPathWatching, backoff: Duration, load: @escaping (URL) -> AnyObject?
    ) {
        self.origin = origin
        self.path = path
        self.backoff = backoff
        self.loader = load
    }

    deinit {
        watch?.cancel()
        pendingReload?.cancel()
    }

    /// Loads a page of the server, the first one or one the app opens.
    public func load(_ url: URL) {
        lastURL = url
        current = loader(url)
    }

    /// The Retry button.
    public func retry() {
        guard let url = failedURL else { return }
        state = .retrying(url)
        load(url)
    }

    /// A navigation started, the app's or the page's own; it is now the current one.
    public func didStart(_ navigation: AnyObject?, url: URL?) {
        current = navigation
        if let url { lastURL = url }
    }

    public func didFinish(_ navigation: AnyObject?) {
        guard navigation === current else { return }
        reloadedAfterCrash = false
        stopWatching()
        state = .loaded
    }

    /// A navigation failed, before or after it committed.
    public func didFail(_ navigation: AnyObject?, error: any Error) {
        guard navigation === current, !Self.isCancellation(error) else { return }
        // After a redirect the error names the page that failed; lastURL is still the one the navigation started at.
        let failing = (error as NSError).userInfo[NSURLErrorFailingURLErrorKey] as? URL
        fail(failing ?? lastURL ?? origin, pathMayHaveReturned: true)
    }

    /// The WebContent process ended; url is the page it showed, when the web view still knows it.
    public func contentProcessDidTerminate(at url: URL?) {
        current = nil
        let page = url ?? lastURL ?? origin
        if reloadedAfterCrash {
            fail(page, pathMayHaveReturned: false)
            return
        }
        reloadedAfterCrash = true
        if failedURL == nil { state = .loading }
        load(page)
    }

    private var failedURL: URL? {
        switch state {
        case .failed(let url), .retrying(let url): url
        case .loading, .loaded: nil
        }
    }

    /// pathMayHaveReturned: whether a first satisfied path reloads. A network failure says the path was down, so a
    /// satisfied one is the network back; a crash says nothing about the network, so only a later change counts.
    private func fail(_ url: URL, pathMayHaveReturned: Bool) {
        state = .failed(url)
        startWatching(firstSatisfiedReloads: pathMayHaveReturned)
    }

    /// Another cancelled navigation took this one's place: not a failure (NSURLErrorCancelled, -999).
    static func isCancellation(_ error: any Error) -> Bool {
        if let error = error as? URLError { return error.code == .cancelled }
        let error = error as NSError
        return error.domain == NSURLErrorDomain && error.code == NSURLErrorCancelled
    }

    private func startWatching(firstSatisfiedReloads: Bool) {
        guard watch == nil else { return }
        pathSatisfied = !firstSatisfiedReloads
        let updates = path.updates()
        watch = Task { [weak self] in
            for await satisfied in updates {
                self?.pathChanged(satisfied)
            }
        }
    }

    private func stopWatching() {
        watch?.cancel()
        watch = nil
        pendingReload?.cancel()
        pendingReload = nil
    }

    /// After a network failure a first satisfied path also reloads: the network may have come back between the failure
    /// and the watch.
    private func pathChanged(_ satisfied: Bool) {
        let wasSatisfied = pathSatisfied
        pathSatisfied = satisfied
        guard satisfied else {
            pendingReload?.cancel()
            pendingReload = nil
            return
        }
        guard !wasSatisfied, pendingReload == nil else { return }
        let backoff = backoff
        pendingReload = Task { [weak self] in
            do {
                try await Task.sleep(for: backoff)
            } catch {
                return
            }
            self?.reloadAfterPathReturned()
        }
    }

    private func reloadAfterPathReturned() {
        pendingReload = nil
        guard pathSatisfied, case .failed = state else { return }
        retry()
    }
}
