import SwiftUI
import TasklineKit

/// The inspector's organization (docs/data-model.md §4): the group's, which
/// follows the task when it moves, personal, or one of the workspace's,
/// set for the task. A line under it says where the organization comes
/// from. Choosing one applies at once, with no confirmation, and Edit >
/// Undo Change Organization puts the earlier one back. An assignment an MCP
/// client makes arrives with the other changes of the task, asks for no
/// approval here, and reads "Assigned by" the client; one the user makes,
/// here or through the CLI, reads "Set by you".
struct OrganizationField: View {
    let task: IPC.TaskSummary
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager

    var body: some View {
        LabeledContent {
            VStack(alignment: .leading, spacing: 2) {
                PopUpChoice(
                    label: String(localized: "Organization"), options: options, title: title,
                    selection: Binding(
                        get: { OrganizationChoice.of(task) },
                        set: { model.edit(task.id, .organization($0), undoManager: undoManager) }),
                    identifier: "inspector.organization")
                Text(source)
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityLabel(Text(verbatim: source))
                    .accessibilityIdentifier("inspector.organizationSource")
            }
        } label: {
            Text("Organization").accessibilityHidden(true)
        }
    }

    private var options: [OrganizationChoice] {
        [.inherited, .personal] + store.organizationRows.map { .organization($0.id) }
            + (explicitUnknown.map { [.organization($0)] } ?? [])
    }

    /// An organization the task has that the list does not hold yet.
    private var explicitUnknown: String? {
        guard case .organization(let id) = OrganizationChoice.of(task), store.organizationName(id) == nil else {
            return nil
        }
        return id
    }

    private func title(_ choice: OrganizationChoice) -> String {
        switch choice {
        case .inherited:
            let name = groupOrganization.flatMap(store.organizationName) ?? String(localized: "Personal")
            return String(localized: "From the Group (\(name))")
        case .personal:
            return String(localized: "Personal")
        case .organization(let id):
            return store.organizationName(id) ?? String(localized: "Unknown Organization")
        }
    }

    /// The effective organization of the task's group.
    private var groupOrganization: String? {
        task.groupID.flatMap(store.groupOrganization)
    }

    private var source: String {
        if case .task(let author) = store.organization(of: task.id)?.source
            ?? (task.organizationAssignment == .explicit ? .task(by: nil) : .group(task.groupID))
        {
            switch author {
            case .user: return String(localized: "Set by you; moves do not change it.")
            case .client(let name): return String(localized: "Assigned by \(name); moves do not change it.")
            case nil: return String(localized: "Set for this task; moves do not change it.")
            }
        }
        if let group = task.groupID {
            let name = store.groupName(group) ?? ""
            return String(localized: "Inherited from the group \(name).")
        }
        return String(localized: "Inherited: tasks in Inbox are personal.")
    }
}
