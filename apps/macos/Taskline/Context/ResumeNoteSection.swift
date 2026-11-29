import SwiftUI
import TasklineKit

/// The resume note at the top of the inspector (docs/ux.md §4), with Park,
/// which opens the note's field in place. Context > Park and the row's
/// Park open it too.
struct ResumeNoteSection: View {
    let task: IPC.TaskSummary
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @State private var editor: ParkEditor?

    var body: some View {
        let note = store.resumeNote(of: task.id)
        Section("Resume Note") {
            if let editor {
                ParkField(editor: editor, park: park) { self.editor = nil }
            } else {
                HStack(alignment: .firstTextBaseline) {
                    if let note {
                        ResumeNoteText(note: note.text, updatedAt: note.updatedAt)
                    } else {
                        ProgressView().controlSize(.small)
                    }
                    Spacer(minLength: 8)
                    Button("Park…") { startParking() }
                        .disabled(note == nil)
                        .accessibilityIdentifier("inspector.park")
                }
            }
        }
        .onAppear { takeRequest() }
        .onChange(of: model.context.inspectorParkTarget) { takeRequest() }
        .onChange(of: note) { takeRequest() }
    }

    private var park: ParkEditor.Park {
        { [store] ref, note, revision in await store.park(ref, note: note, expectedRevision: revision) }
    }

    /// Opens the field when Park asked for this task, once its note is read.
    private func takeRequest() {
        guard model.context.inspectorParkTarget == task.id, store.resumeNote(of: task.id) != nil else { return }
        model.context.inspectorParkTarget = nil
        startParking()
    }

    private func startParking() {
        guard let note = store.resumeNote(of: task.id) else { return }
        editor = ParkEditor(ref: .task(task.id), note: note.text, revision: note.revision)
    }
}

/// The current context at the top of the popover (docs/ux.md §4): its
/// title and state, its resume note, and Park (Cmd+L), which opens the
/// note's field in place. A click on the title opens its card.
struct CurrentContextRow: View {
    let current: IPC.ContextCard
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var editor: ParkEditor?

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(alignment: .firstTextBaseline) {
                Text("Current Context")
                    .font(.headline)
                    .accessibilityAddTraits(.isHeader)
                Spacer(minLength: 8)
                if editor == nil {
                    Button("Park…") { startParking() }
                        .buttonStyle(.borderless)
                        .accessibilityIdentifier("menu.park")
                }
            }
            Button {
                dismiss()
                model.context.switcher.showCard(current.ref)
            } label: {
                HStack(spacing: 6) {
                    Image(systemName: current.kind == .group ? "folder" : "circle")
                        .accessibilityHidden(true)
                    Text(current.displayTitle).lineLimit(1)
                    if let state {
                        Text(state).font(.caption).foregroundStyle(Color(.secondaryText))
                    }
                }
            }
            .buttonStyle(.borderless)
            .help(Text("Show the context card"))
            .accessibilityIdentifier("menu.currentContext")
            if let editor {
                ParkField(editor: editor, park: park) { self.editor = nil }
            } else {
                ResumeNoteText(note: current.resumeNote ?? "", updatedAt: current.resumeUpdatedAt?.date, lineLimit: 2)
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("menu.context")
        .onChange(of: model.context.popoverParkRequest) { startParking() }
    }

    /// The archive or the status of a task other than open or in progress.
    private var state: String? {
        if current.archivedAt != nil { return String(localized: "Archived") }
        guard let status = current.status, status != .open, status != .inProgress else { return nil }
        return status.title
    }

    private var park: ParkEditor.Park {
        { [store] ref, note, revision in await store.park(ref, note: note, expectedRevision: revision) }
    }

    private func startParking() {
        editor = ParkEditor(ref: current.ref, note: current.resumeNote ?? "", revision: current.revision)
    }
}
