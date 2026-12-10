import Foundation
import HypomnemaKit

/// Validates and opens the current server so a slow check from an earlier switch never overwrites a newer selection
/// (issue #2355).
@MainActor
final class CurrentServerOpener {
    typealias SessionValidator = @Sendable (URL, StoredSession) async -> Bool

    private let validate: SessionValidator
    private var task: Task<Void, Never>?
    private var generation = 0

    init(
        validate: @escaping SessionValidator = { origin, session in
            await SessionClient(origin: origin).isValid(session)
        }
    ) {
        self.validate = validate
    }

    func cancel() {
        generation += 1
        task?.cancel()
        task = nil
    }

    func open(
        current: @escaping @MainActor () -> (server: URL, session: StoredSession)?,
        showMain: @escaping @MainActor (StoredSession) -> Void,
        showConnection: @escaping @MainActor () -> Void
    ) {
        cancel()
        guard let initial = current() else {
            showConnection()
            return
        }
        let generation = self.generation
        let validate = self.validate
        task = Task { [weak self] in
            let valid = await validate(initial.server, initial.session)
            guard let self, !Task.isCancelled, self.generation == generation else { return }
            self.task = nil
            guard let latest = current(),
                ServerAddress.sameOrigin(latest.server, initial.server),
                latest.session == initial.session
            else { return }
            if valid {
                showMain(latest.session)
            } else {
                showConnection()
            }
        }
    }
}
