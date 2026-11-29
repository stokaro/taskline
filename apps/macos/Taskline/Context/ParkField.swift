import SwiftUI
import TasklineKit

/// The inline field of Park (docs/ux.md §4): the resume note, prefilled,
/// saved on Return at the revision it started from. Option+Return starts a
/// new line. Escape closes it without saving. When the note changed
/// elsewhere meanwhile, the field shows both versions and the user keeps
/// one; neither is replaced without that choice.
struct ParkField: View {
    @Bindable var editor: ParkEditor
    /// Saves a note, as TaskStore.park does.
    let park: ParkEditor.Park
    /// Called once the note is saved or the user kept the stored one, and on
    /// Escape.
    let onDone: () -> Void
    @FocusState private var focused: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            TextField(
                "Resume Note", text: $editor.draft, prompt: Text("Where you stopped and the next step"),
                axis: .vertical
            )
            .lineLimit(1...5)
            .textFieldStyle(.roundedBorder)
            .focused($focused)
            .disabled(editor.phase == .saving)
            .onSubmit { save() }
            .onExitCommand { onDone() }
            .onChange(of: editor.draft) { editor.edited() }
            .accessibilityIdentifier("park.field")
            if let problem = editor.problem {
                FieldProblemText(problem: problem, field: .details)
            }
            switch editor.phase {
            case .conflict(let stored):
                ParkConflict(stored: stored, mine: editor.draft) {
                    editor.keepStored()
                } useMine: {
                    Task { await editor.saveMine(with: park) }
                }
            case .failed(let failure):
                Text(ContextModel.message(failure))
                    .font(.caption)
                    .foregroundStyle(Color(.alertText))
                    .accessibilityIdentifier("park.failure")
            case .saving:
                ProgressView().controlSize(.small).accessibilityLabel(Text("Saving the Note…"))
            case .editing, .saved:
                Text("Return saves the note. Escape closes the field.")
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
            }
        }
        .onAppear { focused = true }
        .onChange(of: editor.phase) {
            if editor.phase == .saved {
                AccessibilityNotification.Announcement(String(localized: "Note saved")).post()
                onDone()
            }
        }
    }

    private func save() {
        Task { await editor.save(with: park) }
    }
}

/// Both versions of a note that changed elsewhere while the user typed.
private struct ParkConflict: View {
    let stored: String
    let mine: String
    let keepStored: () -> Void
    let useMine: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Label("The note changed somewhere else while you typed.", systemImage: "exclamationmark.triangle")
                .font(.callout)
            version(String(localized: "Saved Note"), stored)
            version(String(localized: "Your Note"), mine)
            HStack {
                Button("Keep Saved Note", action: keepStored)
                    .accessibilityIdentifier("park.keepStored")
                Button("Use My Note", action: useMine)
                    .accessibilityIdentifier("park.useMine")
            }
        }
        .padding(8)
        .background(.quaternary.opacity(0.5), in: .rect(cornerRadius: 8))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("park.conflict")
        .onAppear {
            AccessibilityNotification.Announcement(
                String(localized: "The note changed somewhere else while you typed.")
            )
            .post()
        }
    }

    private func version(_ label: String, _ text: String) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(label).font(.caption).foregroundStyle(Color(.secondaryText))
            Text(text.isEmpty ? String(localized: "No note") : text)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityElement(children: .combine)
    }
}

/// A resume note as text: its first lines, or that there is none.
struct ResumeNoteText: View {
    let note: String
    let updatedAt: Date?
    var lineLimit: Int?

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            if note.isEmpty {
                Text("No resume note yet.")
                    .foregroundStyle(Color(.secondaryText))
            } else {
                Text(note)
                    .lineLimit(lineLimit)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let updatedAt, !note.isEmpty {
                Text("Parked \(updatedAt, format: .relative(presentation: .named))")
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("context.note")
    }
}
