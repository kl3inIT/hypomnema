#if canImport(Security)
    import Foundation
    import Security

    /// The session, kept in the Keychain as a generic password per server origin (OpenClaw keeps its browser session
    /// in Keychain, `docs/platforms/mac/remote.md:36-41`; `apps/shared/OpenClawKit/Sources/OpenClawKit/
    /// GenericPasswordKeychainStore.swift`).
    public struct SessionKeychain: Sendable {
        public let service: String

        public init(service: String = "app.hypomnema.session") {
            self.service = service
        }

        public func load(origin: URL) -> StoredSession? {
            var query = baseQuery(origin: origin)
            query[kSecReturnData as String] = true
            query[kSecMatchLimit as String] = kSecMatchLimitOne
            var item: CFTypeRef?
            guard SecItemCopyMatching(query as CFDictionary, &item) == errSecSuccess, let data = item as? Data,
                let session = try? JSONDecoder().decode(StoredSession.self, from: data),
                ServerAddress.sameOrigin(session.origin, origin)
            else { return nil }
            return session
        }

        public func save(_ session: StoredSession) throws {
            let data = try JSONEncoder().encode(session)
            let query = baseQuery(origin: session.origin)
            let update: [String: Any] = [kSecValueData as String: data]
            var status = SecItemUpdate(query as CFDictionary, update as CFDictionary)
            if status == errSecItemNotFound {
                var insert = query
                insert[kSecValueData as String] = data
                insert[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
                status = SecItemAdd(insert as CFDictionary, nil)
            }
            guard status == errSecSuccess else { throw KeychainError(status: status) }
        }

        public func delete(origin: URL) {
            SecItemDelete(baseQuery(origin: origin) as CFDictionary)
        }

        private func baseQuery(origin: URL) -> [String: Any] {
            [
                kSecClass as String: kSecClassGenericPassword,
                kSecAttrService as String: service,
                kSecAttrAccount as String: origin.absoluteString,
            ]
        }
    }

    public struct KeychainError: Error, CustomStringConvertible {
        public let status: OSStatus

        public var description: String {
            let message = SecCopyErrorMessageString(status, nil) as String? ?? "status \(status)"
            return "The Keychain refused to keep the session: \(message)"
        }
    }
#endif
