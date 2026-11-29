import AppKit
import SwiftUI
import TasklineKit

/// The list the menu popover shows, Next by default, and the pop-up button
/// that picks another (docs/product.md, "Menu bar"): Inbox, All Tasks and
/// the groups reach the tasks without a deadline that Next leaves out. A
/// group that goes away gives way to Next.
struct MenuListChoice: View {
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        @Bindable var model = model
        MenuListButton(groups: store.groupRows, selection: $model.menuList)
            .frame(maxWidth: 260, alignment: .leading)
            .help(Text("Choose the list the menu shows"))
            .onChange(of: store.groupRows, initial: true) { model.leaveMissingMenuGroup() }
            .onChange(of: store.hasLoaded) { model.leaveMissingMenuGroup() }
    }
}

/// An AppKit pop-up button, for the reason PopUpChoice gives: the lists
/// first, then the groups, subgroups indented under their root group. A
/// long name is cut at the end.
private struct MenuListButton: NSViewRepresentable {
    let groups: [GroupRow]
    @Binding var selection: TaskList

    private static let filters: [TaskFilter] = [.next, .inbox, .all, .waiting]

    func makeNSView(context: Context) -> NSPopUpButton {
        let button = NSPopUpButton(frame: .zero, pullsDown: false)
        button.target = context.coordinator
        button.action = #selector(Coordinator.chose(_:))
        button.setAccessibilityIdentifier("menu.listChoice")
        button.setContentHuggingPriority(.defaultHigh, for: .horizontal)
        button.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        (button.cell as? NSPopUpButtonCell)?.lineBreakMode = .byTruncatingTail
        return button
    }

    func updateNSView(_ button: NSPopUpButton, context: Context) {
        context.coordinator.parent = self
        let entries =
            Self.filters.map { Entry(list: .filter($0), name: String(localized: $0.title), indented: false) }
            + groups.map { Entry(list: .group($0.id), name: $0.name, indented: !$0.isRoot) }
        if context.coordinator.entries != entries {
            context.coordinator.entries = entries
            let menu = NSMenu()
            for (index, entry) in entries.enumerated() {
                if index == Self.filters.count { menu.addItem(.separator()) }
                let item = NSMenuItem(title: entry.name, action: nil, keyEquivalent: "")
                item.indentationLevel = entry.indented ? 1 : 0
                item.tag = index
                menu.addItem(item)
            }
            button.menu = menu
        }
        if let index = entries.firstIndex(where: { $0.list == selection }),
            let item = button.menu?.items.first(where: { $0.tag == index && !$0.isSeparatorItem }),
            button.selectedItem !== item
        {
            button.select(item)
        }
        button.setAccessibilityLabel(
            String(
                localized: "menu.listChoice", defaultValue: "List",
                comment: "The menu's pop-up button that picks the list it shows."))
        button.isEnabled = context.environment.isEnabled
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    struct Entry: Equatable {
        let list: TaskList
        let name: String
        let indented: Bool
    }

    @MainActor
    final class Coordinator: NSObject {
        var parent: MenuListButton
        /// The items the menu has, to build it again only when they change.
        var entries: [Entry] = []

        init(_ parent: MenuListButton) {
            self.parent = parent
        }

        @objc func chose(_ button: NSPopUpButton) {
            guard let item = button.selectedItem, entries.indices.contains(item.tag) else { return }
            let chosen = entries[item.tag].list
            guard chosen != parent.selection else { return }
            parent.selection = chosen
        }
    }
}
