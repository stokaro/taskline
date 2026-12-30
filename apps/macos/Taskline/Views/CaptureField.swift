import SwiftUI
import TasklineKit

/// The capture field of a surface. It accepts typing at once, keeps its
/// text as a persisted draft and saves it on Return; nothing on this path
/// waits for the core (docs/ux.md §1, "Capture never waits").
struct CaptureField: View {
    let surface: TaskStore.Surface
    /// The group a new task goes into; nil is Inbox.
    var group: String?
    /// A change moves the focus here.
    var focusRequest = 0
    /// Reports whether the main window's field has the focus.
    var onFocusChange: (Bool) -> Void = { _ in }
    /// Called immediately after the synchronous draft edit returns.
    var onDraftEdit: () -> Void = {}
    /// Called with the new task's ID once a capture is queued.
    var onCapture: (String) -> Void = { _ in }

    @Environment(TaskStore.self) private var store
    @FocusState private var focused: Bool
    @Environment(\.controlActiveState) private var windowState
    @State private var text = ""
    /// The text was set by a save or by the store, not typed.
    @State private var replaced = false

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            field
                // Without a store nothing typed could be kept; the status says why.
                .disabled(!store.canCapture)
                .onChange(of: text) {
                    if replaced {
                        replaced = false
                        if focused { TypingUndo.forget(in: windowState) }
                    }
                }
                // The store gives a refused capture's text back to its field.
                .onChange(of: store.draft(surface)) { _, draft in
                    if draft != text {
                        replaced = true
                        text = draft
                    }
                }
                // VoiceOver says why Return or a drop did nothing.
                .onChange(of: store.captureProblem(surface)) { _, problem in
                    if let problem { AccessibilityNotification.Announcement(Self.message(problem)).post() }
                }
                .onAppear { text = store.draft(surface) }

            feedback
                .font(.caption)
                .frame(minHeight: 14, alignment: .leading)
        }
    }

    // Persist the edit in the field's callback. A SwiftUI update can arrive
    // after Return, after a multiline paste or after the panel has closed.
    private var input: Binding<String> {
        Binding(
            get: { text },
            set: { value in
                text = value
                store.setDraft(value, for: surface)
                onDraftEdit()
            })
    }

    /// The panel's field is an AppKit one, so the panel's field editor
    /// edits it: a drop reaches the panel's drop target, and a paste puts
    /// only its first line into the title (CaptureFieldEditor).
    @ViewBuilder private var field: some View {
        let id = "capture.\(surface.rawValue)"
        if surface == .panel {
            CaptureTextField(
                text: input, placeholder: prompt, label: String(localized: "New Task"), identifier: id,
                focusRequest: focusRequest, onSubmit: submit,
                onPasteRest: { store.addToDraftDetails($0, for: surface) })
        } else {
            TextField(text: input, prompt: Text(prompt)) {
                Text("New Task")
            }
            // The label above shows only in a form; VoiceOver reads this one.
            .accessibilityLabel(Text("New Task"))
            .textFieldStyle(.roundedBorder)
            .controlSize(.large)
            .focused($focused)
            .onSubmit(submit)
            .onChange(of: focusRequest) { focused = true }
            .onChange(of: focused) { _, isFocused in onFocusChange(isFocused) }
            .onAppear { focused = true }
            .accessibilityIdentifier(id)
        }
    }

    private var prompt: String {
        store.canCapture
            ? String(localized: "Type a task and press Return")
            : String(localized: "Taskline cannot save tasks right now")
    }

    @ViewBuilder private var feedback: some View {
        if let problem = store.captureProblem(surface) {
            Text(Self.message(problem))
                .foregroundStyle(Color(.alertText))
                .accessibilityIdentifier("capture.problem")
        } else if let shown = store.captureFeedback(surface) {
            switch shown {
            case .saving(let title):
                Text("Saving “\(title)”…")
            case .saved(let title):
                Text("Saved “\(title)”.")
                    .accessibilityIdentifier("capture.saved")
            }
        } else {
            Text(verbatim: " ").accessibilityHidden(true)
        }
    }

    /// What the field says about a problem.
    static func message(_ problem: TaskStore.CaptureProblem) -> String {
        switch problem {
        case .empty:
            String(localized: "Type a title, then press Return.")
        case .needsTitle:
            String(localized: "Type a title for the task. The dropped text goes into its details.")
        case .tooLong(let count):
            String(localized: "The title is too long: \(count) of \(TitleCheck.maxLength) characters.")
        case .invalidCharacter:
            String(localized: "The title has a character that cannot be saved, such as a tab.")
        case .detailsTooLong(let count):
            String(localized: "The details are too long to save: \(count) of \(BodyCheck.detailsLimit) characters.")
        case .refused(.tooLong(let count)):
            String(localized: "That is too long for the details: \(count) of \(BodyCheck.detailsLimit) characters.")
        case .refused(.file):
            String(localized: "Files are not added to tasks. Drop text or a web link instead.")
        case .refused:
            String(localized: "Only web and email links can be added.")
        }
    }

    /// Saves the draft; a title the core would refuse stays, and the store
    /// keeps the problem the field shows.
    private func submit() {
        let timing = surface == .panel ? InteractionTrace.start(.capture) : nil
        if case .queued(let id) = store.capture(from: surface, into: group) {
            timing?.wait(for: id)
            replaced = true
            text = ""
            focused = true
            onCapture(id)
        }
    }
}
