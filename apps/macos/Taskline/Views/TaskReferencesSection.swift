import AppKit
import SwiftUI
import TasklineKit

/// Links, contacts and where the content comes from, in the inspector,
/// folded until the user opens them (docs/product.md, principle 4 and
/// "Main window"). A link opens in its app; a task reference to a deleted
/// task says so. The origins say which content key routing counts as
/// personal, an organization's, or unknown.
struct TaskReferencesSection: View {
    let task: IPC.TaskSummary
    @Environment(TaskStore.self) private var store
    @State private var expanded = false

    var body: some View {
        if let references = store.references(of: task.id),
            !references.links.isEmpty || !references.contacts.isEmpty || references.origins != nil
        {
            Section {
                DisclosureGroup(isExpanded: $expanded) {
                    content(references)
                } label: {
                    Text("Links, Contacts and Provenance")
                }
                .accessibilityIdentifier("inspector.references")
            }
        }
    }

    @ViewBuilder private func content(_ references: TaskReferences) -> some View {
        ForEach(references.links) { link in
            LabeledContent {
                if link.targetDeleted == true {
                    Text("Deleted task")
                } else if let url = URL(string: link.target), link.kind == .externalURL {
                    Link(link.label ?? link.target, destination: url)
                        .lineLimit(1)
                        .truncationMode(.middle)
                } else {
                    Text(verbatim: link.label ?? link.target).lineLimit(1).truncationMode(.middle)
                }
            } label: {
                Text("Link")
            }
        }
        ForEach(references.contacts) { contact in
            LabeledContent {
                Text(verbatim: contact.displayName).lineLimit(1)
            } label: {
                Text(role(contact.role))
            }
        }
        if let origins = references.origins {
            LabeledContent {
                Text(verbatim: describe(origins))
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("inspector.origins")
            } label: {
                Text("Content from")
            }
        }
    }

    private func role(_ role: IPC.ContactRole) -> LocalizedStringResource {
        switch role {
        case .assignee: "Assignee"
        case .requester: "Requester"
        case .collaborator: "Collaborator"
        case .external: "Contact"
        }
    }

    private func describe(_ summary: IPC.OriginSummary) -> String {
        guard !summary.origins.isEmpty else { return String(localized: "No content yet") }
        return summary.origins.map { origin in
            switch origin.scope {
            case .personal: String(localized: "Personal")
            case .unknown: String(localized: "Unknown origin")
            case .organization:
                origin.organizationID.flatMap(store.organizationName) ?? String(localized: "Unknown Organization")
            }
        }
        .formatted(.list(type: .and))
    }
}
