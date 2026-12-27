import AppKit
import KeyboardShortcuts
import SwiftUI
import TasklineKit

/// The content of Open Quickly: the search field, then the list of groups,
/// tasks and commands, or the card of the context the user opened.
struct OpenQuicklyView: View {
    let controller: OpenQuicklyController
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            CaptureTextField(
                text: query, placeholder: searchPlaceholder,
                label: searchLabel, identifier: "openQuickly.field",
                focusRequest: controller.focusRequest, onSubmit: controller.activate, onPasteRest: { _ in },
                onMove: controller.move, isSearch: true)
            if controller.showsCard {
                cardArea
            } else {
                OpenQuicklyList(controller: controller)
            }
            if !controller.isChoosingTask { footer }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 12)
        .frame(width: OpenQuicklyPanel.contentWidth)
        .fixedSize(horizontal: false, vertical: true)
        .hostingViewLabel(searchLabel)
        .onChange(of: store.recentContexts) { controller.refresh(queryChanged: false) }
        .onChange(of: store.groupRows) { controller.refresh(queryChanged: false) }
    }

    private var searchPlaceholder: String {
        controller.isChoosingTask
            ? String(localized: "Search tasks") : String(localized: "Search groups, tasks and commands")
    }

    private var searchLabel: String {
        controller.isChoosingTask ? String(localized: "Link to Task") : String(localized: "Open Quickly")
    }

    /// The search field's text. The field sets it while it handles the key,
    /// so the rows and the timing of the search start from that key.
    private var query: Binding<String> {
        Binding(get: { controller.list.query }, set: { controller.setQuery($0) })
    }

    @ViewBuilder private var cardArea: some View {
        if let problem = controller.problem {
            Label(problem, systemImage: "exclamationmark.triangle")
                .font(.callout)
                .foregroundStyle(Color(.alertText))
                .accessibilityIdentifier("openQuickly.problem")
        }
        if let card = controller.card {
            ContextCardView(content: card, controller: controller).id(card.ref)
        } else if controller.problem == nil {
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text("Loading…")
            }
            .accessibilityElement(children: .combine)
        }
    }

    /// The keys of the panel, and while Open Quickly has no global shortcut
    /// the one the app proposes for it.
    @ViewBuilder private var footer: some View {
        let shortcut = model.context.shortcut
        Divider()
        HStack(spacing: 12) {
            Text(controller.showsCard ? cardKeys : listKeys)
                .font(.caption)
                .foregroundStyle(Color(.secondaryText))
            Spacer(minLength: 8)
            if shortcut.shortcut == nil, let proposal = shortcut.proposal {
                Button("Use \(proposal.description) from Any App") { shortcut.useProposal() }
                    .controlSize(.small)
                    .accessibilityIdentifier("openQuickly.useProposedShortcut")
                    .help(Text(GlobalShortcutSetting.message(.clear, proposal.description)))
            }
        }
    }

    private var listKeys: String {
        String(localized: "↩ Open   ⌘R Resume   ⌘L Park   ⌘1–⌘5 Recent   ⎋ Close")
    }

    private var cardKeys: String {
        String(localized: "⌘R Resume   ⌘L Park   ⎋ Back")
    }
}

/// The rows of Open Quickly. The search field keeps the focus; the arrows
/// move the selection, which the list keeps in view.
private struct OpenQuicklyList: View {
    let controller: OpenQuicklyController

    private func emptyTitle(for query: String) -> LocalizedStringKey {
        if controller.isChoosingTask { return query.isEmpty ? "Search for a task to link." : "No task matches." }
        return query.isEmpty ? "Nothing to switch to yet." : "No group, task or command matches."
    }

    var body: some View {
        let list = controller.list
        if list.items.isEmpty {
            Text(emptyTitle(for: list.query))
                .foregroundStyle(Color(.secondaryText))
                .padding(.vertical, 6)
                .accessibilityIdentifier("openQuickly.empty")
        } else {
            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 2) {
                        ForEach(Array(list.items.enumerated()), id: \.element.id) { index, item in
                            OpenQuicklyRow(item: item, selected: index == list.selection) {
                                controller.open(item.id)
                            }
                            .id(item.id)
                        }
                    }
                    // A lazy stack is an element of its own in the scroll
                    // view, and has no name unless it gets one here.
                    .accessibilityElement(children: .contain)
                    .accessibilityLabel(Text("Search Results"))
                }
                .scrollBounceBehavior(.basedOnSize)
                .frame(maxHeight: 360)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("openQuickly.list")
                .onChange(of: list.selection) {
                    if let item = list.selectedItem { proxy.scrollTo(item.id) }
                }
            }
        }
    }
}

/// One row: what it is, its title, where it is, and the key of a recent
/// context.
private struct OpenQuicklyRow: View {
    let item: OpenQuicklyItem
    let selected: Bool
    let open: () -> Void

    var body: some View {
        Button(action: open) {
            HStack(spacing: 8) {
                Image(systemName: icon)
                    .frame(width: 18)
                    .accessibilityHidden(true)
                Text(title)
                    .lineLimit(1)
                if let detail {
                    Text(detail)
                        .font(.caption)
                        .foregroundStyle(selected ? AnyShapeStyle(textColor) : AnyShapeStyle(Color(.secondaryText)))
                        .lineLimit(1)
                }
                Spacer(minLength: 8)
                if let key {
                    Text(key).font(.caption.monospaced()).accessibilityHidden(true)
                }
            }
            .foregroundStyle(selected ? AnyShapeStyle(textColor) : AnyShapeStyle(.primary))
            .padding(.horizontal, 8)
            .padding(.vertical, 5)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(selected ? Color(nsColor: .selectedContentBackgroundColor) : .clear, in: .rect(cornerRadius: 6))
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(Text([title, detail].compactMap(\.self).joined(separator: ", ")))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("openQuickly.row")
    }

    private var textColor: Color { Color(nsColor: .alternateSelectedControlTextColor) }

    private var title: String {
        switch item {
        case .context(let entry): entry.title
        case .command(let command): command.title
        }
    }

    private var icon: String {
        switch item {
        case .context(let entry) where entry.ref.kind == .group: "folder"
        case .context(let entry) where entry.status == .completed: "checkmark.circle"
        case .context(let entry) where entry.status == .canceled: "xmark.circle"
        case .context: "circle"
        case .command: "command"
        }
    }

    /// The status, archive and parent group of a context, or that a row is a
    /// command.
    private var detail: String? {
        switch item {
        case .context(let entry):
            var parts: [String] = []
            if entry.isCurrent { parts.append(String(localized: "Current")) }
            if entry.archived { parts.append(String(localized: "Archived")) }
            if let status = entry.status, status != .open { parts.append(status.title) }
            if let parent = entry.parent { parts.append(String(localized: "in \(parent)")) }
            return parts.isEmpty ? nil : parts.joined(separator: " · ")
        case .command:
            return String(localized: "Command")
        }
    }

    /// Cmd+1 to Cmd+5 for the recent contexts.
    private var key: String? {
        guard case .context(let entry) = item, let recent = entry.recent else { return nil }
        return AppShortcut.switcherRecent[recent].combo.description
    }
}
