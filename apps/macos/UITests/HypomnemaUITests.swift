import AppKit
import XCTest

/// Opens the built app against the stand-in server the CI job starts (stub-server.py) and takes the screenshots the
/// pull request shows: each tab and status of the Connection window, the saved servers, About, the signed-in web
/// view, the GitHub App's page after an install's return, the menu bar item, and a reopen (issue #2316); then the Node
/// the app carries, paired with a real control plane (issue #2363). The server,
/// user name and password come from the job: TEST_RUNNER_HYPOMNEMA_* in xcodebuild's environment reach the runner
/// without the prefix.
final class HypomnemaUITests: XCTestCase {
    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    @MainActor
    func testConnectSwitchServersAndStaySignedIn() throws {
        let environment = ProcessInfo.processInfo.environment
        let server = try XCTUnwrap(environment["HYPOMNEMA_SERVER"], "HYPOMNEMA_SERVER is not set")
        let username = try XCTUnwrap(environment["HYPOMNEMA_USERNAME"])
        let password = try XCTUnwrap(environment["HYPOMNEMA_PASSWORD"])
        // The same stand-in under another origin: a second saved server with no session of its own.
        let otherServer = server.replacingOccurrences(of: "127.0.0.1", with: "localhost")

        let app = XCUIApplication()
        app.launch()

        // Connection: empty, unreachable, then filled and tested.
        let connection = app.windows["connection-window"]
        XCTAssertTrue(connection.waitForExistence(timeout: 20), "the Connection window did not open")
        XCTAssertTrue(connection.staticTexts["Not connected"].waitForExistence(timeout: 10))
        screenshot("01-connection-empty", of: connection)

        replaceText(of: connection.textFields["server"], with: "http://127.0.0.1:9")
        connection.buttons["test"].click()
        XCTAssertTrue(connection.staticTexts["Unreachable"].waitForExistence(timeout: 30), "no unreachable status")
        screenshot("02-connection-unreachable", of: connection)

        replaceText(of: connection.textFields["server"], with: server)
        replaceText(of: connection.textFields["server-name"], with: "Lab")
        replaceText(of: connection.textFields["username"], with: username)
        connection.secureTextFields["password"].click()
        connection.secureTextFields["password"].typeText(password)
        connection.buttons["test"].click()
        XCTAssertTrue(connection.staticTexts["Signed out"].waitForExistence(timeout: 20), "no signed-out status")
        screenshot("03-connection-filled", of: connection)

        connection.buttons["sign-in"].click()
        let main = app.windows["main-window"]
        XCTAssertTrue(main.waitForExistence(timeout: 20), "the main window did not open after signing in")
        XCTAssertTrue(
            main.webViews.staticTexts["Signed in as \(username)"].waitForExistence(timeout: 20),
            "the web view did not carry the session cookie")
        screenshot("04-signed-in-web-view", of: main)

        // The GitHub App's page opens in the signed-in window from the menu bar item, and its install link's
        // return to the server (here straight to the callback, as GitHub would send it) carries the session.
        statusItem(of: app).click()
        let gitHubApp = app.menuItems["status-github-app"]
        XCTAssertTrue(gitHubApp.waitForExistence(timeout: 10), "no GitHub App item in the menu bar item's menu")
        gitHubApp.click()
        XCTAssertTrue(
            main.webViews.staticTexts["GitHub App page, signed in as \(username)"].waitForExistence(timeout: 20),
            "the GitHub App page did not open signed in")
        main.webViews.links["Install it on repositories, or change which"].click()
        XCTAssertTrue(
            main.webViews.staticTexts["Installed, signed in as \(username)"].waitForExistence(timeout: 20),
            "the install callback did not carry the session cookie")
        screenshot("05-github-app-installed", of: main)

        openConnection(app)
        XCTAssertTrue(connection.staticTexts["Connected"].waitForExistence(timeout: 20), "no connected status")
        screenshot("06-connection-connected", of: connection)

        // Servers: add a second, switch to it (signed out there), switch back (signed in), remove it.
        pane("Servers", of: connection).click()
        connection.buttons["add-server"].click()
        let newServer = app.textFields["new-server"]
        XCTAssertTrue(newServer.waitForExistence(timeout: 10), "the Add Server sheet did not open")
        newServer.click()
        newServer.typeText(otherServer)
        app.textFields["new-server-name"].click()
        app.textFields["new-server-name"].typeText("Lab on localhost")
        app.buttons["save-server"].click()
        let connectOther = connection.buttons["connect-Lab on localhost"]
        XCTAssertTrue(connectOther.waitForExistence(timeout: 10), "the second server was not saved")
        screenshot("07-servers-two-saved", of: connection)

        connectOther.click()
        XCTAssertTrue(main.waitForNonExistence(timeout: 10), "the first server's window stayed open")
        XCTAssertTrue(connection.staticTexts["Signed out"].waitForExistence(timeout: 20))
        pane("Servers", of: connection).click()
        connection.buttons["connect-Lab"].click()
        XCTAssertTrue(main.waitForExistence(timeout: 20), "switching back did not open the signed-in window")
        XCTAssertTrue(main.webViews.staticTexts["Signed in as \(username)"].waitForExistence(timeout: 20))

        openConnection(app)
        pane("Servers", of: connection).click()
        connection.buttons["remove-Lab on localhost"].click()
        // The confirmation is a sheet on the window; app-wide, "Remove" also matches a Touch Bar button.
        let remove = connection.sheets.buttons["Remove"].firstMatch
        XCTAssertTrue(remove.waitForExistence(timeout: 10), "Remove asked for no confirmation")
        remove.click()
        XCTAssertTrue(connectOther.waitForNonExistence(timeout: 10), "the second server was not removed")

        pane("About", of: connection).click()
        XCTAssertTrue(connection.staticTexts["about-version"].waitForExistence(timeout: 10))
        XCTAssertTrue(connection.images["about-icon"].exists)
        screenshot("08-about", of: connection)
        connection.typeKey("w", modifierFlags: .command)
        XCTAssertTrue(connection.waitForNonExistence(timeout: 10))

        // Closing the window keeps the app and its menu bar item.
        main.typeKey("w", modifierFlags: .command)
        XCTAssertTrue(main.waitForNonExistence(timeout: 10), "the main window did not close")
        XCTAssertNotEqual(app.state, .notRunning)
        let item = statusItem(of: app)
        XCTAssertTrue(item.waitForExistence(timeout: 10), "no menu bar item")
        item.click()
        let open = app.menuItems["status-open"]
        XCTAssertTrue(open.waitForExistence(timeout: 10), "the menu bar item's menu did not open")
        XCTAssertTrue(app.menuItems["status-quit"].exists)
        screenshot("09-menu-bar-item", of: nil)
        open.click()
        XCTAssertTrue(main.waitForExistence(timeout: 10), "Open did not bring the window back")

        // Quit and reopen: still signed in, from the Keychain, without the Connection window.
        app.terminate()
        app.launch()
        XCTAssertTrue(main.waitForExistence(timeout: 20), "not signed in after a reopen")
        XCTAssertTrue(main.webViews.staticTexts["Signed in as \(username)"].waitForExistence(timeout: 20))
        XCTAssertFalse(connection.exists)
        screenshot("10-reopened-signed-in", of: main)

        // The server stops taking the session: the Connection window says so.
        main.webViews.links["Expire the session"].click()
        XCTAssertTrue(main.webViews.staticTexts["Not signed in"].waitForExistence(timeout: 20))
        openConnection(app)
        XCTAssertTrue(connection.staticTexts["Session expired"].waitForExistence(timeout: 20), "no expired status")
        screenshot("11-connection-session-expired", of: connection)

        // Quit from the menu bar item ends the app.
        statusItem(of: app).click()
        XCTAssertTrue(app.menuItems["status-quit"].waitForExistence(timeout: 10))
        app.menuItems["status-quit"].click()
        XCTAssertTrue(app.wait(for: .notRunning, timeout: 15), "Quit did not end the app")
    }

    /// Drives an unsigned (ad-hoc) build N through a real Sparkle 2 update to N+1 from a local appcast with a
    /// throwaway EdDSA key, capturing available, downloading, ready-to-install and reopened-on-N+1 screenshots.
    @MainActor
    func testSparkleInAppUpdate() throws {
        let environment = ProcessInfo.processInfo.environment
        guard let appcastURL = environment["HYPOMNEMA_APPCAST_URL"] else {
            throw XCTSkip("HYPOMNEMA_APPCAST_URL is set only by the Sparkle CI step")
        }

        let app = XCUIApplication()
        app.launchEnvironment["HYPOMNEMA_APPCAST_URL"] = appcastURL
        app.launch()

        let connection = app.windows["connection-window"]
        XCTAssertTrue(connection.waitForExistence(timeout: 20), "build N did not open")

        // 1. Update available: the launch check finds it and announces it in the menu bar item, whose item opens
        // Sparkle's update alert with "Install Update".
        let updateItem = app.menuItems["status-update"]
        let deadline1 = Date().addingTimeInterval(45)
        while !updateItem.exists, Date() < deadline1 {
            statusItem(of: app).click()
            if updateItem.waitForExistence(timeout: 3) { break }
            app.typeKey(.escape, modifierFlags: [])
        }
        XCTAssertTrue(updateItem.exists, "the menu bar item never announced the update")
        // The item may have appeared while the menu was open; reopen the menu so the click is not on a menu that
        // changed under the pointer.
        app.typeKey(.escape, modifierFlags: [])
        statusItem(of: app).click()
        XCTAssertTrue(updateItem.waitForExistence(timeout: 10), "the update item is gone from the reopened menu")
        screenshot("19-mac-update-announced", of: nil)
        updateItem.click()
        let installButton = app.buttons["Install Update"].firstMatch
        if !installButton.waitForExistence(timeout: 30) {
            screenshot("99-mac-debug-failure", of: nil)
            XCTFail("Sparkle update-available window did not appear")
        }
        screenshot("20-mac-update-available", of: updateWindow(app, button: "Install Update"))
        installButton.click()

        // 2. Downloading: Sparkle's progress window while the local server streams the zip.
        let progress = app.progressIndicators.firstMatch
        XCTAssertTrue(progress.waitForExistence(timeout: 15), "Sparkle download progress did not appear")
        screenshot("21-mac-update-downloading", of: updateWindow(app, button: nil))

        // 3. Ready to install: Sparkle's "Install and Relaunch" button.
        let bundleID = "io.github.kl3init.hypomnema"
        let relaunchButton = app.buttons["Install and Relaunch"].firstMatch
        XCTAssertTrue(relaunchButton.waitForExistence(timeout: 45), "Sparkle ready-to-install button did not appear")
        screenshot("22-mac-update-ready-to-install", of: updateWindow(app, button: "Install and Relaunch"))
        let oldPIDs = Set(
            NSRunningApplication.runningApplications(withBundleIdentifier: bundleID).map(\.processIdentifier))
        relaunchButton.click()

        // 4. Reopened on build N+1 (0.2.0, build 2): wait for Sparkle to quit build N and finish launching build N+1
        // before creating XCUIApplication(bundleIdentifier:), so XCTest binds directly to the new PID.
        XCTAssertTrue(app.wait(for: .notRunning, timeout: 30), "build N did not quit for Sparkle relaunch")
        let launchDeadline = Date().addingTimeInterval(60)
        var relaunchedRunning = false
        while Date() < launchDeadline {
            let running = NSRunningApplication.runningApplications(withBundleIdentifier: bundleID)
            let oldExited = running.allSatisfy { !oldPIDs.contains($0.processIdentifier) }
            let newReady = running.contains { !oldPIDs.contains($0.processIdentifier) && $0.isFinishedLaunching }
            if oldExited, newReady {
                relaunchedRunning = true
                break
            }
            Thread.sleep(forTimeInterval: 0.5)
        }
        XCTAssertTrue(relaunchedRunning, "build N+1 did not relaunch after Sparkle install")

        let relaunched = XCUIApplication(bundleIdentifier: bundleID)
        let deadline = Date().addingTimeInterval(30)
        var verified = false
        while Date() < deadline {
            let win = relaunched.windows["connection-window"]
            if win.waitForExistence(timeout: 5) {
                pane("About", of: win).click()
                if win.staticTexts["Version 0.2.0 (2)"].waitForExistence(timeout: 5) {
                    screenshot("23-mac-reopened-new-version", of: win)
                    verified = true
                    break
                }
            }
            Thread.sleep(forTimeInterval: 1)
        }
        XCTAssertTrue(verified, "reopened app did not report Version 0.2.0 (2)")
        relaunched.terminate()
    }

    /// Pairs this Mac with a control plane the job started for the test (`web/tests/server`, with the web client) and
    /// runs the Node the app carries (issue #2363): not paired, paired and connected, its node on the Machines page as
    /// taking only named work, still running with the window closed, stopped and started from the menu, and ended by
    /// Quit, which the job checks after the test: no node process is left.
    @MainActor
    func testPairThisMacAndRunTheNode() throws {
        let environment = ProcessInfo.processInfo.environment
        guard let server = environment["HYPOMNEMA_NODE_SERVER"] else {
            throw XCTSkip("HYPOMNEMA_NODE_SERVER names no control plane to pair with")
        }
        let username = try XCTUnwrap(environment["HYPOMNEMA_NODE_USERNAME"])
        let password = try XCTUnwrap(environment["HYPOMNEMA_NODE_PASSWORD"])

        let app = XCUIApplication()
        app.launch()

        let connection = app.windows["connection-window"]
        if !connection.waitForExistence(timeout: 10) { openConnection(app) }
        replaceText(of: connection.textFields["server"], with: server)
        replaceText(of: connection.textFields["server-name"], with: "Control plane")
        replaceText(of: connection.textFields["username"], with: username)
        replaceText(of: connection.secureTextFields["password"], with: password)
        connection.buttons["sign-in"].click()
        let main = app.windows["main-window"]
        XCTAssertTrue(main.waitForExistence(timeout: 30), "the main window did not open after signing in")

        XCTAssertTrue(waitForNodeState("Not paired", in: app), "the Mac is paired before pairing")
        screenshot("12-node-not-paired", of: nil)
        app.menuItems["node-pair"].click()
        let refused = app.dialogs.firstMatch
        if refused.waitForExistence(timeout: 5) {
            XCTFail("pairing failed: \(refused.staticTexts.allElementsBoundByIndex.map(\.label))")
        }

        XCTAssertTrue(waitForNodeState("Connected", in: app, timeout: 180), "the paired node did not connect")
        screenshot("13-node-connected", of: nil)

        app.menuItems["node-machines"].click()
        XCTAssertTrue(
            main.webViews.staticTexts["Named work only"].waitForExistence(timeout: 60),
            "the Machines page does not show the node as taking only named work")
        screenshot("14-machines-named-work-only", of: main)

        // Closing the window leaves the Node running.
        main.typeKey("w", modifierFlags: .command)
        XCTAssertTrue(main.waitForNonExistence(timeout: 10), "the main window did not close")
        XCTAssertTrue(waitForNodeState("Connected", in: app), "the node stopped with the window")
        screenshot("15-node-running-window-closed", of: nil)

        app.menuItems["node-stop"].click()
        XCTAssertTrue(waitForNodeState("Stopped", in: app, timeout: 60), "Stop did not stop the node")
        screenshot("16-node-stopped", of: nil)
        app.menuItems["node-start"].click()
        XCTAssertTrue(waitForNodeState("Connected", in: app, timeout: 120), "Start did not start the node")

        app.menuItems["status-quit"].click()
        XCTAssertTrue(app.wait(for: .notRunning, timeout: 60), "Quit did not end the app")
    }

    /// Opens the menu bar item's menu until the Node's row says the state, and leaves it open then. The menu is
    /// opened again for each look, since its rows are drawn when it opens.
    @MainActor
    private func waitForNodeState(_ expected: String, in app: XCUIApplication, timeout: TimeInterval = 30) -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        var seen = ""
        repeat {
            statusItem(of: app).click()
            let state = app.staticTexts["node-state"].firstMatch
            if state.waitForExistence(timeout: 5) {
                seen = state.label.isEmpty ? (state.value as? String ?? "") : state.label
                if seen == expected { return true }
            }
            app.typeKey(XCUIKeyboardKey.escape, modifierFlags: [])
            Thread.sleep(forTimeInterval: 2)
        } while Date() < deadline
        statusItem(of: app).click()
        let tree = XCTAttachment(string: app.menus.firstMatch.debugDescription)
        tree.name = "node-menu-tree"
        tree.lifetime = .keepAlways
        add(tree)
        XCTFail("the node's state stayed \"\(seen)\", not \"\(expected)\"")
        return false
    }

    @MainActor
    private func openConnection(_ app: XCUIApplication) {
        statusItem(of: app).click()
        let item = app.menuItems["status-connection"]
        XCTAssertTrue(item.waitForExistence(timeout: 10), "no Connection item in the menu bar item's menu")
        item.click()
        XCTAssertTrue(app.windows["connection-window"].waitForExistence(timeout: 10))
    }

    /// Sparkle's own window, so a system prompt over the screen does not hide it in the picture.
    @MainActor
    private func updateWindow(_ app: XCUIApplication, button label: String?) -> XCUIElement? {
        let windows =
            label.map { app.windows.containing(NSPredicate(format: "label == %@", $0)) }
            ?? app.windows.containing(.progressIndicator, identifier: nil)
        let window = windows.firstMatch
        return window.exists ? window : nil
    }

    @MainActor
    private func statusItem(of app: XCUIApplication) -> XCUIElement {
        let byID = app.statusItems["hypomnema-status-item"]
        return byID.exists ? byID : app.statusItems.firstMatch
    }

    /// A tab of the Connection window's toolbar, by its label; on a miss the test keeps the window's element tree.
    @MainActor
    private func pane(_ label: String, of window: XCUIElement) -> XCUIElement {
        let tab = window.descendants(matching: .any)
            .matching(NSPredicate(format: "label == %@ OR title == %@ OR identifier == %@", label, label, label))
            .firstMatch
        if !tab.waitForExistence(timeout: 10) {
            let tree = XCTAttachment(string: window.debugDescription)
            tree.name = "connection-window-tree"
            tree.lifetime = .keepAlways
            add(tree)
            XCTFail("no \(label) tab:\n\(window.debugDescription)")
        }
        return tab
    }

    @MainActor
    private func replaceText(of field: XCUIElement, with text: String) {
        field.click()
        field.typeKey("a", modifierFlags: .command)
        field.typeText(text)
    }

    /// Keeps a screenshot in the test's results; the job exports it with `xcresulttool export attachments`, since the
    /// sandboxed test runner may not write outside its container.
    @MainActor
    private func screenshot(_ name: String, of element: XCUIElement?) {
        let shot = element?.screenshot() ?? XCUIScreen.main.screenshot()
        let attachment = XCTAttachment(screenshot: shot)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
