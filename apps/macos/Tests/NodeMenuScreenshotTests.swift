import AppKit
import HypomnemaKit
import SwiftUI
import XCTest

@testable import Hypomnema

/// The Node's rows of the menu bar item's menu in each of their states, drawn and kept as the pull request's
/// screenshots (issue #2363): the UI test reaches the states a real Node goes through on a CI runner, and these are
/// every state, those a runner cannot cause on purpose too.
final class NodeMenuScreenshotTests: XCTestCase {
    @MainActor
    func testEachStateOfTheNodesRows() throws {
        let states: [(String, NodeSummary)] = [
            ("not-paired", NodeSummary(state: .notPaired)),
            ("starting", NodeSummary(state: .starting)),
            ("connected", NodeSummary(state: .connected, workers: 2)),
            ("downloading", NodeSummary(state: .connected, installing: ["omp", "opencode"])),
            (
                "reconnecting",
                NodeSummary(
                    state: .reconnecting, detail: "saying hello: dial tcp 127.0.0.1:4180: connection refused",
                    workers: 1)
            ),
            ("stopped", NodeSummary(state: .stopped)),
            ("restarting", NodeSummary(state: .starting, detail: "Restarting after: The node was killed (signal 9).")),
            (
                "error",
                NodeSummary(state: .failed, detail: "the control plane refused the node's token: pair this Mac again")
            ),
            (
                "cli-failed",
                NodeSummary(
                    state: .connected, workers: 0,
                    failed: ["claude: downloading 2.1.340: status 503 Service Unavailable"])
            ),
        ]
        for (index, (name, summary)) in states.enumerated() {
            let renderer = ImageRenderer(
                content: NodeStatusView(summary: summary).background(Color(nsColor: .windowBackgroundColor)))
            renderer.scale = 2
            let image = try XCTUnwrap(renderer.nsImage, "\(name) did not draw")
            let attachment = XCTAttachment(image: image)
            attachment.name = String(format: "%02d-node-menu-%@", 30 + index, name)
            attachment.lifetime = .keepAlways
            add(attachment)
        }
    }
}
