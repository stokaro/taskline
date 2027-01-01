import SwiftUI
import TasklineKit

struct ContextConflictsSection: View {
    let rows: [IPC.ContextConflict]
    let more: Bool
    let refresh: () async -> Void
    @Environment(TaskStore.self) private var store
    @State private var expanded = false
    @State private var saving: String?
    @State private var issue: String?

    init(rows: [IPC.ContextConflict], more: Bool, initiallyExpanded: Bool = false, refresh: @escaping () async -> Void)
    {
        self.rows = rows
        self.more = more
        self.refresh = refresh
        _expanded = State(initialValue: initiallyExpanded)
    }

    var body: some View {
        SectionDisclosure(title: "Source Changes to Review", identifier: "context.conflicts", expanded: $expanded) {
            ForEach(rows, content: conflict)
            if let message = issue {
                Text(message).font(.caption).foregroundStyle(Color(.alertText))
                Button("Refresh") {
                    issue = nil
                    Task { await refresh() }
                }
            }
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
                if row.sourceDueDate != nil || row.sourceDueAt != nil {
                    Button("Use Source Deadline") { resolve(row) }
                        .disabled(saving != nil)
                        .accessibilityIdentifier("context.conflicts.useDeadline")
                }
            } else if row.field == "status" {
                Text("The linked source closed this work.")
            } else if row.field == "assignee", let source = row.sourceAssignee {
                LabeledContent("Task Assignees") {
                    if let names = row.taskAssignees, !names.isEmpty {
                        Text(verbatim: names.formatted(.list(type: .and)))
                    } else {
                        Text("No Task Assignee")
                    }
                }
                if row.moreAssignees == true { Text("Additional assignees are listed in the task.") }
                LabeledContent("Source Assignee") { Text(verbatim: source) }
            }
            if store.canReviewContextItems {
                Button("Keep Task Value") { retain(row) }
                    .disabled(saving != nil)
                    .accessibilityIdentifier("context.conflicts.keep")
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

    private func retain(_ row: IPC.ContextConflict) {
        guard saving == nil else { return }
        let text: String
        switch row.field {
        case "deadline": text = String(localized: "Kept the task deadline after reviewing the source.")
        case "status": text = String(localized: "Kept the task open after reviewing the source.")
        case "assignee": text = String(localized: "Kept the task assignees after reviewing the source.")
        default: return
        }
        saving = row.id
        issue = nil
        Task {
            defer { saving = nil }
            do {
                var decision = IPC.ContextStatement(kind: .decision, state: .current, text: text)
                decision.keepField = row.field
                decision.taskRevision = row.taskRevision
                decision.evidence = [row.observed]
                try await store.recordContextItem(
                    decision, for: .task(row.taskID), replacing: nil, key: UUID().uuidString.lowercased())
                await refresh()
                ContextModel.announce(text)
            } catch {
                issue = String(localized: "Could not keep this value. Refresh and review the current source.")
            }
        }
    }

    private func resolve(_ row: IPC.ContextConflict) {
        guard saving == nil else { return }
        saving = row.id
        issue = nil
        Task {
            defer { saving = nil }
            if let failure = await store.useSourceDeadline(row) {
                issue = ContextModel.message(failure)
            } else {
                await refresh()
                ContextModel.announce(String(localized: "Source deadline saved."))
            }
        }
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
