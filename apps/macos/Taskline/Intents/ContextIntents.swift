import AppIntents
import TasklineKit

/// Park Context, for Shortcuts, Spotlight and Siri (docs/ux.md §10): the
/// command of Context > Park. It saves the resume note of a task or a
/// group, the current context when none is named, at the revision it read
/// just before, and changes nothing else of it. A note that changed in
/// between is not replaced.
struct ParkContextIntent: AppIntent {
    static let title: LocalizedStringResource = "Park Context"
    static var description: IntentDescription {
        IntentDescription("Saves where you stopped on a task or a group in Taskline, and the next step.")
    }

    @Parameter(title: "Context")
    var context: ContextEntity?

    @Parameter(title: "Resume Note", requestValueDialog: "Where did you stop, and what is the next step?")
    var note: String

    @Dependency private var store: TaskStore

    static var parameterSummary: some ParameterSummary {
        Summary("Park \(\.$context) with \(\.$note)")
    }

    init() {}

    init(context: ContextEntity? = nil, note: String) {
        self.context = context
        self.note = note
    }

    @MainActor
    func perform() async throws -> some IntentResult & ProvidesDialog {
        let title = try await park(in: store)
        return .result(dialog: "Parked “\(title)”")
    }

    /// Saves the note in store and returns the title of what it parked;
    /// perform() passes the app's store, a test its own.
    @MainActor
    func park(in store: TaskStore, timeout: Duration = .seconds(10)) async throws -> String {
        guard await store.waitUntilLoaded(timeout: timeout) else { throw ContextIntentError.unavailable }
        let ref: ContextRef
        if let named = context?.ref {
            ref = named
        } else {
            switch await store.readCurrentContext() {
            case .success(let current?): ref = current.ref
            case .success(nil): throw ContextIntentError.noCurrentContext
            case .failure(let failure): throw ContextIntentError(failure)
            }
        }
        let card: IPC.ContextCard
        switch await store.card(for: ref) {
        case .success(let found): card = found
        case .failure(let failure): throw ContextIntentError(failure)
        }
        switch await store.park(ref, note: note, expectedRevision: card.revision) {
        case .saved: return card.displayTitle
        case .conflict: throw ContextIntentError.changedElsewhere
        case .invalid(.tooLong): throw ContextIntentError.noteTooLong
        case .invalid: throw ContextIntentError.invalidCharacter
        case .failed(let failure): throw ContextIntentError(failure)
        }
    }
}

/// Resume Context: the command of Context > Resume. It makes a task or a
/// group the current context and changes nothing in it.
struct ResumeContextIntent: AppIntent {
    static let title: LocalizedStringResource = "Resume Context"
    static var description: IntentDescription {
        IntentDescription("Makes a task or a group the current context in Taskline.")
    }

    @Parameter(title: "Context")
    var context: ContextEntity

    @Dependency private var store: TaskStore

    static var parameterSummary: some ParameterSummary {
        Summary("Resume \(\.$context)")
    }

    init() {}

    init(context: ContextEntity) {
        self.context = context
    }

    @MainActor
    func perform() async throws -> some IntentResult & ProvidesDialog {
        try await resume(in: store)
        return .result(dialog: "Resumed “\(context.title)”")
    }

    @MainActor
    func resume(in store: TaskStore, timeout: Duration = .seconds(10)) async throws {
        guard await store.waitUntilLoaded(timeout: timeout) else { throw ContextIntentError.unavailable }
        guard let ref = context.ref else { throw ContextIntentError.notFound }
        if let failure = await store.resume(ref) { throw ContextIntentError(failure) }
    }
}

/// A task or a group as Shortcuts shows and picks it.
struct ContextEntity: AppEntity {
    static var typeDisplayRepresentation: TypeDisplayRepresentation { "Context" }
    static var defaultQuery: ContextEntityQuery { ContextEntityQuery() }

    /// The kind and the identifier: "task:…" or "group:…".
    let id: String
    let title: String

    init(ref: ContextRef, title: String) {
        id = "\(ref.kind.rawValue):\(ref.id)"
        self.title = title
    }

    var ref: ContextRef? { Self.ref(id) }

    /// The target an identifier names, or nil for one this version did not
    /// write.
    static func ref(_ id: String) -> ContextRef? {
        let parts = id.split(separator: ":", maxSplits: 1).map(String.init)
        guard parts.count == 2, let kind = IPC.ContextKind(rawValue: parts[0]) else { return nil }
        return ContextRef(kind: kind, id: parts[1])
    }

    var displayRepresentation: DisplayRepresentation {
        DisplayRepresentation(title: "\(title)")
    }
}

/// The contexts an intent can pick, as Open Quickly lists them: by
/// identifier, by words, or the recent ones and the groups first.
struct ContextEntityQuery: EntityStringQuery {
    @Dependency private var store: TaskStore

    @MainActor
    func entities(for identifiers: [ContextEntity.ID]) async throws -> [ContextEntity] {
        _ = await store.waitUntilLoaded()
        return identifiers.compactMap { id in
            guard let ref = ContextEntity.ref(id) else { return nil }
            let title =
                switch ref.kind {
                case .task: store.task(ref.id)?.title
                case .group: store.group(ref.id)?.name
                }
            let recent = store.recentContexts.first { $0.ref == ref }?.title
            return (title ?? recent).map { ContextEntity(ref: ref, title: $0) }
        }
    }

    @MainActor
    func entities(matching string: String) async throws -> [ContextEntity] {
        await candidates(string)
    }

    @MainActor
    func suggestedEntities() async throws -> [ContextEntity] {
        await candidates("")
    }

    @MainActor
    private func candidates(_ query: String) async -> [ContextEntity] {
        _ = await store.waitUntilLoaded()
        await store.refreshContextLists()
        let items = OpenQuickly.items(query: query, in: store.openQuicklySources(commands: []))
        return items.compactMap { item in
            guard case .context(let entry) = item else { return nil }
            return ContextEntity(ref: entry.ref, title: entry.title)
        }
    }
}

/// Why a context intent did nothing.
enum ContextIntentError: Error, Equatable, CustomLocalizedStringResourceConvertible {
    case noCurrentContext, notFound, changedElsewhere, noteTooLong, invalidCharacter, unavailable
    case refused(String)

    init(_ failure: ContextFailure) {
        switch failure {
        case .unavailable: self = .unavailable
        case .gone: self = .notFound
        case .refused(let reason): self = .refused(reason)
        }
    }

    var localizedStringResource: LocalizedStringResource {
        switch self {
        case .noCurrentContext: "Nothing is the current context. Resume a task or a group first."
        case .notFound: "That task or group is not in Taskline."
        case .changedElsewhere: "The note changed somewhere else meanwhile. Run the shortcut again to replace it."
        case .noteTooLong: "The note is longer than 1,000 characters."
        case .invalidCharacter: "The note holds a control character that cannot be saved."
        case .unavailable: "Taskline cannot reach its store right now."
        case .refused(let reason): "Taskline refused the change: \(reason)"
        }
    }
}
