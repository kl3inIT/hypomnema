import AppKit
import CryptoKit
import HypomnemaKit
import WebKit

/// A window showing the server's web client in a WKWebView, its session set as a cookie for the server's origin
/// only (OpenClaw `ControlUIDocumentHost.swift:58-72`, `DashboardBrowserSessionStore.swift:191`). Links to other
/// origins open in the default browser, except flows that return to the server (`NavigationPolicy`).
@MainActor
final class WebWindowController: NSWindowController, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate {
    let webView: WKWebView
    private var policy: NavigationPolicy
    /// The sign-in windows this window opened, kept until they close.
    private var signInWindows: [WebWindowController] = []
    private var onClose: (() -> Void)?

    /// The main window, signed in with session. path tells it when the network is back after a failed load;
    /// reloadBackoff is how long it waits then, since a satisfied path can come before DNS answers (issue #2668).
    convenience init(
        session: StoredSession, path: any NetworkPathWatching = SystemNetworkPath(),
        reloadBackoff: Duration = .seconds(3)
    ) {
        let configuration = WKWebViewConfiguration()
        configuration.websiteDataStore = Self.dataStore(for: session.origin)
        self.init(
            configuration: configuration, policy: NavigationPolicy(server: session.origin),
            title: "Hypomnema", autosave: "main")
        window?.setAccessibilityIdentifier("main-window")
        let webView = webView
        let recovery = LoadRecovery(origin: session.origin, path: path, backoff: reloadBackoff) { url in
            webView.load(URLRequest(url: url))
        }
        self.recovery = recovery
        let failure = LoadFailureView(frame: webView.frame)
        failure.autoresizingMask = [.width, .height]
        failure.isHidden = true
        failure.onRetry = { [weak recovery] in recovery?.retry() }
        webView.superview?.addSubview(failure)
        recovery.onChange = { state in
            switch state {
            case .failed(let url):
                failure.show(url, retrying: false)
                failure.isHidden = false
            case .retrying(let url):
                failure.show(url, retrying: true)
                failure.isHidden = false
            case .loading, .loaded:
                failure.isHidden = true
            }
        }
        Task { @MainActor in
            if let cookie = session.cookie {
                await configuration.websiteDataStore.httpCookieStore.setCookie(cookie)
            }
            recovery.load(session.origin)
        }
    }

    var server: URL { policy.server }
    /// The main window's: what a failed or crashed load does. Sign-in windows have none.
    private(set) var recovery: LoadRecovery?

    /// Shows a page of the server in this window.
    func open(_ url: URL) {
        if let recovery {
            recovery.load(url)
        } else {
            webView.load(URLRequest(url: url))
        }
    }

    private init(configuration: WKWebViewConfiguration, policy: NavigationPolicy, title: String, autosave: String?) {
        configuration.preferences.javaScriptCanOpenWindowsAutomatically = false
        configuration.preferences.isElementFullscreenEnabled = true
        webView = WKWebView(frame: NSRect(x: 0, y: 0, width: 1280, height: 820), configuration: configuration)
        webView.allowsBackForwardNavigationGestures = true
        self.policy = policy
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 1280, height: 820),
            styleMask: [.titled, .closable, .miniaturizable, .resizable], backing: .buffered, defer: false)
        window.title = title
        let content = NSView(frame: webView.frame)
        webView.autoresizingMask = [.width, .height]
        content.addSubview(webView)
        window.contentView = content
        window.isReleasedWhenClosed = false
        window.minSize = NSSize(width: 480, height: 480)
        window.center()
        if let autosave { window.setFrameAutosaveName(autosave) }
        super.init(window: window)
        window.delegate = self
        webView.navigationDelegate = self
        webView.uiDelegate = self
    }

    @available(*, unavailable)
    required init?(coder _: NSCoder) {
        fatalError("not used")
    }

    /// The website data of one server, kept apart from any other server's (macOS 14's
    /// `WKWebsiteDataStore(forIdentifier:)`; OpenClaw `DashboardBrowserSessionStore.swift:127`).
    static func dataStore(for origin: URL) -> WKWebsiteDataStore {
        WKWebsiteDataStore(forIdentifier: identifier(for: origin))
    }

    /// Removes a server's website data, its cookies with it, after a sign-out.
    static func forget(server origin: URL) async {
        try? await WKWebsiteDataStore.remove(forIdentifier: identifier(for: origin))
    }

    private static func identifier(for origin: URL) -> UUID {
        var bytes = Array(SHA256.hash(data: Data(origin.absoluteString.utf8)).prefix(16))
        bytes[6] = (bytes[6] & 0x0F) | 0x50
        bytes[8] = (bytes[8] & 0x3F) | 0x80
        return UUID(
            uuid: (
                bytes[0], bytes[1], bytes[2], bytes[3], bytes[4], bytes[5], bytes[6], bytes[7],
                bytes[8], bytes[9], bytes[10], bytes[11], bytes[12], bytes[13], bytes[14], bytes[15]
            ))
    }

    // MARK: WKNavigationDelegate

    func webView(_: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        guard let url = action.request.url else { return .cancel }
        if let frame = action.targetFrame, !frame.isMainFrame {
            let scheme = url.scheme?.lowercased() ?? ""
            return ["http", "https", "about", "blob", "data"].contains(scheme) ? .allow : .cancel
        }
        switch policy.navigation(to: url) {
        case .allow:
            return .allow
        case .openExternal:
            NSWorkspace.shared.open(url)
            return .cancel
        case .deny:
            return .cancel
        }
    }

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation?) {
        recovery?.didStart(navigation, url: webView.url)
    }

    func webView(_: WKWebView, didFinish navigation: WKNavigation?) {
        recovery?.didFinish(navigation)
    }

    func webView(_: WKWebView, didFailProvisionalNavigation navigation: WKNavigation?, withError error: any Error) {
        recovery?.didFail(navigation, error: error)
    }

    func webView(_: WKWebView, didFail navigation: WKNavigation?, withError error: any Error) {
        recovery?.didFail(navigation, error: error)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        recovery?.contentProcessDidTerminate(at: webView.url)
    }

    // MARK: WKUIDelegate

    func webView(
        _: WKWebView, createWebViewWith configuration: WKWebViewConfiguration, for action: WKNavigationAction,
        windowFeatures _: WKWindowFeatures
    ) -> WKWebView? {
        guard let url = action.request.url else { return nil }
        switch policy.newWindow(for: url) {
        case .signIn:
            // WebKit loads the request into the returned view, which shares this window's data store and so its
            // session cookie for the callback.
            let signIn = WebWindowController(
                configuration: configuration, policy: .returning(to: policy.server), title: "Sign in", autosave: nil)
            signIn.window?.setContentSize(NSSize(width: 720, height: 760))
            signIn.onClose = { [weak self, weak signIn] in
                self?.signInWindows.removeAll { $0 === signIn }
            }
            signInWindows.append(signIn)
            signIn.showWindow(nil)
            return signIn.webView
        case .openExternal:
            NSWorkspace.shared.open(url)
            return nil
        case .deny:
            return nil
        }
    }

    func webViewDidClose(_: WKWebView) {
        close()
    }

    func webView(
        _: WKWebView, runJavaScriptAlertPanelWithMessage message: String, initiatedByFrame _: WKFrameInfo
    ) async {
        let alert = NSAlert()
        alert.messageText = message
        alert.runModal()
    }

    func webView(
        _: WKWebView, runJavaScriptConfirmPanelWithMessage message: String, initiatedByFrame _: WKFrameInfo
    ) async
        -> Bool
    {
        let alert = NSAlert()
        alert.messageText = message
        alert.addButton(withTitle: "OK")
        alert.addButton(withTitle: "Cancel")
        return alert.runModal() == .alertFirstButtonReturn
    }

    func webView(
        _: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters, initiatedByFrame _: WKFrameInfo
    ) async
        -> [URL]?
    {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.canChooseDirectories = parameters.allowsDirectories
        panel.canChooseFiles = true
        return panel.runModal() == .OK ? panel.urls : nil
    }

    // MARK: NSWindowDelegate

    func windowWillClose(_: Notification) {
        onClose?()
    }
}
