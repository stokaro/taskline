import AppIntents
import TasklineKit

/// Capture Task, for Shortcuts, Spotlight and Siri (docs/ux.md §10). It adds
/// the task through the store's outbox, with an idempotency key of its own,
/// so the task is created exactly once even when the core is away.
struct CaptureTaskIntent: AppIntent {
    static let title: LocalizedStringResource = "Capture Task"
    static var description: IntentDescription { IntentDescription("Adds a task to Taskline.") }

    @Parameter(title: "Title", requestValueDialog: "What is the task?")
    var title: String

    @Parameter(title: "Details", default: "")
    var details: String

    @Dependency private var store: TaskStore

    static var parameterSummary: some ParameterSummary {
        Summary("Capture \(\.$title)") {
            \.$details
        }
    }

    init() {}

    init(title: String, details: String = "") {
        self.title = title
        self.details = details
    }

    @MainActor
    func perform() async throws -> some IntentResult & ReturnsValue<TaskEntity> & ProvidesDialog {
        let entity = try capture(in: store)
        return .result(value: entity, dialog: "Captured “\(entity.title)”")
    }

    /// Queues the task in store and returns it with the title as saved,
    /// trimmed; perform() passes the app's store, a test its own.
    @MainActor
    func capture(in store: TaskStore) throws -> TaskEntity {
        switch store.add(title: title, details: details, origin: TaskStore.intentOrigin) {
        case .queued(let id):
            guard case .valid(let saved) = TitleCheck(title) else { throw TaskIntentError.emptyTitle }
            return TaskEntity(id: id, title: saved)
        case .empty:
            throw TaskIntentError.emptyTitle
        case .tooLong:
            throw TaskIntentError.titleTooLong
        case .invalidCharacter:
            throw TaskIntentError.invalidCharacter
        case .detailsTooLong:
            throw TaskIntentError.detailsTooLong
        case .unavailable:
            throw TaskIntentError.unavailable
        }
    }
}

/// Complete Task: completes an open task at the revision the app has, as
/// the row's button does.
struct CompleteTaskIntent: AppIntent {
    static let title: LocalizedStringResource = "Complete Task"
    static var description: IntentDescription { IntentDescription("Completes a task in Taskline.") }

    @Parameter(title: "Task")
    var task: TaskEntity

    @Dependency private var store: TaskStore

    static var parameterSummary: some ParameterSummary {
        Summary("Complete \(\.$task)")
    }

    init() {}

    init(task: TaskEntity) {
        self.task = task
    }

    @MainActor
    func perform() async throws -> some IntentResult & ProvidesDialog {
        try await complete(in: store)
        return .result(dialog: "Completed “\(task.title)”")
    }

    /// Queues the completion in store once its first list arrived, within
    /// timeout: an intent can launch the app. A task that is not open, or
    /// is being saved or completed, is not found.
    @MainActor
    func complete(in store: TaskStore, timeout: Duration = .seconds(10)) async throws {
        guard await store.waitUntilLoaded(timeout: timeout) else { throw TaskIntentError.unavailable }
        // A completed task can linger in the list for a moment; only a saved
        // open one is completed.
        guard store.rows(.all).contains(where: { $0.id == task.id && $0.state == .saved }), store.complete(task.id)
        else { throw TaskIntentError.notFound }
    }
}

/// A task as Shortcuts shows and picks it.
struct TaskEntity: AppEntity {
    static var typeDisplayRepresentation: TypeDisplayRepresentation { "Task" }
    static var defaultQuery: TaskEntityQuery { TaskEntityQuery() }

    let id: String
    let title: String

    var displayRepresentation: DisplayRepresentation {
        DisplayRepresentation(title: "\(title)")
    }
}

/// The open tasks an intent can pick: by identifier, by words of the title
/// or summary as the main window's search matches them, or Next first.
struct TaskEntityQuery: EntityStringQuery {
    @Dependency private var store: TaskStore

    @MainActor
    func entities(for identifiers: [TaskEntity.ID]) async throws -> [TaskEntity] {
        _ = await store.waitUntilLoaded()
        return identifiers.compactMap { id in store.task(id).map { TaskEntity(id: id, title: $0.title) } }
    }

    @MainActor
    func entities(matching string: String) async throws -> [TaskEntity] {
        _ = await store.waitUntilLoaded()
        return store.intentCandidates(matching: string).map { TaskEntity(id: $0.id, title: $0.title) }
    }

    @MainActor
    func suggestedEntities() async throws -> [TaskEntity] {
        _ = await store.waitUntilLoaded()
        return store.intentCandidates().map { TaskEntity(id: $0.id, title: $0.title) }
    }
}

/// Why an intent did nothing, in the words the capture field uses.
enum TaskIntentError: Error, CustomLocalizedStringResourceConvertible {
    case emptyTitle, titleTooLong, invalidCharacter, detailsTooLong, unavailable, notFound

    var localizedStringResource: LocalizedStringResource {
        switch self {
        case .emptyTitle: "The task needs a title."
        case .titleTooLong: "The title is longer than 200 characters."
        case .invalidCharacter: "The title holds a tab or another control character."
        case .detailsTooLong: "The details are longer than Taskline keeps."
        case .unavailable: "Taskline cannot reach its store right now."
        case .notFound: "That task is not open in Taskline."
        }
    }
}
