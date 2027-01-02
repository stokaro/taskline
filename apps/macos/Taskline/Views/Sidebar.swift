import SwiftUI
import TasklineKit

/// The main window's sidebar: the lists, then the groups, two levels deep,
/// with New Group below them (docs/product.md, "Main window"). A subgroup
/// sits indented under its root group. A view of its own, so typing in the
/// search field does not count the badges again.
struct Sidebar: View {
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        let groups = store.groupRows
        let counts = store.groupCounts
        List(selection: selection) {
            ForEach(TaskFilter.allCases, id: \.self) { filter in
                Label {
                    Text(filter.title)
                } icon: {
                    Image(systemName: filter.symbol)
                }
                .badge(store.count(in: .filter(filter)))
                .taskDrop(into: .filter(filter))
                .tag(TaskList.filter(filter))
                .accessibilityIdentifier("sidebar.\(filter.rawValue)")
            }
            if !groups.isEmpty {
                Section("Groups") {
                    ForEach(groups) { group in
                        GroupSidebarRow(group: group, parent: group.parentID.flatMap { store.groupRow($0) })
                            .badge(counts[group.id] ?? 0)
                            .taskDrop(into: .group(group.id))
                            .tag(TaskList.group(group.id))
                    }
                }
            }
            ShelfSidebarRows()
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            VStack(alignment: .leading, spacing: 0) {
                if let status = store.replicaStatus {
                    ReplicaIndicator(status: status)
                }
                addGroup
            }
        }
        .onChange(of: groups, initial: true) { model.leaveMissingGroup() }
        .onChange(of: store.hasLoaded) { model.leaveMissingGroup() }
    }

    private var addGroup: some View {
        Button {
            model.newGroup()
        } label: {
            Label("New Group", systemImage: "plus")
        }
        .buttonStyle(.borderless)
        // The accent color is 3.5:1 on the window in light mode; the
        // label color meets 4.5:1 (docs/ux.md §6).
        .foregroundStyle(.primary)
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
        .frame(maxWidth: .infinity, alignment: .leading)
        .help(Text("Make a group for tasks"))
        .accessibilityIdentifier("sidebar.newGroup")
    }

    private var selection: Binding<TaskList?> {
        Binding(
            get: { model.list },
            set: { list in
                if let list { model.list = list }
            })
    }
}

/// A group in the sidebar, with its commands in the context menu.
private struct GroupSidebarRow: View {
    let group: GroupRow
    /// The root group of a subgroup.
    let parent: GroupRow?
    @Environment(AppModel.self) private var model

    var body: some View {
        Label {
            Text(verbatim: group.name).lineLimit(1)
        } icon: {
            Image(systemName: "folder")
        }
        .padding(.leading, group.isRoot ? 0 : 16)
        .help(Text(verbatim: parent.map { "\($0.name) / \(group.name)" } ?? group.name))
        .accessibilityElement(children: .combine)
        .accessibilityLabel(accessibilityName)
        .accessibilityIdentifier("sidebar.group")
        .contextMenu {
            if group.isRoot {
                Button("New Subgroup…") { model.newGroup(under: group.id) }
                    .disabled(group.isSaving)
            }
            Button("Rename Group…") { model.renameGroup(group.id) }
                .disabled(group.isSaving)
            Divider()
            Button("Park…") { model.context.switcher.showCard(.group(group.id), parking: true) }
                .disabled(group.isSaving)
            Button("Resume") { model.context.resume(.group(group.id), title: group.name) }
                .disabled(group.isSaving || model.store.currentContext?.ref == .group(group.id))
        }
    }

    /// A subgroup names its root group, since VoiceOver does not read the
    /// indentation.
    private var accessibilityName: Text {
        guard let parent else { return Text(verbatim: group.name) }
        return Text("\(group.name), in \(parent.name)")
    }
}

/// Names a new group or renames one. Return saves, Escape cancels, and a
/// name the core would refuse stays with the reason under the field.
struct GroupNameSheet: View {
    let sheet: GroupSheet
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var name = ""
    @State private var initialOrganization: String?
    @State private var organizationID: String?
    @State private var problem: GroupNameProblem?
    @FocusState private var focused: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(title)
                .font(.headline)
                .fixedSize(horizontal: false, vertical: true)
            TextField(text: $name, prompt: Text("Name")) {
                Text("Name")
            }
            .textFieldStyle(.roundedBorder)
            .focused($focused)
            .onSubmit(save)
            .accessibilityIdentifier("group.name")
            if !store.organizationRows.isEmpty || organizationID != nil {
                Picker("Organization", selection: $organizationID) {
                    if parentID == nil {
                        Text("No Organization").tag(nil as String?)
                    } else {
                        Text("Inherit from Parent").tag(nil as String?)
                    }
                    ForEach(store.organizationRows) { organization in
                        Text(verbatim: organization.name).tag(Optional(organization.id))
                    }
                    if let id = organizationID, store.organizationName(id) == nil {
                        Text("Unknown Organization").tag(Optional(id))
                    }
                }
                .accessibilityIdentifier("group.organization")
            }
            if let problem {
                Text(Self.message(problem))
                    .font(.caption)
                    .foregroundStyle(Color(.alertText))
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("group.problem")
                    .onAppear { AccessibilityNotification.Announcement(Self.message(problem)).post() }
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button(saveTitle) { save() }
                    .keyboardShortcut(.defaultAction)
                    .accessibilityIdentifier("group.save")
            }
        }
        .padding(20)
        .frame(width: 340)
        // The title names the sheet. The group in it would read "New Group,
        // group", so it is named for what it holds.
        .hostingViewLabel(String(localized: "Name"), window: title)
        .onAppear {
            if case .rename(let id) = sheet {
                name = store.groupRow(id)?.name ?? ""
                initialOrganization = store.assignedGroupOrganization(id)
                organizationID = initialOrganization
            }
            focused = true
        }
        .onChange(of: name) { problem = nil }
    }

    private var title: String {
        switch sheet {
        case .new(nil):
            String(localized: "New Group")
        case .new(let parent?):
            String(localized: "New Subgroup in “\(store.groupRow(parent)?.name ?? "")”")
        case .rename:
            String(localized: "Rename Group")
        }
    }

    private var saveTitle: LocalizedStringKey {
        if case .rename = sheet {
            organizationID == initialOrganization ? "Rename" : "Save"
        } else {
            "Create"
        }
    }

    private var parentID: String? {
        switch sheet {
        case .new(let parent): parent
        case .rename(let id): store.groupRow(id)?.parentID
        }
    }

    private var organizationPatch: IPC.Patch<String> {
        if organizationID == initialOrganization { return .absent }
        return organizationID.map(IPC.Patch.set) ?? .null
    }

    private func save() {
        let result =
            switch sheet {
            case .new(let parent): store.createGroup(named: name, under: parent, organizationID: organizationID)
            case .rename(let id): store.renameGroup(id, to: name, organizationID: organizationPatch)
            }
        switch result {
        case .queued(let id):
            if case .new = sheet { model.list = .group(id) }
            dismiss()
        case .unchanged, .unavailable:
            dismiss()
        case .invalid(let found):
            problem = found
        }
    }

    static func message(_ problem: GroupNameProblem) -> String {
        switch problem {
        case .empty:
            String(localized: "A group needs a name.")
        case .tooLong(let count):
            String(localized: "The name is too long: \(count) of \(TitleCheck.maxLength) characters.")
        case .invalidCharacter:
            String(localized: "A name cannot hold tabs, line breaks or other control characters.")
        case .duplicate:
            String(localized: "Another group here already has this name.")
        }
    }
}
