import Foundation
import HypomnemaKit
import XCTest

@testable import Hypomnema

private actor ProbeGate<Output: Sendable> {
    private var waiters: [URL: CheckedContinuation<Output, Never>] = [:]
    private var arrived: [URL: CheckedContinuation<Void, Never>] = [:]

    func wait(for origin: URL) async -> Output {
        await withCheckedContinuation { continuation in
            waiters[origin] = continuation
            arrived.removeValue(forKey: origin)?.resume()
        }
    }

    func waitUntilStarted(_ origin: URL) async {
        if waiters[origin] != nil { return }
        await withCheckedContinuation { continuation in
            arrived[origin] = continuation
        }
    }

    func finish(_ origin: URL, with output: Output) {
        waiters.removeValue(forKey: origin)?.resume(returning: output)
    }
}

final class ConnectionModelTests: XCTestCase {
    private let firstOrigin = URL(string: "https://first.example.com/")!
    private let secondOrigin = URL(string: "https://second.example.com/")!

    private func makeDefaults() throws -> UserDefaults {
        let suite = "connection-model-tests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defaults.removePersistentDomain(forName: suite)
        addTeardownBlock { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }
        return defaults
    }

    private func makeKeychain() -> SessionKeychain {
        SessionKeychain(service: "app.hypomnema.tests.\(UUID().uuidString)")
    }

    @MainActor
    private func eventually(_ what: String, timeout: Duration = .seconds(5), _ check: () -> Bool) async {
        let deadline = ContinuousClock.now + timeout
        while !check() {
            guard ContinuousClock.now < deadline else {
                XCTFail("timed out waiting: \(what)")
                return
            }
            try? await Task.sleep(for: .milliseconds(20))
        }
    }

    @MainActor
    func testEditingAddressClearsPreviousStatusAndIgnoresStaleProbe() async throws {
        let defaults = try makeDefaults()
        let gate = ProbeGate<ConnectionStatus>()
        let model = ConnectionModel(
            keychain: makeKeychain(), defaults: defaults,
            probeStatus: { origin, _ in await gate.wait(for: origin) })

        model.address = "https://first.example.com"
        model.test()
        XCTAssertTrue(model.testing)
        await gate.waitUntilStarted(firstOrigin)

        // Completing the first probe shows its status.
        await gate.finish(firstOrigin, with: .connected)
        await eventually("connected status") { model.status == .connected && !model.testing }

        // Editing Address clears the previous server's status immediately.
        model.address = "https://second.example.com"
        XCTAssertNil(model.status)
        XCTAssertNil(model.problem)
        XCTAssertFalse(model.testing)

        // Starting a probe for the second server, then editing Address before it responds,
        // discards the stale response.
        model.test()
        XCTAssertTrue(model.testing)
        await gate.waitUntilStarted(secondOrigin)

        model.address = "https://third.example.com"
        XCTAssertNil(model.status)
        XCTAssertFalse(model.testing)

        await gate.finish(secondOrigin, with: .unreachable("stale"))
        try await Task.sleep(for: .milliseconds(50))
        XCTAssertNil(model.status)
        XCTAssertFalse(model.testing)
    }

    @MainActor
    func testNewerProbeOverridesStaleInFlightProbe() async throws {
        let defaults = try makeDefaults()
        let gate = ProbeGate<ConnectionStatus>()
        let model = ConnectionModel(
            keychain: makeKeychain(), defaults: defaults,
            probeStatus: { origin, _ in await gate.wait(for: origin) })

        model.address = "https://first.example.com"
        model.test()
        await gate.waitUntilStarted(firstOrigin)

        model.address = "https://second.example.com"
        model.test()
        await gate.waitUntilStarted(secondOrigin)

        await gate.finish(secondOrigin, with: .signedOut)
        await eventually("second probe finished") { model.status == .signedOut && !model.testing }

        await gate.finish(firstOrigin, with: .connected)
        try await Task.sleep(for: .milliseconds(50))
        XCTAssertEqual(model.status, .signedOut)
        XCTAssertFalse(model.testing)
    }

    @MainActor
    func testMigratesLegacyServerKeyWhenServersListIsAbsent() throws {
        let defaults = try makeDefaults()
        defaults.set("https://first.example.com/", forKey: "server")

        let model = ConnectionModel(keychain: makeKeychain(), defaults: defaults)
        XCTAssertEqual(model.current, firstOrigin)
        XCTAssertEqual(model.servers.list.map(\.origin), [firstOrigin])
        XCTAssertNotNil(defaults.data(forKey: "servers"))
        XCTAssertNil(defaults.string(forKey: "server"))
    }

    @MainActor
    func testIgnoresLegacyServerKeyWhenServersListExists() throws {
        let defaults = try makeDefaults()
        defaults.set(try SavedServers().data(), forKey: "servers")
        defaults.set("https://first.example.com/", forKey: "server")

        let model = ConnectionModel(keychain: makeKeychain(), defaults: defaults)
        XCTAssertNil(model.current)
        XCTAssertTrue(model.servers.list.isEmpty)
    }

    @MainActor
    func testSwitchingServersQuicklyIgnoresOlderValidationResult() async throws {
        let gate = ProbeGate<Bool>()
        let opener = CurrentServerOpener(validate: { origin, _ in await gate.wait(for: origin) })
        let firstSession = StoredSession(
            origin: firstOrigin, name: "__Host-hypomnema_session", value: "first", expires: nil, secure: true)
        let secondSession = StoredSession(
            origin: secondOrigin, name: "__Host-hypomnema_session", value: "second", expires: nil, secure: true)

        var active: (server: URL, session: StoredSession)? = (firstOrigin, firstSession)
        var opened: [StoredSession] = []
        var connectionShown = 0

        opener.open(
            current: { active },
            showMain: { opened.append($0) },
            showConnection: { connectionShown += 1 })
        await gate.waitUntilStarted(firstOrigin)

        active = (secondOrigin, secondSession)
        opener.open(
            current: { active },
            showMain: { opened.append($0) },
            showConnection: { connectionShown += 1 })
        await gate.waitUntilStarted(secondOrigin)

        // Newer server validates first and opens its window.
        await gate.finish(secondOrigin, with: true)
        await eventually("second server opened") { opened == [secondSession] }

        // Older server finishes later and must not overwrite the newer window.
        await gate.finish(firstOrigin, with: true)
        try await Task.sleep(for: .milliseconds(50))
        XCTAssertEqual(opened, [secondSession])
        XCTAssertEqual(connectionShown, 0)
    }

    @MainActor
    func testCancellingOpenIgnoresInFlightValidation() async throws {
        let gate = ProbeGate<Bool>()
        let opener = CurrentServerOpener(validate: { origin, _ in await gate.wait(for: origin) })
        let origin = firstOrigin
        let session = StoredSession(
            origin: origin, name: "__Host-hypomnema_session", value: "first", expires: nil, secure: true)

        var opened: [StoredSession] = []
        var connectionShown = 0

        opener.open(
            current: { (origin, session) },
            showMain: { opened.append($0) },
            showConnection: { connectionShown += 1 })
        await gate.waitUntilStarted(origin)

        opener.cancel()
        await gate.finish(origin, with: false)
        try await Task.sleep(for: .milliseconds(50))
        XCTAssertTrue(opened.isEmpty)
        XCTAssertEqual(connectionShown, 0)
    }
}
