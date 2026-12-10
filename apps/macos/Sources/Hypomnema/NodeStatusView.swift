import HypomnemaKit
import SwiftUI

/// The Node's rows at the top of the menu bar item's menu (issue #2363), after OpenClaw's status header
/// (`apps/macos/Sources/OpenClaw/StatusMenuHeaderView.swift`): the state with a coloured dot, why when something is
/// wrong, the workers it runs and the agent CLIs it is still downloading or could not install. A healthy Node shows
/// only its state and its workers.
struct NodeStatusView: View {
    let summary: NodeSummary

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            Text("This Mac")
                .font(.caption)
                .foregroundStyle(.secondary)
            NodeStateRow(summary: summary)
            if let detail = summary.detail {
                NodeDetailText(text: detail, identifier: "node-detail")
            }
            if let workers = summary.workersLine {
                NodeDetailText(text: workers, identifier: "node-workers")
            }
            if let installing = summary.installingLine {
                NodeDetailText(text: installing, identifier: "node-installing")
            }
            ForEach(summary.failed, id: \.self) { failure in
                NodeDetailText(text: failure, identifier: "node-cli-failed")
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 6)
        .frame(width: Self.width, alignment: .leading)
    }

    static let width: CGFloat = 300
}

private struct NodeStateRow: View {
    let summary: NodeSummary

    var body: some View {
        HStack(spacing: 6) {
            Circle()
                .fill(color)
                .frame(width: 8, height: 8)
                .accessibilityHidden(true)
            Text(summary.title)
                .font(.subheadline.weight(.semibold))
                .accessibilityIdentifier("node-state")
        }
    }

    private var color: Color {
        switch summary.state {
        case .connected: .green
        case .starting, .reconnecting: .orange
        case .failed: .red
        case .notPaired, .stopped: .gray
        }
    }
}

private struct NodeDetailText: View {
    let text: String
    let identifier: String

    var body: some View {
        Text(text)
            .font(.caption)
            .foregroundStyle(.secondary)
            .lineLimit(3)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityIdentifier(identifier)
    }
}

/// The rows of the app's own Node, following it while the menu is open.
struct NodeMenuHeader: View {
    let supervisor: NodeSupervisor

    var body: some View {
        NodeStatusView(summary: supervisor.summary)
    }
}
