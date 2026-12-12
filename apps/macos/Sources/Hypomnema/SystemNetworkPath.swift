import HypomnemaKit
import Network

/// NWPathMonitor's `status == .satisfied` as a stream, the current state first (OpenClaw
/// `GatewayNetworkPath.swift:57-83`). OpenClaw shares one monitor among its subscribers; the main window is the only
/// one here, so each stream has its own, cancelled when the stream ends.
struct SystemNetworkPath: NetworkPathWatching {
    func updates() -> AsyncStream<Bool> {
        Self.monitor()
    }

    /// Nonisolated, so the monitor's handlers are not taken for the main actor's: they run on the monitor's queue.
    private nonisolated static func monitor() -> AsyncStream<Bool> {
        let (stream, continuation) = AsyncStream<Bool>.makeStream(bufferingPolicy: .bufferingNewest(1))
        let monitor = NWPathMonitor()
        monitor.pathUpdateHandler = { path in
            continuation.yield(path.status == .satisfied)
        }
        continuation.onTermination = { _ in monitor.cancel() }
        monitor.start(queue: DispatchQueue(label: "io.github.kl3init.hypomnema.network-path"))
        return stream
    }
}
