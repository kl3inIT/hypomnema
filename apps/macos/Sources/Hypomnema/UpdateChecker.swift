import AppKit
import Foundation
import Sparkle

/// In-app updates through Sparkle 2: checks on launch and every 12 hours, or when asked from the menu, verifies
/// EdDSA-signed update archives from the fixed `mac-stable` appcast feed, then quits, installs and relaunches
/// (OpenClaw `apps/macos/Package.swift:21`; without OpenClaw's Developer ID gate so ad-hoc signed builds update too,
/// issue #2366).
@MainActor
final class UpdateChecker: NSObject, SPUUpdaterDelegate, SPUStandardUserDriverDelegate {
    enum State: Equatable {
        case idle
        case available(version: String)
        case readyToInstall(version: String)
    }

    private static let checkInterval: TimeInterval = 12 * 60 * 60

    private let configured: Bool
    private var controller: SPUStandardUpdaterController?
    private(set) var state: State = .idle
    var onChange: (() -> Void)?

    override init() {
        configured = Self.hasValidPublicKey()
        super.init()
        // Do not start Sparkle before `applicationDidFinishLaunching` (SPUStandardUpdaterController.h:55).
        controller = SPUStandardUpdaterController(
            startingUpdater: false,
            updaterDelegate: self,
            userDriverDelegate: self
        )
    }

    func start() {
        guard configured, let updater = controller?.updater else { return }
        do {
            try updater.start()
            updater.automaticallyChecksForUpdates = true
            updater.updateCheckInterval = Self.checkInterval
        } catch {
            NSLog("Hypomnema Sparkle start failed: %@", error.localizedDescription)
        }
    }

    static func hasValidPublicKey(in bundle: Bundle = .main) -> Bool {
        guard let raw = bundle.object(forInfoDictionaryKey: "SUPublicEDKey") as? String else {
            return false
        }
        return Data(base64Encoded: raw.trimmingCharacters(in: .whitespacesAndNewlines))?.count == 32
    }

    func checkForUpdates(_ sender: Any? = nil) {
        guard configured, let controller else {
            let alert = NSAlert()
            alert.messageText = "Updates are not configured yet."
            alert.informativeText = "Set SUPublicEDKey in Info.plist to enable Sparkle updates."
            alert.addButton(withTitle: "OK")
            alert.runModal()
            return
        }
        controller.checkForUpdates(sender)
    }

    // MARK: SPUStandardUserDriverDelegate

    // A regular app's scheduled update alert would wait until the app is re-activated (SPUStandardUserDriver.m:
    // setUpActiveUpdateAlertForScheduledUpdate), so the menu bar item announces the update and opens the alert.
    nonisolated var supportsGentleScheduledUpdateReminders: Bool { true }

    nonisolated func standardUserDriverShouldHandleShowingScheduledUpdate(
        _: SUAppcastItem, andInImmediateFocus _: Bool
    ) -> Bool {
        false
    }

    nonisolated func standardUserDriverWillHandleShowingUpdate(
        _: Bool, forUpdate _: SUAppcastItem, state _: SPUUserUpdateState
    ) {}

    // MARK: SPUUpdaterDelegate

    func feedURLString(for _: SPUUpdater) -> String? {
        guard let override = ProcessInfo.processInfo.environment["HYPOMNEMA_APPCAST_URL"], !override.isEmpty else {
            return nil
        }
        return override
    }

    func handleFoundUpdate(version: String) {
        state = .available(version: version)
        onChange?()
    }

    func handleDownloadedUpdate(version: String) {
        state = .readyToInstall(version: version)
        onChange?()
    }

    func handleUpdateCycleFinished() {
        guard state != .idle else { return }
        state = .idle
        onChange?()
    }

    func updater(_: SPUUpdater, didFindValidUpdate item: SUAppcastItem) {
        handleFoundUpdate(version: item.displayVersionString)
    }

    func updater(_: SPUUpdater, didDownloadUpdate item: SUAppcastItem) {
        handleDownloadedUpdate(version: item.displayVersionString)
    }

    func updater(_: SPUUpdater, failedToDownloadUpdate _: SUAppcastItem, error _: any Error) {
        handleUpdateCycleFinished()
    }

    func updaterDidNotFindUpdate(_: SPUUpdater, error _: any Error) {
        handleUpdateCycleFinished()
    }

    func updater(_: SPUUpdater, didFinishUpdateCycleFor _: SPUUpdateCheck, error _: (any Error)?) {
        handleUpdateCycleFinished()
    }
}
