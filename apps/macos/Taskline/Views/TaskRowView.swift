import SwiftUI
import TasklineKit

/// One task: the completion button, the title and its markers. Completing
/// is the row's primary action (docs/ux.md §1); a row completed a moment ago
/// offers Undo inline, and pinning is in the context menu ([TaskActions]),
/// which the list adds.
struct TaskRowView: View {
    let row: TaskStore.Row
    var reviewsSources = false
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager
    @Environment(\.backgroundProminence) private var prominence

    private var isDone: Bool { row.state == .completing || row.state == .completed }

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Button {
                model.complete(row.id, undoManager: undoManager)
            } label: {
                Image(systemName: isDone ? "checkmark.circle.fill" : "circle")
                    .foregroundStyle(isDone ? AnyShapeStyle(.tint) : AnyShapeStyle(.secondary))
                    .imageScale(.large)
                    .contentTransition(.symbolEffect(.replace))
            }
            .buttonStyle(.borderless)
            .disabled(row.state != .saved)
            .accessibilityLabel(Text("Complete “\(row.title)”"))
            .accessibilityValue(isDone ? Text("Completed") : Text("Not completed"))
            .accessibilityIdentifier("task.complete")
            .help(Text("Complete Task"))

            Text(row.title)
                .strikethrough(isDone)
                .foregroundStyle(titleStyle)
                .lineLimit(2)
                .frame(maxWidth: .infinity, alignment: .leading)

            if reviewsSources, row.state == .saved {
                InboxSourceReview(taskID: row.id)
            }
            if store.isGathering(row.id) {
                ProgressView().controlSize(.small).accessibilityLabel("Checking Note…")
                Button("Stop Note Assistance", systemImage: "xmark.circle") { store.cancelGather(row.id) }
                    .buttonStyle(.borderless)
                    .labelStyle(.iconOnly)
                    .accessibilityIdentifier("task.cancelAssistance")
            }
            if let due = row.deadline.shortText() {
                DeadlineLabel(text: due, row: row)
            }
            if row.state == .saving {
                Text("Saving…").font(.caption)
            }
            if isDone, store.canUndoComplete(row.id) {
                // A borderless button draws its title in the accent color,
                // 3.5:1 on the window in light mode; the link color is 5.3:1
                // or more in every appearance (ColorContrastTests).
                Button("Undo") { model.undoComplete(row.id, undoManager: undoManager) }
                    .buttonStyle(.borderless)
                    .controlSize(.small)
                    .foregroundStyle(prominence.rowStyle(Color(nsColor: .linkColor), selected: .primary))
                    .accessibilityLabel(Text("Undo Completing “\(row.title)”"))
                    .accessibilityIdentifier("task.undo")
                    .help(Text("Undo Complete Task"))
            }
            if row.urgency == .urgent || row.urgency == .high {
                Image(systemName: row.urgency == .urgent ? "exclamationmark.2" : "exclamationmark")
                    .foregroundStyle(urgencyStyle)
                    .accessibilityLabel(row.urgency == .urgent ? Text("Urgent") : Text("High priority"))
                    .help(row.urgency == .urgent ? Text("Urgent") : Text("High priority"))
            }
            if row.pinned {
                Image(systemName: "pin.fill")
                    .foregroundStyle(.secondary)
                    .rotationEffect(.degrees(45))
                    .accessibilityLabel(Text("Pinned"))
                    .accessibilityIdentifier("task.pinned")
                    .help(Text("Pinned"))
            }
        }
        .padding(.vertical, 2)
        .contentShape(.rect)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("task.row")
        .onChange(of: isDone) { _, completed in
            InteractionTrace.confirm(completed ? .complete : .undo, task: row.id, afterLayout: true)
        }
        .accessibilityActions {
            if row.state == .saved {
                Button("Complete Task") { model.complete(row.id, undoManager: undoManager) }
                Button("Snooze 1 Hour") { model.snooze(row.id, .oneHour, undoManager: undoManager) }
                Button(row.pinned ? "Unpin from Next" : "Pin to Next") {
                    model.edit(row.id, .pinned(!row.pinned), undoManager: undoManager)
                }
            }
        }
    }

    private var titleStyle: AnyShapeStyle {
        isDone ? prominence.rowStyle(Color(.doneTitle), selected: .secondary) : AnyShapeStyle(.primary)
    }

    private var urgencyStyle: AnyShapeStyle {
        prominence.rowStyle(row.urgency == .urgent ? .red : Color(.highUrgencyIcon), selected: .primary)
    }
}

extension BackgroundProminence {
    /// color, or selected on a prominent background such as the accent
    /// color of a selected row in a list that has the focus. The system
    /// styles adapt to that background; the app's named colors meet the
    /// contrast rules on the window background (Assets.xcassets) and would
    /// not.
    func rowStyle(_ color: Color, selected: HierarchicalShapeStyle) -> AnyShapeStyle {
        self == .increased ? AnyShapeStyle(selected) : AnyShapeStyle(color)
    }
}

/// A task's deadline, in red once it has passed. The view draws itself again
/// at the moment the task becomes overdue, and at no other time.
struct DeadlineLabel: View {
    let text: String
    let row: TaskStore.Row
    @Environment(\.backgroundProminence) private var prominence

    var body: some View {
        TimelineView(.explicit(row.overdueAt.map { [$0] } ?? [])) { _ in
            let overdue = row.isOverdue(at: DisplayClock.now)
            Text(text)
                .font(.caption)
                .foregroundStyle(style(overdue: overdue))
                .accessibilityLabel(overdue ? Text("Overdue, due \(text)") : Text("Due \(text)"))
                .help(overdue ? Text("Overdue, due \(text)") : Text("Due \(text)"))
        }
    }

    private func style(overdue: Bool) -> AnyShapeStyle {
        overdue ? prominence.rowStyle(Color(.alertText), selected: .primary) : AnyShapeStyle(.primary)
    }
}

/// The commands for one task, in its context menu.
struct TaskActions: View {
    let row: TaskStore.Row
    let undoManager: UndoManager?
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        Button("Complete Task") { model.complete(row.id, undoManager: undoManager) }
            .disabled(row.state != .saved)
        Button(row.pinned ? "Unpin from Next" : "Pin to Next") {
            model.edit(row.id, .pinned(!row.pinned), undoManager: undoManager)
        }
        .disabled(row.state != .saved)
        MoveToGroupMenu(task: store.task(row.id), groups: store.groupRows) { group in
            model.move(row.id, to: group, undoManager: undoManager)
        }
        .disabled(row.state != .saved)
        Button("Archive") { model.archive(row.id, undoManager: undoManager) }
            .disabled(!store.canArchive(row.id))
        Button("Move to Recently Deleted") { model.moveToRecentlyDeleted(row.id, undoManager: undoManager) }
            .disabled(!store.canDelete(row.id))
        Divider()
        Button("Park…") { model.context.parkInInspector(row.id) }
            .disabled(row.state == .saving)
        Button("Resume") { model.context.resume(.task(row.id), title: row.title) }
            .disabled(row.state == .saving || store.currentContext?.ref == .task(row.id))
    }
}
