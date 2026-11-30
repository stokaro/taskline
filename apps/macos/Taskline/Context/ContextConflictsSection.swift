import SwiftUI
import TasklineKit

struct ContextConflictsSection: View {
    let rows: [IPC.ContextConflict]
    let more: Bool
    @State private var expanded = false

    var body: some View {
        SectionDisclosure(title: "Source Changes to Review", identifier: "context.conflicts", expanded: $expanded) {
            ForEach(rows, content: conflict)
            if more {
                Text("Additional linked sources may need review.")
                    .font(.caption).foregroundStyle(Color(.secondaryText))
            }
        }
    }

    private func conflict(_ row: IPC.ContextConflict) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(verbatim: row.title)
            if row.field == "deadline" {
                LabeledContent("Task Deadline") { deadline(row.taskDueDate, row.taskDueAt) }
                LabeledContent("Source Deadline") { deadline(row.sourceDueDate, row.sourceDueAt) }
            } else if row.field == "status" {
                Text("The linked source closed this work.")
            }
            if let url = row.sourceURL.flatMap(URL.init(string:)) {
                Link("Open Source Evidence", destination: url)
            }
            Text(row.verifiedAt.date, format: .dateTime.month().day().hour().minute())
                .foregroundStyle(Color(.secondaryText))
        }
        .font(.caption)
        .accessibilityElement(children: .contain)
    }

    @ViewBuilder private func deadline(_ day: String?, _ at: Timestamp?) -> some View {
        if let day {
            Text(verbatim: day)
        } else if let at {
            Text(at.date, format: .dateTime.year().month().day().hour().minute())
        } else {
            Text("No Deadline")
        }
    }
}
