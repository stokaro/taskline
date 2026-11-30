import Foundation
import SwiftUI
import TasklineKit

struct ContactEditor: View {
    let id: String

    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var draft: ContactDraft?
    @State private var pending: Save?
    @State private var problem: String?
    @State private var conflict = false
    @State private var saving = false

    private struct Save {
        let draft: ContactDraft
        let key: String
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let editor = Binding($draft) {
                ScrollView {
                    fields(editor)
                }
                .frame(maxHeight: 350)
                .disabled(saving)
            } else if problem == nil {
                ProgressView("Loading Contact…")
            }
            if let problem {
                Text(verbatim: problem)
                    .foregroundStyle(.red)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("contact.problem")
            }
            controls
        }
        .padding()
        .frame(width: 380)
        .task(id: id) { await load() }
    }

    private func fields(_ draft: Binding<ContactDraft>) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            TextField("Name", text: draft.displayName)
                .textContentType(.name)
                .accessibilityIdentifier("contact.name")
            TextField("Organization", text: draft.organizationName)
                .accessibilityIdentifier("contact.organization")
            TextField("Notes", text: draft.note, axis: .vertical)
                .lineLimit(2...5)
                .accessibilityIdentifier("contact.note")
            methodRows(draft)
            Button("Add Contact Method") { draft.wrappedValue.addMethod() }
                .accessibilityIdentifier("contact.addMethod")
                .disabled(draft.wrappedValue.methods.count >= ContactDraft.maxMethods)
        }
    }

    private func methodRows(_ draft: Binding<ContactDraft>) -> some View {
        ForEach(draft.methods, id: \.id) { method in
            HStack {
                Picker("Contact Method", selection: method.kind) {
                    ForEach(IPC.ContactMethodKind.allCases, id: \.self) { kind in
                        Text(kind.title).tag(kind)
                    }
                }
                .labelsHidden()
                .fixedSize()
                TextField("Contact Value", text: method.value)
                    .accessibilityIdentifier("contact.method.value")
                Button {
                    let id = method.wrappedValue.id
                    draft.wrappedValue.methods.removeAll { $0.id == id }
                } label: {
                    Image(systemName: "minus.circle")
                }
                .buttonStyle(.borderless)
                .accessibilityLabel(Text("Remove Contact Method"))
                .help(Text("Remove Contact Method"))
            }
        }
    }

    private var controls: some View {
        HStack {
            if conflict || (draft == nil && problem != nil) {
                Button("Reload Contact") { Task { await load() } }
            }
            Spacer()
            Button("Cancel", role: .cancel) { dismiss() }
                .keyboardShortcut(.cancelAction)
            Button("Save") { Task { await save() } }
                .keyboardShortcut(.defaultAction)
                .accessibilityIdentifier("contact.save")
                .disabled(draft?.isChanged != true || conflict)
        }
        .disabled(saving)
    }

    private func load() async {
        problem = nil
        saving = true
        defer { saving = false }
        do {
            let contact = try await store.readContact(id)
            draft = ContactDraft(contact)
            pending = nil
            conflict = false
        } catch is CancellationError {
            return
        } catch {
            problem = String(localized: "Could not load this contact.")
        }
    }

    private func save() async {
        guard !saving, let draft else { return }
        if TaskStore.lineProblem(draft.displayName, limit: TaskStore.maxContactName, required: true) != nil {
            problem = String(localized: "Enter a contact name of up to 200 characters.")
            return
        }
        let operation =
            pending.flatMap { $0.draft == draft ? $0 : nil } ?? Save(draft: draft, key: UUID().uuidString.lowercased())
        pending = operation
        problem = nil
        saving = true
        defer { saving = false }
        do {
            _ = try await store.saveContact(operation.draft, key: operation.key)
            dismiss()
        } catch let error as CallError where error.code == .revisionConflict {
            conflict = true
            problem = String(localized: "This contact changed elsewhere. Reload it to continue.")
        } catch let error as CallError where error.code == .validationFailed {
            problem = String(localized: "Check the name, notes, and contact methods.")
        } catch {
            problem = String(localized: "Could not save this contact. Try again.")
        }
    }
}

extension IPC.ContactMethodKind {
    fileprivate var title: LocalizedStringResource {
        switch self {
        case .email: "Email"
        case .phone: "Phone"
        case .url: "Web Address"
        }
    }
}
