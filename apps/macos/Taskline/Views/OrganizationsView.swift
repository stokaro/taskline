import Foundation
import SwiftUI
import TasklineKit

struct OrganizationsView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var loading = true
    @State private var saving = false
    @State private var problem: LocalizedStringKey?
    @State private var editor: OrganizationEditor?

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Organizations").font(.title3)
            if loading {
                ProgressView()
            } else if store.organizationRows.isEmpty && problem == nil {
                Text("No organizations configured.")
                    .accessibilityIdentifier("organizations.empty")
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 10) {
                        ForEach(store.organizationRows) { organization in
                            row(organization)
                            Divider()
                        }
                    }
                }
            }
            if let problem {
                Text(problem).foregroundStyle(Color(.alertText))
            }
            HStack {
                Button("Add Organization…") { editor = .add }
                    .disabled(saving)
                    .accessibilityIdentifier("organizations.add")
                Button("Refresh Status") { Task { await refresh() } }
                    .disabled(saving)
                Spacer()
                Button("Close") { dismiss() }.keyboardShortcut(.cancelAction)
            }
        }
        .padding(18)
        .frame(width: 520, height: 340)
        .hostingViewLabel(String(localized: "Organizations"))
        .accessibilityHidden(editor != nil)
        .task { await refresh() }
        .sheet(item: $editor) { editor in
            switch editor {
            case .add: OrganizationNameView(organization: nil)
            case .rename(let organization): OrganizationNameView(organization: organization)
            }
        }
    }

    private func row(_ organization: IPC.Organization) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text(verbatim: organization.name).fontWeight(.medium)
                Spacer()
                Button("Rename…") { editor = .rename(organization) }
                    .disabled(saving)
            }
            Toggle(
                "Personal sources may receive this organization's notes",
                isOn: Binding(
                    get: { organization.personalSourcesAllowed ?? false },
                    set: { changePersonalSources($0, organization: organization) })
            )
            .toggleStyle(.checkbox)
            .disabled(saving)
            .accessibilityIdentifier("organizations.personalSources")
        }
        .accessibilityElement(children: .contain)
    }

    private func changePersonalSources(_ allow: Bool, organization: IPC.Organization) {
        guard !saving else { return }
        saving = true
        problem = nil
        Task {
            defer { saving = false }
            do {
                try await store.setPersonalSourcesAllowed(allow, for: organization)
            } catch {
                await refresh()
                problem = "Could not change this organization's personal source setting."
            }
        }
    }

    private func refresh() async {
        do {
            try await store.refreshOrganizationSettings()
            problem = nil
        } catch {
            problem = "Could not load organizations."
        }
        loading = false
    }
}

private enum OrganizationEditor: Identifiable {
    case add
    case rename(IPC.Organization)

    var id: String {
        switch self {
        case .add: "add"
        case .rename(let organization): organization.id
        }
    }
}

private struct OrganizationNameView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var name: String
    @State private var key = UUID().uuidString.lowercased()
    @State private var saving = false
    @State private var problem: LocalizedStringKey?
    let organization: IPC.Organization?

    init(organization: IPC.Organization?) {
        self.organization = organization
        _name = State(initialValue: organization?.name ?? "")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Form {
                TextField("Name", text: $name)
                    .accessibilityIdentifier("organizations.name")
                    .onChange(of: name) { key = UUID().uuidString.lowercased() }
            }
            if let problem {
                Text(problem).foregroundStyle(Color(.alertText))
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save") { Task { await save() } }
                    .keyboardShortcut(.defaultAction)
                    .disabled(!canSave)
                    .accessibilityIdentifier("organizations.save")
            }
        }
        .padding(18)
        .frame(width: 390)
        .hostingViewLabel(String(localized: "Organization Name"))
        .disabled(saving)
        .interactiveDismissDisabled(saving)
    }

    private var canSave: Bool {
        !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && name != organization?.name
    }

    private func save() async {
        guard !saving, canSave else { return }
        saving = true
        problem = nil
        defer { saving = false }
        do {
            try await store.saveOrganizationName(name, replacing: organization, key: key)
            dismiss()
        } catch let error as CallError where error.code == .revisionConflict {
            try? await store.refreshOrganizationSettings()
            problem = "This organization changed. Reopen it before renaming."
        } catch {
            problem = "Could not save this organization."
        }
    }
}
