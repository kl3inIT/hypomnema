import AppKit

/// What the main window shows over the web view when the web client did not load (issue #2668): the server that did
/// not answer, that the page loads again by itself when the network is back, and Retry.
@MainActor
final class LoadFailureView: NSView {
    var onRetry: (() -> Void)?
    private let hostLabel = NSTextField(labelWithString: "")
    private let retryButton = NSButton(title: "Retry", target: nil, action: nil)

    override init(frame: NSRect) {
        super.init(frame: frame)
        let icon = NSImageView()
        icon.image = NSImage(systemSymbolName: "wifi.exclamationmark", accessibilityDescription: nil)
        icon.symbolConfiguration = NSImage.SymbolConfiguration(pointSize: 40, weight: .regular)
        icon.contentTintColor = .secondaryLabelColor

        let title = NSTextField(labelWithString: "Can't reach the server")
        title.font = .systemFont(ofSize: 17, weight: .semibold)
        hostLabel.textColor = .secondaryLabelColor
        hostLabel.lineBreakMode = .byTruncatingMiddle
        hostLabel.setAccessibilityIdentifier("load-failure-host")
        let detail = NSTextField(
            wrappingLabelWithString: "Hypomnema loads the page again when the network is back.")
        detail.alignment = .center
        detail.textColor = .secondaryLabelColor
        detail.preferredMaxLayoutWidth = 360

        retryButton.target = self
        retryButton.action = #selector(retry)
        retryButton.bezelStyle = .push
        retryButton.setAccessibilityIdentifier("load-retry")

        let stack = NSStackView(views: [icon, title, hostLabel, detail, retryButton])
        stack.orientation = .vertical
        stack.alignment = .centerX
        stack.spacing = 8
        stack.setCustomSpacing(12, after: icon)
        stack.setCustomSpacing(20, after: detail)
        stack.translatesAutoresizingMaskIntoConstraints = false
        addSubview(stack)
        NSLayoutConstraint.activate([
            stack.centerXAnchor.constraint(equalTo: centerXAnchor),
            stack.centerYAnchor.constraint(equalTo: centerYAnchor),
            stack.leadingAnchor.constraint(greaterThanOrEqualTo: leadingAnchor, constant: 24),
            trailingAnchor.constraint(greaterThanOrEqualTo: stack.trailingAnchor, constant: 24),
            hostLabel.widthAnchor.constraint(lessThanOrEqualToConstant: 360),
        ])
        setAccessibilityIdentifier("load-failure")
    }

    @available(*, unavailable)
    required init?(coder _: NSCoder) {
        fatalError("not used")
    }

    /// Shows the failed page's server; while it is loading again, Retry waits.
    func show(_ url: URL, retrying: Bool) {
        var host = url.host ?? url.absoluteString
        if let port = url.port { host += ":\(port)" }
        hostLabel.stringValue = host
        retryButton.title = retrying ? "Trying again…" : "Retry"
        retryButton.isEnabled = !retrying
    }

    override func draw(_ dirtyRect: NSRect) {
        NSColor.windowBackgroundColor.setFill()
        dirtyRect.fill()
    }

    @objc private func retry() {
        onRetry?()
    }
}
