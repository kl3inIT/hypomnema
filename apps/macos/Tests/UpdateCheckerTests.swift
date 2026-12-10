import XCTest

@testable import Hypomnema

final class UpdateCheckerTests: XCTestCase {
    @MainActor
    func testUpdateCycleFinishedResetsAvailableStateAfterSkipOrRemindLater() {
        let checker = UpdateChecker()
        var changes = 0
        checker.onChange = { changes += 1 }

        XCTAssertEqual(checker.state, .idle)

        checker.handleFoundUpdate(version: "0.2.0")
        XCTAssertEqual(checker.state, .available(version: "0.2.0"))
        XCTAssertEqual(changes, 1)

        // Sparkle finishes the update cycle with nil error after "Skip This Version" or "Remind Me Later".
        checker.handleUpdateCycleFinished()
        XCTAssertEqual(checker.state, .idle)
        XCTAssertEqual(changes, 2)

        // Finishing again while already idle does not emit a redundant notification.
        checker.handleUpdateCycleFinished()
        XCTAssertEqual(checker.state, .idle)
        XCTAssertEqual(changes, 2)
    }

    @MainActor
    func testUpdateCycleFinishedResetsReadyToInstallState() {
        let checker = UpdateChecker()
        var changes = 0
        checker.onChange = { changes += 1 }

        checker.handleDownloadedUpdate(version: "0.2.0")
        XCTAssertEqual(checker.state, .readyToInstall(version: "0.2.0"))
        XCTAssertEqual(changes, 1)

        checker.handleUpdateCycleFinished()
        XCTAssertEqual(checker.state, .idle)
        XCTAssertEqual(changes, 2)
    }
}
