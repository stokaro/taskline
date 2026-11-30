import SwiftUI
import TasklineKit

struct ContextWaitingSection: View {
    let rows: [IPC.ContextObligation]
    let more: Bool
    @Environment(AppModel.self) private var model
    @State private var expanded = false

    var body: some View {
        DisclosureGroup("Waiting for Follow-up", isExpanded: $expanded) {
            ForEach(rows) { row in
                Button {
                    model.context.show(taskID: row.taskID)
                } label: {
                    LabeledContent(row.title) {
                        if let at = row.reviewAt {
                            Text(at.date, format: .dateTime.month().day().hour().minute())
                        }
                    }
                }
                .buttonStyle(.borderless)
                .accessibilityIdentifier("context.waitingTask")
            }
            if more {
                Text("Additional tasks in this context.")
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
            }
        }
        .accessibilityIdentifier("context.waiting")
    }
}
