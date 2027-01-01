import AppKit
import SwiftUI
import TasklineKit

/// The main window's inspector (Option+Cmd+I): every field of the selected
/// task (docs/ux.md §3). A change shows at once and is queued at the
/// revision shown, and Edit > Undo makes it back. A change that would
/// replace one made elsewhere, because the core refused it or because the
/// field changed while the user typed, waits in a banner until the user
/// applies it again or discards it. The group is one more ``TaskEdit``
/// that queues, shows and undoes the same way (GroupField).
struct TaskInspector: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Group {
            if let task = model.selectedTask {
                // A new identity per task: the fields of the previous one save
                // what was typed in them as they go.
                TaskFields(task: task).id(task.id)
            } else {
                ContentUnavailableView {
                    Label {
                        Text("No Task Selected").foregroundStyle(.primary)
                    } icon: {
                        Image(systemName: "sidebar.right").foregroundStyle(Color(.secondaryText))
                    }
                } description: {
                    Text("Select a task to see and change it.").foregroundStyle(Color(.secondaryText))
                }
                .accessibilityIdentifier("inspector.empty")
            }
        }
    }
}

private struct TaskFields: View {
    let task: IPC.TaskSummary
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager

    var body: some View {
        Form {
            if !store.conflicts(of: task.id).isEmpty {
                Section { ConflictBanner(task: task) }
            }
            ResumeNoteSection(task: task)
            Section {
                EditableText("Title", value: task.title, field: .title) {
                    model.edit(task.id, .title($0), over: .title($1), undoManager: undoManager)
                }
                EditableText("Summary", value: task.excerpt ?? "", field: .excerpt, axis: .vertical) {
                    model.edit(task.id, .excerpt($0), over: .excerpt($1), undoManager: undoManager)
                }
            }
            Section {
                GroupField(task: task)
                if task.organizationAssignment != nil {
                    OrganizationField(task: task)
                }
                choice(
                    "Status",
                    PopUpChoice(
                        label: String(localized: "Status"), options: IPC.TaskStatus.allCases, title: \.title,
                        selection: status, identifier: "inspector.status"))
                choice(
                    "Urgency",
                    PopUpChoice(
                        label: String(localized: "Urgency"), options: IPC.Urgency.allCases, title: \.title,
                        selection: urgency, identifier: "inspector.urgency"))
                Toggle(isOn: pinned) {
                    Text("Pinned to Next").foregroundStyle(.primary)
                }
                .accessibilityIdentifier("inspector.pinned")
            }
            DeadlineEditor(task: task)
            if task.collectionGuide == true {
                CollectionGuideSection(task: task)
                GatherSection(task: task)
            }
            ReminderEditor(task: task)
            if store.canPlanReviews { ReviewSection(task: task) }
            Section("Details") {
                if let details = store.details(of: task.id) {
                    DetailsEditor(value: details) {
                        model.edit(task.id, .details($0), over: .details($1), undoManager: undoManager)
                    }
                } else {
                    ProgressView("Loading the details…")
                        .controlSize(.small)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            TaskReferencesSection(task: task)
            if store.canReviewTaskIdentity { TaskIdentitySection(task: task) }
        }
        .formStyle(.grouped)
        // While a completion or a cancel waits, the task is on its way out.
        .disabled(!store.canEdit(task.id))
        .onAppear { store.loadDetails(task.id) }
        .onDisappear { model.inspectorLeft(task.id) }
        .accessibilityIdentifier("inspector")
    }

    /// A row of the form with a pop-up button, which carries the label for
    /// VoiceOver itself.
    private func choice(_ label: LocalizedStringKey, _ popUp: some View) -> some View {
        LabeledContent {
            popUp.fixedSize()
        } label: {
            Text(label).accessibilityHidden(true)
        }
    }

    private var status: Binding<IPC.TaskStatus> {
        Binding(get: { task.status }, set: { model.setStatus($0, of: task.id, undoManager: undoManager) })
    }

    private var urgency: Binding<IPC.Urgency> {
        Binding(get: { task.urgency }, set: { model.edit(task.id, .urgency($0), undoManager: undoManager) })
    }

    private var pinned: Binding<Bool> {
        Binding(get: { task.pinned }, set: { model.edit(task.id, .pinned($0), undoManager: undoManager) })
    }
}

private struct CollectionGuideSection: View {
    private struct GuideKey: Equatable {
        let id: String
        let revision: Int64
        let running: Bool
        let preferences: Int
    }
    @State private var guide: IPC.Guide?
    let task: IPC.TaskSummary
    @Environment(TaskStore.self) private var store

    var body: some View {
        let references = store.references(of: task.id)
        Section("Information to Collect") {
            if let guide, guide.revision == task.revision {
                if guide.runID != nil { Text("Model Checklist").font(.caption).foregroundStyle(.secondary) }
                ForEach(guide.items, id: \.field) { field in
                    item(title(field.field), collected: field.collected)
                }
            } else {
                item("Source Link", collected: references?.links.contains { $0.kind != .taskReference })
                item("Assignee", collected: references?.contacts.contains { $0.role == .assignee })
                item("Deadline", collected: task.deadline.kind != .noDeadline)
            }
        }
        .accessibilityIdentifier("inspector.collectionGuide")
        .task(
            id: GuideKey(
                id: task.id, revision: task.revision, running: store.isGathering(task.id),
                preferences: store.assistanceVersion)
        ) {
            guide = nil
            let current = try? await store.collectionItems(for: task.id)
            if !Task.isCancelled { guide = current }
        }
    }

    private func title(_ field: String) -> LocalizedStringKey {
        switch field {
        case "thread": "Conversation Link"
        case "issue": "Issue Link"
        case "document": "Document Link"
        case "assignee": "Assignee"
        case "requester": "Requester"
        case "deadline": "Deadline"
        case "decision": "Decision Details"
        default: "Source Link"
        }
    }

    private func item(_ title: LocalizedStringKey, collected: Bool?) -> some View {
        LabeledContent(title) {
            if let collected {
                if collected {
                    Text("Collected")
                } else {
                    Text("To Collect")
                }
            } else {
                Text("Checking…")
            }
        }
    }
}

/// A text field that saves when the user presses Return or leaves it, and
/// says why when the core would refuse its text. Escape puts the saved text
/// back. A change made elsewhere shows unless the user typed over an older
/// value; saving that typing then goes to the banner instead of replacing
/// the other change.
private struct EditableText: View {
    let label: LocalizedStringKey
    let value: String
    let field: TaskField
    let axis: Axis
    /// Saves the text over the value the typing started from.
    let save: (_ text: String, _ base: String) -> EditResult
    @State private var draft: String
    /// The value the draft was typed over.
    @State private var base: String
    @State private var problem: FieldProblem?
    /// The draft was set from the value, not typed.
    @State private var replaced = false
    @FocusState private var focused: Bool
    @Environment(\.controlActiveState) private var windowState

    init(
        _ label: LocalizedStringKey, value: String, field: TaskField, axis: Axis = .horizontal,
        save: @escaping (_ text: String, _ base: String) -> EditResult
    ) {
        self.label = label
        self.value = value
        self.field = field
        self.axis = axis
        self.save = save
        _draft = State(initialValue: value)
        _base = State(initialValue: value)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            TextField(label, text: $draft, axis: axis)
                .lineLimit(axis == .vertical ? 1...4 : 1...1)
                .focused($focused)
                .onSubmit { commit(submitted: true) }
                .onExitCommand {
                    show(value)
                    base = value
                    problem = nil
                }
                .onChange(of: focused) { _, isFocused in
                    if !isFocused { commit() }
                }
                .onChange(of: value) { _, new in
                    if !focused || draft == base {
                        show(new)
                        base = new
                    }
                }
                .onChange(of: draft) {
                    if replaced {
                        replaced = false
                        TypingUndo.forget(in: windowState)
                    }
                }
                .onDisappear { commit() }
                .accessibilityIdentifier("inspector.\(field.rawValue)")
            if let problem {
                FieldProblemText(problem: problem, field: field)
            }
        }
    }

    private func commit(submitted: Bool = false) {
        guard draft != value else {
            problem = nil
            base = value
            return
        }
        switch save(draft, base) {
        case .invalid(let found):
            problem = found
        case .unchanged, .changedSince:
            // A change made elsewhere shows; the banner offers this one.
            problem = nil
            show(value)
            base = value
        case .queued:
            problem = nil
            base = draft
            if submitted { TypingUndo.forget(in: windowState) }
        case .unavailable, .needsChoice:
            // Only a deadline asks a question first.
            break
        }
    }

    /// Shows text in the field in place of the draft. With the focus, the
    /// typing it replaces is stale; onChange(of: draft) forgets it once the
    /// field shows the new text, which happens only for another text.
    private func show(_ text: String) {
        guard focused else {
            draft = text
            return
        }
        if draft == text {
            TypingUndo.forget(in: windowState)
        } else {
            replaced = true
            draft = text
        }
    }
}

/// The details: plain text over several lines, saved when the editor loses
/// the focus, over the text the typing started from.
private struct DetailsEditor: View {
    let value: String
    let save: (_ text: String, _ base: String) -> EditResult
    @State private var draft: String
    /// The value the draft was typed over.
    @State private var base: String
    @State private var problem: FieldProblem?
    @FocusState private var focused: Bool

    init(value: String, save: @escaping (_ text: String, _ base: String) -> EditResult) {
        self.value = value
        self.save = save
        _draft = State(initialValue: value)
        _base = State(initialValue: value)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            TextEditor(text: $draft)
                .font(.body)
                .frame(minHeight: 120)
                .scrollContentBackground(.hidden)
                .focused($focused)
                .onChange(of: focused) { _, isFocused in
                    if !isFocused { commit() }
                }
                .onChange(of: value) { _, new in
                    if !focused || draft == base {
                        draft = new
                        base = new
                    }
                }
                .onDisappear(perform: commit)
                .accessibilityLabel(Text("Details"))
                .accessibilityIdentifier("inspector.details")
            if let problem {
                FieldProblemText(problem: problem, field: .details)
            }
        }
    }

    private func commit() {
        guard draft != value else {
            problem = nil
            base = value
            return
        }
        switch save(draft, base) {
        case .invalid(let found):
            problem = found
        case .unchanged, .changedSince:
            problem = nil
            draft = value
            base = value
        case .queued:
            problem = nil
            base = draft
        case .unavailable, .needsChoice:
            // Only a deadline asks a question first.
            break
        }
    }
}

/// Why the core would refuse a field's value, in red under the field and
/// announced to VoiceOver.
struct FieldProblemText: View {
    let problem: FieldProblem
    let field: TaskField

    var body: some View {
        Text(Self.message(problem, field: field))
            .font(.caption)
            .foregroundStyle(Color(.alertText))
            .accessibilityIdentifier("inspector.problem")
            .onAppear { AccessibilityNotification.Announcement(Self.message(problem, field: field)).post() }
    }

    static func message(_ problem: FieldProblem, field: TaskField) -> String {
        switch problem {
        case .empty:
            String(localized: "A task needs a title.")
        case .tooLong(let count, let limit):
            String(localized: "That is too long: \(count) of \(limit) characters.")
        case .invalidCharacter where field == .title:
            String(localized: "A title cannot hold tabs, line breaks or other control characters.")
        case .invalidCharacter:
            String(localized: "The text has a control character that cannot be saved.")
        case .outOfRange:
            String(localized: "A deadline must be from 1900 to 9999.")
        case .unknownTimeZone:
            String(localized: "This Mac does not know that time zone. Choose another one.")
        case .missingTimeZone:
            String(localized: "A deadline needs a time zone. Choose one.")
        }
    }
}

/// The edits the core refused because the task changed elsewhere first.
private struct ConflictBanner: View {
    let task: IPC.TaskSummary
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Label("Your Changes Were Not Applied", systemImage: "exclamationmark.triangle")
                .font(.headline)
            Text(message)
                .fixedSize(horizontal: false, vertical: true)
            HStack {
                Button("Apply My Changes") { model.reapplyConflicts(of: task.id, undoManager: undoManager) }
                    .accessibilityIdentifier("inspector.reapply")
                Button("Discard") { store.discardConflicts(of: task.id) }
                    .accessibilityIdentifier("inspector.discard")
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("inspector.conflict")
        .onAppear {
            AccessibilityNotification.Announcement(String(localized: "Your Changes Were Not Applied") + ". " + message)
                .post()
        }
    }

    private var message: String {
        String(
            localized: """
                “\(task.title)” changed somewhere else. The fields show it as it is now. \
                Not applied: \(fields).
                """)
    }

    private var fields: String {
        store.conflicts(of: task.id).map(\.field.title).formatted(.list(type: .and))
    }
}

extension IPC.TaskStatus {
    var title: String {
        switch self {
        case .open: String(localized: "Open")
        case .inProgress: String(localized: "In Progress")
        case .waiting: String(localized: "Waiting")
        case .completed: String(localized: "Completed")
        case .canceled: String(localized: "Canceled")
        }
    }
}

extension IPC.Urgency {
    var title: String {
        switch self {
        case .low: String(localized: "Low")
        case .normal: String(localized: "Normal")
        case .high: String(localized: "High")
        case .urgent: String(localized: "Urgent")
        }
    }
}

extension TaskField {
    /// The field's name inside a sentence.
    var title: String {
        switch self {
        case .title: String(localized: "the title")
        case .excerpt: String(localized: "the summary")
        case .details: String(localized: "the details")
        case .urgency: String(localized: "the urgency")
        case .pinned: String(localized: "pinning")
        case .status: String(localized: "the status")
        case .deadline: String(localized: "the deadline")
        case .group: String(localized: "the group")
        case .organization: String(localized: "the organization")
        case .archived: String(localized: "archiving")
        case .deleted: String(localized: "deleting")
        }
    }
}
