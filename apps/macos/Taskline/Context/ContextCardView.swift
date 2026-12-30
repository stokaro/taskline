import AppKit
import SwiftUI
import TasklineKit

/// The context card in Open Quickly (docs/ux.md §4): the resume note, the
/// next open tasks, a task's first links and its people, and the recent
/// activity, without further navigation. Its primary action is Resume
/// (Cmd+R); an open task also offers Start. A completed, canceled or
/// archived target says so, since it can still be the current context.
struct ContextCardView: View {
    let content: ContextCardContent
    let controller: OpenQuicklyController
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            header
            note
            if let gaps = content.snapshot?.gaps, !gaps.isEmpty { ContextGapsView(gaps: gaps) }
            if !nextActions.isEmpty {
                section(String(localized: "Next")) {
                    ForEach(nextActions) { task in
                        Button {
                            model.context.show(taskID: task.id)
                        } label: {
                            Label(task.title, systemImage: task.pinned ? "pin" : "circle")
                                .lineLimit(1)
                        }
                        .buttonStyle(.borderless)
                        .accessibilityIdentifier("context.nextTask")
                    }
                }
            }
            if let snapshot = content.snapshot, !snapshot.waiting.isEmpty {
                ContextWaitingSection(rows: snapshot.waiting, more: snapshot.moreTasks)
            }
            if let snapshot = content.snapshot, !(snapshot.conflicts ?? []).isEmpty || snapshot.moreConflicts == true {
                ContextConflictsSection(rows: snapshot.conflicts ?? [], more: snapshot.moreConflicts == true) {
                    await controller.refreshCard(content.ref)
                }
            }
            if !content.links.isEmpty {
                section(String(localized: "Links")) {
                    ForEach(content.links) { link in
                        if let url = link.url {
                            Link(link.title, destination: url).lineLimit(1)
                        } else {
                            Text(link.title).lineLimit(1).textSelection(.enabled)
                        }
                    }
                }
            }
            if !content.people.isEmpty {
                section(String(localized: "People")) {
                    Text(content.people.map(\.name).formatted(.list(type: .and)))
                }
            }
            if !content.activity.isEmpty {
                section(String(localized: "Recent Activity")) {
                    ForEach(content.activity.prefix(5)) { activity in
                        ActivityRow(activity: activity, kind: content.ref.kind)
                    }
                }
            }
            if store.canReviewContextItems {
                ContextItemsSection(target: content.ref, snapshot: content.snapshot) {
                    await controller.refreshCard(content.ref)
                }
                .id(content.ref)
            }
            if store.canReviewContextChanges { ContextChangesSection(target: content.ref).id(content.ref) }
            actions
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(Text("Context"))
        .accessibilityIdentifier("context.card")
        .onAppear { Metrics.contextCardShown() }
    }

    private var nextActions: [ContextCardContent.NextTask] {
        let waiting = Set(content.snapshot?.waiting.map(\.taskID) ?? [])
        return content.nextTasks.filter { !waiting.contains($0.id) }
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: content.ref.kind == .group ? "folder" : "circle")
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            Text(content.title)
                .font(.headline)
                .lineLimit(2)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier("context.title")
            if let state = stateText {
                Text(state)
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
                    .accessibilityIdentifier("context.state")
            }
            Spacer(minLength: 8)
            if content.isCurrent {
                Text("Current Context")
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
                    .accessibilityIdentifier("context.current")
            }
        }
    }

    /// The archive or the status of a task other than open.
    private var stateText: String? {
        switch content.state {
        case .archived: String(localized: "Archived")
        case .completed, .canceled: content.status?.title
        case .active: content.status.flatMap { $0 == .open ? nil : $0.title }
        }
    }

    @ViewBuilder private var note: some View {
        if let editor = controller.parkEditor {
            ParkField(editor: editor, park: controller.parkAction, onDone: controller.endParking)
        } else {
            HStack(alignment: .firstTextBaseline) {
                ResumeNoteText(note: content.note, updatedAt: content.noteUpdatedAt, lineLimit: 4)
                Spacer(minLength: 8)
                Button("Park…") { controller.startParking() }
                    .help(Text("Park (\(AppShortcut.switcherPark.combo.description))"))
                    .accessibilityIdentifier("context.park")
            }
        }
    }

    private var actions: some View {
        HStack {
            if content.ref.kind == .task {
                Button("Show in Taskline") { model.context.show(taskID: content.ref.id) }
                    .accessibilityIdentifier("context.show")
            }
            Spacer()
            if content.canStart {
                Button("Start") { controller.start(undoManager: undoManager) }
                    .help(Text("Sets the task to In Progress."))
                    .accessibilityIdentifier("context.start")
            }
            Button("Resume") { controller.resume() }
                .buttonStyle(.borderedProminent)
                .help(Text("Makes this the current context (\(AppShortcut.switcherResume.combo.description))."))
                .disabled(content.isCurrent)
                .accessibilityIdentifier("context.resume")
        }
    }

    private func section(_ title: String, @ViewBuilder content: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title)
                .font(.subheadline.weight(.semibold))
                .accessibilityAddTraits(.isHeader)
            content()
        }
        .accessibilityElement(children: .contain)
    }
}

/// One command of the recent activity: what it did, to what in a group,
/// through which client, and when.
private struct ActivityRow: View {
    let activity: ContextCardContent.Activity
    let kind: IPC.ContextKind
    @Environment(TaskStore.self) private var store

    var body: some View {
        HStack(alignment: .firstTextBaseline) {
            Text(description).lineLimit(1)
            Spacer(minLength: 8)
            Text(activity.at, format: .relative(presentation: .named))
                .font(.caption)
                .foregroundStyle(Color(.secondaryText))
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("context.activity")
    }

    private var description: String {
        var text = Self.title(activity.action)
        if kind == .group, !activity.isOwn, let target = activity.target {
            let name = target.kind == .task ? store.title(of: target.id) : store.groupName(target.id)
            if let name { text = String(localized: "\(text): \(name)") }
        }
        if activity.viaMCP {
            text = String(localized: "\(text), through \(activity.client ?? String(localized: "an MCP client"))")
        }
        return text
    }

    static func title(_ action: ContextCardContent.Action) -> String {
        switch action {
        case .created: String(localized: "Created")
        case .edited: String(localized: "Edited")
        case .completed: String(localized: "Completed")
        case .reopened: String(localized: "Reopened")
        case .canceled: String(localized: "Canceled")
        case .statusChanged: String(localized: "Status changed")
        case .archived: String(localized: "Archived")
        case .unarchived: String(localized: "Unarchived")
        case .deleted: String(localized: "Deleted")
        case .restored: String(localized: "Restored")
        case .moved: String(localized: "Moved")
        case .parked: String(localized: "Parked")
        case .resumed: String(localized: "Resumed")
        case .snoozed: String(localized: "Snoozed")
        case .linksChanged: String(localized: "Links changed")
        case .peopleChanged: String(localized: "People changed")
        case .organizationChanged: String(localized: "Organization changed")
        case .other(let command): command
        }
    }
}
