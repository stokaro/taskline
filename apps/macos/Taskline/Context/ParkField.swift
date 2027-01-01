import AppKit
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
    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            ParkNoteInput(text: draft, save: save, cancel: onDone)
                .frame(height: 58)
                .disabled(editor.phase == .saving)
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
        .onChange(of: editor.phase) {
            if editor.phase == .saved {
                AccessibilityNotification.Announcement(String(localized: "Note saved")).post()
                onDone()
            }
        }
    }

    private var draft: Binding<String> {
        Binding(
            get: { editor.draft },
            set: { next in
                guard next != editor.draft else { return }
                editor.draft = next
                editor.edited()
            })
    }

    private func save() {
        let timing = InteractionTrace.start(.park)
        Task {
            await editor.save(with: park)
            if editor.phase == .saved { timing?.finish() }
        }
    }
}

/// AppKit owns focus and text commands in both the nonactivating panel and
/// the inspector. Plain Return saves; Option+Return keeps writing the note.
private struct ParkNoteInput: NSViewRepresentable {
    @Binding var text: String
    let save: () -> Void
    let cancel: () -> Void

    func makeNSView(context: Context) -> InputScrollView {
        let view = InputScrollView()
        let field = NSTextView(frame: .zero)
        field.string = text
        field.setSelectedRange(NSRange(location: text.utf16.count, length: 0))
        field.font = .systemFont(ofSize: NSFont.systemFontSize)
        field.delegate = context.coordinator
        field.isRichText = false
        field.allowsUndo = true
        field.isVerticallyResizable = true
        field.isHorizontallyResizable = false
        field.autoresizingMask = [.width]
        field.textContainer?.size = NSSize(width: 0, height: CGFloat.greatestFiniteMagnitude)
        field.textContainer?.widthTracksTextView = true
        field.textContainerInset = NSSize(width: 4, height: 4)
        field.setAccessibilityLabel(String(localized: "Resume Note"))
        field.setAccessibilityIdentifier("park.field")
        view.borderType = .bezelBorder
        view.hasVerticalScroller = true
        view.autohidesScrollers = true
        view.documentView = field
        return view
    }

    func updateNSView(_ view: InputScrollView, context: Context) {
        context.coordinator.input = self
        guard let field = view.documentView as? NSTextView else { return }
        field.isEditable = context.environment.isEnabled
        if field.string != text, !field.hasMarkedText() { field.string = text }
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    final class InputScrollView: NSScrollView {
        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            guard let window, let documentView else { return }
            Task { [weak self, weak window] in
                guard let self, let window, self.window === window else { return }
                window.makeFirstResponder(documentView)
            }
        }
    }

    final class Coordinator: NSObject, NSTextViewDelegate {
        var input: ParkNoteInput

        init(_ input: ParkNoteInput) {
            self.input = input
        }

        func textDidChange(_ notification: Notification) {
            guard let field = notification.object as? NSTextView else { return }
            input.text = field.string
        }

        func textView(_ textView: NSTextView, doCommandBy selector: Selector) -> Bool {
            if textView.hasMarkedText() { return selector == #selector(NSResponder.cancelOperation(_:)) }
            switch selector {
            case #selector(NSResponder.insertNewline(_:)):
                guard NSApp.currentEvent?.modifierFlags.contains(.option) != true else { return false }
                guard textView.isEditable else { return true }
                input.text = textView.string
                input.save()
                return true
            case #selector(NSResponder.cancelOperation(_:)):
                input.cancel()
                return true
            default:
                return false
            }
        }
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
///
/// It says itself what assistive technology reads. Combining its children
/// left the note out: a text that can be selected is a view of its own,
/// and only when the note was parked came through.
struct ResumeNoteText: View {
    let note: String
    let updatedAt: Date?
    var lineLimit: Int?

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            if note.isEmpty {
                empty.foregroundStyle(Color(.secondaryText))
            } else {
                Text(note)
                    .lineLimit(lineLimit)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let parked {
                parked
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(note.isEmpty ? empty : Text(note))
        .accessibilityValue(parked ?? Text(verbatim: ""))
        .accessibilityAddTraits(.isStaticText)
        .accessibilityIdentifier("context.note")
    }

    private var empty: Text { Text("No resume note yet.") }

    private var parked: Text? {
        guard let updatedAt, !note.isEmpty else { return nil }
        return Text("Parked \(updatedAt, format: .relative(presentation: .named))")
    }
}
