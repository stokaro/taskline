import AppKit
import SwiftUI
import TasklineKit

/// The inspector's group: Inbox or a group, chosen directly
/// (docs/product.md, "Task field contract"). Choosing one moves the task
/// at once, and Edit > Undo Move Task puts it back.
struct GroupField: View {
    let task: IPC.TaskSummary
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager

    var body: some View {
        LabeledContent {
            GroupChoice(
                groups: store.groupRows, current: current,
                selection: Binding(
                    get: { task.groupID },
                    set: { model.move(task.id, to: $0, undoManager: undoManager) }))
        } label: {
            Text("Group").accessibilityHidden(true)
        }
    }

    /// The task's group when the sidebar does not show it, because it is
    /// archived, so the pop-up can still name it.
    private var current: GroupRow? {
        guard let id = task.groupID, store.groupRow(id) == nil else { return nil }
        return GroupRow(id: id, name: store.groupName(id) ?? String(localized: "Archived Group"), parentID: nil)
    }
}

/// A pop-up button of Inbox and the groups, subgroups indented under their
/// root group. It is AppKit's, for the reason PopUpChoice gives, and a long
/// name is cut at the end rather than widening the inspector.
struct GroupChoice: NSViewRepresentable {
    let groups: [GroupRow]
    /// A group to list though the sidebar does not show it.
    let current: GroupRow?
    /// The group; nil is Inbox.
    @Binding var selection: String?

    /// What an item stands for: Inbox has the empty string, which is never
    /// a group's ID.
    private static let inbox = ""

    func makeNSView(context: Context) -> NSPopUpButton {
        let button = NSPopUpButton(frame: .zero, pullsDown: false)
        button.target = context.coordinator
        button.action = #selector(Coordinator.chose(_:))
        button.setAccessibilityIdentifier("inspector.group")
        button.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        (button.cell as? NSPopUpButtonCell)?.lineBreakMode = .byTruncatingTail
        return button
    }

    func updateNSView(_ button: NSPopUpButton, context: Context) {
        context.coordinator.parent = self
        let entries =
            [GroupRow(id: Self.inbox, name: String(localized: "Inbox"), parentID: nil)] + groups
            + (current.map { [$0] } ?? [])
        if context.coordinator.entries != entries {
            context.coordinator.entries = entries
            let menu = NSMenu()
            for (index, entry) in entries.enumerated() {
                if index == 1 { menu.addItem(.separator()) }
                let item = NSMenuItem(title: entry.name, action: nil, keyEquivalent: "")
                item.indentationLevel = entry.isRoot ? 0 : 1
                item.representedObject = entry.id
                menu.addItem(item)
            }
            button.menu = menu
        }
        let wanted = selection ?? Self.inbox
        if let item = button.itemArray.first(where: { $0.representedObject as? String == wanted }),
            button.selectedItem !== item
        {
            button.select(item)
        }
        button.setAccessibilityLabel(String(localized: "Group"))
        button.isEnabled = context.environment.isEnabled
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    @MainActor
    final class Coordinator: NSObject {
        var parent: GroupChoice
        /// The items the menu has, to build it again only when they change.
        var entries: [GroupRow] = []

        init(_ parent: GroupChoice) {
            self.parent = parent
        }

        @objc func chose(_ button: NSPopUpButton) {
            guard let id = button.selectedItem?.representedObject as? String else { return }
            let chosen = id == GroupChoice.inbox ? nil : id
            guard chosen != parent.selection else { return }
            parent.selection = chosen
        }
    }
}

/// Move to Group, in a row's context menu and in the Task menu
/// (docs/ux.md §2): Inbox and the groups, with the task's own checked. A
/// subgroup names its root group, as in "Home / Errands", since the menu
/// does not indent it.
struct MoveToGroupMenu: View {
    let task: IPC.TaskSummary?
    let groups: [GroupRow]
    let move: @MainActor (String?) -> Void

    var body: some View {
        Picker("Move to Group", selection: Binding(get: { task?.groupID }, set: move)) {
            Text("Inbox").tag(String?.none)
            Divider()
            ForEach(groups) { group in
                Text(verbatim: name(of: group)).tag(String?.some(group.id))
            }
        }
        .pickerStyle(.menu)
        .disabled(task == nil)
    }

    private func name(of group: GroupRow) -> String {
        guard let parent = group.parentID, let root = groups.first(where: { $0.id == parent }) else {
            return group.name
        }
        return "\(root.name) / \(group.name)"
    }
}
