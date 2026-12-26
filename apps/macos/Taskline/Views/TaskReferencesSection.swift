import AppKit
import SwiftUI
import TasklineKit

/// Links, contacts and where the content comes from, in the inspector,
/// folded until the user opens them (docs/product.md, principle 4 and
/// "Main window"). A link opens in its app; a task reference to a deleted
/// task says so. Links and contacts are added, changed and removed here,
/// each at once and with Undo. The origins say which content key routing
/// counts as personal, an organization's, or unknown.
struct TaskReferencesSection: View {
    let task: IPC.TaskSummary
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager
    @State private var expanded = false
    @State private var editing: Editor?

    private enum Editor: Identifiable, Hashable {
        case reference(ReferenceForm.Kind)
        case contact(String)

        var id: Self { self }
    }

    var body: some View {
        if let references = store.references(of: task.id) {
            Section {
                SectionDisclosure(
                    title: "Links, Contacts and Provenance", identifier: "inspector.references", expanded: $expanded
                ) {
                    content(references)
                }
                // Outside the fold, so adding is one step; the fold opens
                // to show what was added. The popover belongs to this row
                // alone: on the section, each row would present its own.
                HStack {
                    Button("Add Link…") { editing = .reference(.link) }
                        .accessibilityIdentifier("inspector.addLink")
                    Button("Add Contact…") { editing = .reference(.contact) }
                        .accessibilityIdentifier("inspector.addContact")
                }
                .controlSize(.small)
                .popover(item: $editing, arrowEdge: .leading) { editor in editorForm(editor) }
            }
        }
    }

    @ViewBuilder private func editorForm(_ editor: Editor) -> some View {
        switch editor {
        case .reference(let kind):
            ReferenceForm(task: task.id, kind: kind, chooseTask: chooseTask) { saved in
                editing = nil
                if saved { expanded = true }
            }
        case .contact(let id):
            ContactEditor(id: id)
        }
    }

    private func chooseTask() {
        editing = nil
        let links = store.references(of: task.id)?.links ?? []
        let excluded = Set(links.filter { $0.kind == .taskReference }.map(\.target) + [task.id])
        model.context.switcher.chooseTask(excluding: excluded) { entry in
            let result = model.linkTask(entry, to: task.id, undoManager: undoManager)
            if result.id != nil { expanded = true }
        }
    }

    @ViewBuilder private func content(_ references: TaskReferences) -> some View {
        ForEach(references.links) { link in
            LinkRow(link: link) {
                editing = .reference(.label(link: link.id, current: link.label ?? ""))
            } remove: {
                model.removeLink(link.id, of: task.id, undoManager: undoManager)
            }
        }
        ForEach(references.contacts) { contact in
            ContactRow(contact: contact) { role in
                model.setRole(role, ofContact: contact.id, of: task.id, undoManager: undoManager)
            } edit: {
                editing = .contact(contact.contactID)
            } remove: {
                model.removeContact(contact.id, of: task.id, undoManager: undoManager)
            }
        }
        if let origins = references.origins {
            LabeledContent {
                Text(verbatim: describe(origins))
                    .foregroundStyle(Color(.secondaryText))
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("inspector.origins")
            } label: {
                Text("Content from")
            }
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

extension IPC.ContactRole {
    var title: LocalizedStringResource {
        switch self {
        case .assignee: "Assignee"
        case .requester: "Requester"
        case .collaborator: "Collaborator"
        case .external: "Contact"
        }
    }
}

/// One link: it opens in its app, and two buttons change its label and
/// remove it.
private struct LinkRow: View {
    let link: IPC.TaskLink
    @Environment(AppModel.self) private var model
    let edit: () -> Void
    let remove: () -> Void

    var body: some View {
        LabeledContent {
            HStack(spacing: 4) {
                target
                Spacer(minLength: 4)
                Button(action: edit) {
                    Image(systemName: "pencil")
                }
                .accessibilityLabel(Text("Edit Label"))
                .accessibilityIdentifier("inspector.link.edit")
                .help(Text("Edit Label"))
                Button(action: remove) {
                    Image(systemName: "minus.circle")
                }
                .accessibilityLabel(Text("Remove Link"))
                .accessibilityIdentifier("inspector.link.remove")
                .help(Text("Remove Link"))
            }
            .buttonStyle(.borderless)
        } label: {
            Text("Link")
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("inspector.link")
    }

    @ViewBuilder private var target: some View {
        if link.targetDeleted == true {
            Text("Deleted task")
        } else if link.kind == .taskReference {
            Button {
                model.context.switcher.showCard(.task(link.target))
            } label: {
                Text(verbatim: link.label ?? link.target).lineLimit(1).truncationMode(.middle)
            }
            .accessibilityIdentifier("inspector.link.openTask")
        } else if let url = URL(string: link.target), link.kind == .externalURL {
            Link(link.label ?? link.target, destination: url)
                .lineLimit(1)
                .truncationMode(.middle)
        } else {
            Text(verbatim: link.label ?? link.target).lineLimit(1).truncationMode(.middle)
        }
    }
}

/// One contact of the task: the name, a menu of roles and a button that
/// removes the contact from the task. The contact stays in the workspace.
private struct ContactRow: View {
    let contact: IPC.TaskContact
    let setRole: (IPC.ContactRole) -> Void
    let edit: () -> Void
    let remove: () -> Void

    var body: some View {
        LabeledContent {
            HStack(spacing: 4) {
                Text(verbatim: contact.displayName).lineLimit(1)
                Spacer(minLength: 4)
                Button(action: edit) {
                    Image(systemName: "pencil")
                }
                .buttonStyle(.borderless)
                .accessibilityLabel(Text("Edit Contact"))
                .accessibilityIdentifier("inspector.contact.edit")
                .help(Text("Edit Contact"))
                Button(action: remove) {
                    Image(systemName: "minus.circle")
                }
                .buttonStyle(.borderless)
                .accessibilityLabel(Text("Remove Contact"))
                .accessibilityIdentifier("inspector.contact.remove")
                .help(Text("Remove Contact"))
            }
        } label: {
            Menu {
                ForEach(IPC.ContactRole.allCases, id: \.self) { role in
                    Button(String(localized: role.title)) { setRole(role) }
                        .disabled(role == contact.role)
                }
            } label: {
                Text(contact.role.title)
            }
            .menuStyle(.borderlessButton)
            .fixedSize()
            .accessibilityLabel(Text("Role"))
            .accessibilityValue(Text(contact.role.title))
            .accessibilityIdentifier("inspector.contact.role")
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("inspector.contact")
    }
}

/// The popover that adds a link, changes a link's label or adds a
/// contact. Return saves and Escape cancels; a value the core would refuse
/// is explained under its field and nothing is saved.
struct ReferenceForm: View {
    enum Kind: Identifiable, Hashable {
        case link
        case label(link: String, current: String)
        case contact

        var id: Self { self }
    }

    let task: String
    let kind: Kind
    let chooseTask: () -> Void
    /// Closes the form; true when something was saved.
    let done: (Bool) -> Void
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager
    @State private var text = ""
    @State private var label = ""
    @State private var role = IPC.ContactRole.external
    @State private var problem: FieldProblem?
    @State private var submitted = false

    var body: some View {
        Form {
            fields
            if let problem {
                Text(message(problem))
                    .font(.caption)
                    .foregroundStyle(.red)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("reference.problem")
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { done(false) }
                    .keyboardShortcut(.cancelAction)
                Button(saveTitle, action: save)
                    .keyboardShortcut(.defaultAction)
                    .accessibilityIdentifier("reference.save")
            }
        }
        .padding()
        .frame(width: 320)
        .accessibilityElement(children: .contain)
        .accessibilityLabel(Text(formTitle))
        .hostingViewLabel(String(localized: formTitle), window: String(localized: formTitle))
        .onSubmit(save)
        .onAppear {
            if case .label(_, let current) = kind { label = current }
        }
    }

    private var formTitle: LocalizedStringResource {
        switch kind {
        case .link: "Add Link"
        case .label: "Edit Link Label"
        case .contact: "Add Contact"
        }
    }

    @ViewBuilder private var fields: some View {
        switch kind {
        case .link:
            TextField("Address", text: $text, prompt: Text(verbatim: "https://"))
                .accessibilityIdentifier("reference.address")
            Button("Link to Task…", action: chooseTask)
                .accessibilityIdentifier("reference.chooseTask")
            TextField("Label", text: $label, prompt: Text("Optional"))
                .accessibilityIdentifier("reference.label")
        case .label:
            TextField("Label", text: $label, prompt: Text("Empty shows the address"))
                .accessibilityIdentifier("reference.label")
        case .contact:
            TextField(
                String(localized: "reference.name", defaultValue: "Name", comment: "The field for a contact's name."),
                text: $text
            )
            .textContentType(.name)
            .accessibilityIdentifier("reference.name")
            Picker("Role", selection: $role) {
                ForEach(IPC.ContactRole.allCases, id: \.self) { role in
                    Text(role.title).tag(role)
                }
            }
            .accessibilityIdentifier("reference.role")
            if let match = existingContact {
                Text("Adds \(match), already a contact.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
    }

    private var saveTitle: LocalizedStringKey {
        switch kind {
        case .link: "Add Link"
        case .label: "Save"
        case .contact: "Add Contact"
        }
    }

    /// The workspace's contact the name names, compared without case.
    private var existingContact: String? {
        let folded = text.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !folded.isEmpty else { return nil }
        return store.contactRows.first { $0.displayName.lowercased() == folded }?.displayName
    }

    private func save() {
        guard !submitted else { return }
        let result: ReferenceResult =
            switch kind {
            case .link: model.addLink(to: task, target: text, label: label, undoManager: undoManager)
            case .label(let link, _): model.setLabel(label, ofLink: link, of: task, undoManager: undoManager)
            case .contact: model.addContact(named: text, role: role, to: task, undoManager: undoManager)
            }
        if case .invalid(let problem) = result {
            self.problem = problem
        } else {
            submitted = true
            done(result.id != nil)
        }
    }

    private func message(_ problem: FieldProblem) -> String {
        switch problem {
        case .empty where kind == .contact:
            String(localized: "Type a name.")
        case .empty:
            String(localized: "Type an address.")
        case .tooLong(let count, let limit):
            String(localized: "\(count) characters; at most \(limit) can be saved.")
        case .invalidCharacter where kind == .link:
            String(localized: "Type a web address that starts with http:// or https://, without a password.")
        case .invalidCharacter:
            String(localized: "Remove the tab or other control character.")
        case .outOfRange, .unknownTimeZone, .missingTimeZone:
            String(localized: "This value cannot be saved.")
        }
    }
}
