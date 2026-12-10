import Foundation

/// When the app starts its Node again after the Node ended by itself (issue #2363), as OpenClaw's Mac app restarts its
/// node worker (`apps/macos/Sources/OpenClaw/NodeMode/MacNodeHostWorkerRetryPolicy.swift`): a delay that doubles from
/// one second up to ten, and after five ends in a row it gives up and the menu says why. A Node that ran for a minute
/// before it ended starts the count again, as systemd counts restarts within `StartLimitIntervalSec` (the minute is
/// this app's own choice).
public struct NodeRestartPolicy: Equatable, Sendable {
    public enum Decision: Equatable, Sendable {
        case restart(after: Duration)
        case giveUp(exits: Int)
    }

    public let maximumRestarts: Int
    public let initialDelay: Duration
    public let maximumDelay: Duration
    public let stableAfter: Duration
    public private(set) var exits = 0

    public init(
        maximumRestarts: Int = 5, initialDelay: Duration = .seconds(1), maximumDelay: Duration = .seconds(10),
        stableAfter: Duration = .seconds(60)
    ) {
        precondition(maximumRestarts >= 0 && initialDelay > .zero && maximumDelay >= initialDelay)
        self.maximumRestarts = maximumRestarts
        self.initialDelay = initialDelay
        self.maximumDelay = maximumDelay
        self.stableAfter = stableAfter
    }

    /// The Node ended by itself after running for `ranFor`.
    public mutating func nodeEnded(ranFor: Duration) -> Decision {
        if ranFor >= stableAfter { exits = 0 }
        exits += 1
        guard exits <= maximumRestarts else { return .giveUp(exits: exits) }
        var delay = initialDelay
        for _ in 1..<exits { delay = min(delay * 2, maximumDelay) }
        return .restart(after: delay)
    }

    /// The owner started or stopped the Node: the count starts again.
    public mutating func reset() {
        exits = 0
    }
}
