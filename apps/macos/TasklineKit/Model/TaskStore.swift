import Foundation
import Observation

/// The app's model of the tasks: what the menu and the window show, and the
/// one path by which they change tasks. It keeps the last loaded list while
/// the core is unavailable and marks it stale instead of showing an empty
/// list (ADR 0001, "Failure behavior"). Every change goes through a
/// persisted outbox and keeps its idempotency key until the core
/// acknowledges it (docs/ux.md §3, "Drafts").
@MainActor
@Observable
public final class TaskStore {
    /// A place where the user captures and sees tasks.
    public enum Surface: String, CaseIterable, Hashable, Sendable {
        case menu, window, welcome
        /// The quick capture panel.
        case panel
        /// Open Quickly.
        case switcher
    }

    public enum Connection: Equatable, Sendable {
        case connecting
        case connected
        /// No session. failure is nil while the store tries again on its own
        /// after a lost connection.
        case unavailable(LaunchFailure?, since: Date)
    }

    /// A row of a list.
    public struct Row: Identifiable, Hashable, Sendable {
        public enum State: Hashable, Sendable {
            /// The core has the task.
            case saved
            /// Captured; the core has not acknowledged it yet.
            case saving
            /// Completion queued; the core has not acknowledged it yet.
            case completing
            /// Completed a moment ago; the row leaves the list shortly.
            case completed
        }

        public var id: String
        public var title: String
        public var pinned: Bool
        public var urgency: IPC.Urgency
        public var state: State
        public var deadline: IPC.Deadline
        /// When the task becomes overdue, as the core derived it.
        public var overdueAt: Date?

        public init(
            id: String, title: String, pinned: Bool, urgency: IPC.Urgency, state: State,
            deadline: IPC.Deadline = .unset, overdueAt: Date? = nil
        ) {
            self.id = id
            self.title = title
            self.pinned = pinned
            self.urgency = urgency
            self.state = state
            self.deadline = deadline
            self.overdueAt = overdueAt
        }

        /// Whether the deadline has passed at now. A completed row is not
        /// overdue.
        public func isOverdue(at now: Date) -> Bool {
            guard state == .saved || state == .saving, let overdueAt else { return false }
            return overdueAt <= now
        }
    }

    /// Something the user should know about a change they made.
    public struct Notice: Identifiable, Equatable, Sendable {
        public enum Kind: Equatable, Sendable {
            /// The core refused a captured title; the text went back to the
            /// field it came from, after any text typed there since.
            case captureRefused(title: String)
            /// The task changed elsewhere since it was shown, so the change
            /// was not applied; the row now shows the current state.
            case changedElsewhere(title: String)
            /// An Undo was not made, because the task changed elsewhere
            /// since the change it would undo.
            case cannotUndo(title: String)
            /// The task no longer exists.
            case gone(title: String)
            /// The core refused the change for a reason it describes.
            case refused(title: String, message: String)
            /// The core found that a clock change repeats or skips the time
            /// of the deadline, so it was not saved; the inspector asks
            /// which time to use.
            case deadlineNeedsChoice(title: String)
            /// The saved drafts and queued changes could not be read; the
            /// file was kept under the name file, next to where it was.
            case stateUnreadable(file: String)
            /// Some queued changes were written by another version and could
            /// not be read; a copy of the file was kept as file.
            case changesUnreadable(file: String)
            /// Drafts and queued changes could not be saved; they stay in
            /// memory while the app runs.
            case saveFailed(reason: String)
        }

        public let id: UUID
        public var kind: Kind
    }

    public enum CaptureOutcome: Equatable, Sendable {
        case queued(taskID: String)
        case empty
        case tooLong(count: Int)
        /// The title holds a character the core refuses, such as a tab.
        case invalidCharacter
        /// The details are past the core's limit, as they can be after a
        /// refused capture's details went back to a draft that had some.
        case detailsTooLong(count: Int)
        /// Nothing can be saved; the status says why.
        case unavailable
    }

    /// Why the last Return, Cmd+Return or drop on a surface did nothing.
    public enum CaptureProblem: Equatable, Sendable {
        /// Nothing to save.
        case empty
        /// Details without a title: a task needs a title.
        case needsTitle
        case tooLong(count: Int)
        case invalidCharacter
        /// Details past the core's limit (CaptureOutcome.detailsTooLong).
        case detailsTooLong(count: Int)
        /// Dropped or pasted content that was refused.
        case refused(DropOutcome)
    }

    /// What a capture field shows after Return: the brief confirmation of
    /// docs/ux.md §3.
    public enum CaptureFeedback: Equatable, Sendable {
        case saving(title: String)
        case saved(title: String)
    }

    /// Called once when the open panel's submitted draft is acknowledged.
    @ObservationIgnored public var onPanelCaptureSaved: (@MainActor (PanelCaptureReceipt) -> Void)?
    /// Timing hook at the core response, before local projection and notices.
    @ObservationIgnored public var onCaptureAcknowledged: (@MainActor (String) -> Void)?

    public internal(set) var replicaStatus: IPC.ReplicaStatus?
    public internal(set) var connection: Connection = .connecting
    /// Whether a list was loaded since the app started.
    public internal(set) var hasLoaded = false
    /// When the list last matched the core.
    public internal(set) var lastSynced: Date?
    public internal(set) var notices: [Notice] = [] {
        didSet {
            for notice in notices where !oldValue.contains(where: { $0.id == notice.id }) {
                onNotice?(notice)
            }
        }
    }
    /// Called with each new notice, for VoiceOver to say it.
    @ObservationIgnored public var onNotice: (@MainActor (Notice) -> Void)?

    /// Whether the list shown may be out of date.
    public var isStale: Bool { hasLoaded && connection != .connected }
    public var isIncompatible: Bool {
        if case .unavailable(.incompatible?, _) = connection { return true }
        return false
    }
    /// Changes not acknowledged by the core yet.
    public var pendingCount: Int { state.outbox.count }
    /// Whether a capture can be saved. It cannot when the app found no
    /// place for its store, so it would neither reach a core nor survive a
    /// restart.
    public internal(set) var canCapture: Bool

    let provider: any CoreProviding
    let stateStore: AppStateStore?
    let now: @Sendable () -> Date
    var state: AppState
    @ObservationIgnored var sharedReceipt: PanelCaptureReceipt?
    var gathering: [String: Task<Void, Never>] = [:]
    var attemptedGather: Set<String> = []
    var recentAssistance: [String: IPC.AssistResult] = [:]
    public internal(set) var assistanceVersion = 0
    var tasks: [String: IPC.TaskSummary] = [:]
    /// Every group the core has, archived ones included, as last loaded
    /// (TaskStore+Groups.swift).
    var groups: [IPC.Group] = []
    /// The last revision seen of every task, working or not.
    var revisions: [String: Int64] = [:]
    var recentlyCompleted: [String: IPC.TaskSummary] = [:]
    /// The status of a task before the app completed or canceled it, which
    /// Undo restores (docs/ux.md §1).
    var statusBeforeEnd: [String: IPC.TaskStatus] = [:]
    /// Tasks canceled during this run, as last seen, to show again at once
    /// when the cancel is undone.
    var canceledForUndo: [String: IPC.TaskSummary] = [:]
    /// Tasks archived or moved to Recently Deleted during this run, as last
    /// seen, to show again at once when that is undone.
    var shelvedForUndo: [String: IPC.TaskSummary] = [:]
    /// The details of tasks a surface shows, as last read with the user's
    /// unsent edit; the list does not carry them.
    var detailsCache: [String: String] = [:]
    /// The revision of each task its cached details were read at. The list
    /// carries no details, so after a resync a task shows its new revision
    /// next to the details read before, until the next sync reads them
    /// again after its flush. A details edit is queued at this revision,
    /// not at the task's, so when the task changed since the core refuses
    /// it as a conflict rather than let it replace details changed
    /// elsewhere that the person never saw. The cost falls on a resync that
    /// moved the revision without changing the details, say after a title
    /// change elsewhere: an edit made before the details are read again is
    /// refused once, the person sees "changed elsewhere", and Apply My
    /// Changes sends it again at the revision the refusal returned. The
    /// app's own changes never cause this: the flush moves an edit past the
    /// revisions they left.
    var detailsRead: [String: Int64] = [:]
    /// Tasks whose details a surface waits for.
    var detailsWanted: Set<String> = []
    /// The caller's reminders of the tasks whose details are kept, as last
    /// read with them (TaskStore+Reminders.swift).
    var remindersCache: [String: [IPC.Reminder]] = [:]
    /// The caller's open alerts as the core last listed them: nil before
    /// the first listing, and with a core that has no alerts.list.
    public internal(set) var alerts: IPC.ListAlertsResult?
    /// Whether the alert listing must be read again.
    var alertsStale = true
    /// Called after each alert listing, for the notification adapter.
    @ObservationIgnored public var onAlerts: (@MainActor () -> Void)?
    /// Edits the core refused because the task changed elsewhere, latest
    /// per field.
    var conflictedEdits: [String: [TaskEdit]] = [:]
    /// The deadline question each task waits on, until the person answers
    /// it or leaves the deadline as it is.
    var deadlineQuestions: [String: DeadlineQuestion] = [:]
    /// Tasks completed during this run, as last seen, to show again at once
    /// when the completion is undone.
    var completedForUndo: [String: IPC.TaskSummary] = [:]
    /// The app's own acknowledged changes of each task since anyone else
    /// last changed it.
    var ownAdvance: [String: OwnChain] = [:]
    /// The title of a task that left the list while the app had changes of
    /// it, to say why their Undo does nothing.
    var departed: [String: Departure] = [:]
    var feedback: [Surface: (taskID: String, value: CaptureFeedback)] = [:]
    var problems: [Surface: CaptureProblem] = [:]
    /// The position of the change feed the store applied.
    var feed: FeedPosition?
    var session: (any CoreCalling)?
    var visible: Set<Surface> = []
    let wake = WakeSignal()
    var loop: Task<Void, Never>?
    var exitWatcher: Task<Void, Never>?
    var backoff: Duration = .milliseconds(500)
    @ObservationIgnored private var draftBase: UUID?
    /// Whether the last save failed; the notice is shown once per failure.
    var saveFailed = false
    /// The folded title and summary of each task searched, at the revision
    /// they were folded at (TaskSearch). A cache that a view fills while it
    /// draws, so it is not observed.
    @ObservationIgnored var searchTexts: [String: (revision: Int64, text: String)] = [:]
    /// The rows a search goes through, until a change of them, and the count
    /// of those changes (TaskStore+Search.swift).
    @ObservationIgnored var keptSearchedRows: [SearchedRow]?
    var searchedRowsChanges = 0
    /// The time Next is computed for (Attention.swift); a test sets its own.
    @ObservationIgnored public var attentionClock: @Sendable () -> Date = { DisplayClock.now }
    /// Counts the instants at which a deadline put a task into Next, so the
    /// lists that read it are drawn again then (TaskStore+Attention.swift).
    var attentionTick = 0
    @ObservationIgnored var attentionWake: (at: Date, task: Task<Void, Never>)?
    /// The core's matches of the search shown (TaskStore+CoreSearch.swift).
    /// One slot for each surface that searches, the window and the menu.
    var coreMatches: [Surface: CoreMatches] = [:]
    @ObservationIgnored var coreSearchTasks: [Surface: Task<Void, Never>] = [:]
    /// The contacts, links and origins of the tasks read with tasks.get
    /// (TaskReferences.swift).
    var references: [String: TaskReferences] = [:]
    /// The workspace's organizations, by name, as last loaded
    /// (TaskStore+Organizations.swift).
    var organizations: [IPC.Organization] = []
    /// The contacts of the workspace, by name (contacts.list).
    var contacts: [IPC.ContactSummary] = []
    /// The tasks of each shelf as last loaded (TaskStore+Shelf.swift).
    var shelves: [Shelf: [IPC.TaskSummary]] = [:]
    @ObservationIgnored var shelfLoad: Task<Void, Never>?
    /// The search the core was last asked for; nil without one.
    @ObservationIgnored var coreSearchQueries: [Surface: String] = [:]
    /// The current context, resume notes, recent contexts and groups
    /// (TaskStore+Context.swift).
    var context = ContextState()

    /// How often a visible list asks the core for changes.
    public var pollInterval: Duration = .seconds(2)
    /// Whether the store lists the caller's open alerts and keeps the
    /// listing current, also while no surface is visible: a reminder made
    /// through the command line must reach the system while the app sits in
    /// the menu bar. The app turns it on for the notification adapter;
    /// without it the store stays idle in the background.
    public var followsAlerts = false
    /// How often the store then asks the core for changes while no surface
    /// is visible.
    public var hiddenPollInterval: Duration = .seconds(60)
    /// How long a completed row stays, with its inline Undo, before it
    /// leaves the list.
    public var completedLinger: Duration = .seconds(5)

    /// The environment variable that sets completedLinger, in seconds.
    public static let completedLingerVariable = "TASKLINE_COMPLETED_LINGER"

    /// The completedLinger that environment asks for in the app with the
    /// identifier bundleID. Only a test build takes it, one whose
    /// identifier is neither the release app's nor the Debug build's: the
    /// accessibility audit of the UI tests looks at a completed row, which
    /// would leave the list before the audit ends.
    public static func completedLinger(environment: [String: String], bundleID: String?) -> Duration? {
        guard let bundleID, bundleID != CorePaths.releaseBundleID, bundleID != CorePaths.developmentBundleID,
            let seconds = environment[completedLingerVariable].flatMap({ Int($0) }), seconds > 0
        else { return nil }
        return .seconds(seconds)
    }

    public init(
        provider: any CoreProviding, stateStore: AppStateStore?, canCapture: Bool = true,
        now: @escaping @Sendable () -> Date = Date.init
    ) {
        self.provider = provider
        self.stateStore = stateStore
        self.canCapture = canCapture
        self.now = now
        let loaded = stateStore?.recover(now: now())
        state = loaded?.state ?? AppState()
        if let kept = loaded?.keptAside {
            let file = kept.lastPathComponent
            let kind: Notice.Kind =
                loaded?.partial == true ? .changesUnreadable(file: file) : .stateUnreadable(file: file)
            notices.append(Notice(id: UUID(), kind: kind))
        }
    }

    // MARK: Lifecycle

    /// Connects, sends what an earlier run left queued, and keeps the list
    /// in sync while a surface is visible.
    public func start() {
        guard loop == nil else { return }
        loop = Task { [weak self] in await self?.run() }
        let exits = provider.exits
        exitWatcher = Task { [weak self] in
            for await _ in exits {
                self?.connectionLost()
            }
        }
    }

    /// Sends what is queued, briefly, and stops the core the app owns. What
    /// is still queued stays on disk for the next run.
    public func prepareForQuit() async {
        for job in gathering.values { job.cancel() }
        // Stop the loop before flushing so no entry is sent twice.
        if let loop {
            loop.cancel()
            _ = try? await withTimeout(.seconds(2)) { await loop.value }
        }
        loop = nil
        if let session, !session.isBroken, !state.outbox.isEmpty {
            _ = try? await withTimeout(.seconds(2)) { try await self.flush(session) }
        }
        exitWatcher?.cancel()
        persist()
        session?.close()
        session = nil
        await provider.stopOwnedCore()
    }

    /// Tells the store whether a surface is on screen. While one is, the
    /// store follows the change feed; otherwise it stays idle.
    public func setVisible(_ surface: Surface, _ isVisible: Bool) {
        let changed = isVisible ? visible.insert(surface).inserted : visible.remove(surface) != nil
        if changed, isVisible { poke() }
    }

    /// Tries to connect again now, also after a failure that waits for the
    /// user, and allows the helper another start.
    public func reconnect() {
        backoff = .milliseconds(500)
        if case .unavailable(_?, let since) = connection {
            connection = .unavailable(nil, since: since)
        }
        Task {
            await provider.allowRestart()
            poke()
        }
    }

    /// Replaces the incompatible core so the app's own helper can serve.
    /// The provider checks again which core serves the store: the one this
    /// store met may be gone by now.
    public func replaceIncompatibleCore() {
        guard case .unavailable(.incompatible?, let since) = connection else { return }
        connection = .unavailable(nil, since: since)
        Task {
            await provider.replaceIncompatibleCore()
            reconnect()
        }
    }

    public var welcomeShown: Bool {
        get { state.welcomeShown }
        set {
            state.welcomeShown = newValue
            persist()
        }
    }

    // MARK: Lists

    /// The task with id as last loaded.
    public func task(_ id: String) -> IPC.TaskSummary? { tasks[id] }

    /// The title of a task as last seen, also after it left the lists.
    public func title(of id: String) -> String? {
        tasks[id]?.title ?? recentlyCompleted[id]?.title ?? completedForUndo[id]?.title
    }

    /// The task as it shows while it is reopened: in status, or open.
    static func asWorking(_ task: IPC.TaskSummary, status: IPC.TaskStatus?) -> IPC.TaskSummary {
        var copy = task
        copy.status = status ?? .open
        copy.completedAt = nil
        return copy
    }

    // MARK: Drafts and capture

    public func draft(_ surface: Surface) -> String { state.drafts[surface.rawValue]?.text ?? "" }

    /// The details the draft of surface will create its task with.
    public func draftDetails(_ surface: Surface) -> String { state.drafts[surface.rawValue]?.details ?? "" }

    /// A short description of those details for VoiceOver.
    public func draftDetailsSummary(_ surface: Surface) -> String {
        state.drafts[surface.rawValue]?.detailsSummary ?? ""
    }

    /// The idempotency key the draft of surface will create its task with.
    public func draftKey(_ surface: Surface) -> String? { state.drafts[surface.rawValue]?.key }

    /// Starts a capture on surface, as opening the panel does: an empty
    /// draft gets a new idempotency key, and one with text keeps the key it
    /// has, so a draft that survived a crash or a close is still sent once
    /// (docs/ux.md §3, "Drafts"). The key is stored with the first change.
    public func openDraft(_ surface: Surface) {
        guard state.drafts[surface.rawValue]?.isEmpty ?? true else { return }
        state.drafts[surface.rawValue] = Draft()
    }

    /// Adds dropped or sent content to the draft of surface. A refusal is
    /// kept as the surface's problem until the draft changes.
    @discardableResult
    public func addToDraft(_ content: CaptureContent, for surface: Surface) -> DropOutcome {
        var draft = state.drafts[surface.rawValue] ?? Draft()
        return keep(draft.add(content), draft, for: surface)
    }

    /// Adds text to the details of the draft of surface, as the lines of a
    /// paste after the first one.
    @discardableResult
    public func addToDraftDetails(_ text: String, for surface: Surface) -> DropOutcome {
        var draft = state.drafts[surface.rawValue] ?? Draft()
        return keep(draft.addDetails(text), draft, for: surface)
    }

    private func keep(_ outcome: DropOutcome, _ draft: Draft, for surface: Surface) -> DropOutcome {
        if outcome.isRefusal {
            problems[surface] = .refused(outcome)
        } else if outcome == .added {
            problems[surface] = nil
            state.drafts[surface.rawValue] = draft
            persistDrafts()
        }
        return outcome
    }

    /// Why the last Return or drop on surface did nothing, until the draft
    /// changes.
    public func captureProblem(_ surface: Surface) -> CaptureProblem? { problems[surface] }

    /// Removes the details of the draft of surface and keeps its title.
    public func clearDraftDetails(_ surface: Surface) {
        guard var draft = state.drafts[surface.rawValue], !draft.details.isEmpty else { return }
        draft.details = ""
        draft.sharedPages = nil
        state.drafts[surface.rawValue] = draft
        persistDrafts()
    }

    public func captureFeedback(_ surface: Surface) -> CaptureFeedback? { feedback[surface]?.value }

    /// Save before returning to the field. Closing the app unexpectedly
    /// must not lose the last keystrokes or their idempotency key.
    public func setDraft(_ text: String, for surface: Surface) {
        var draft = state.drafts[surface.rawValue] ?? Draft()
        guard draft.text != text else { return }
        draft.text = text
        state.drafts[surface.rawValue] = draft
        problems[surface] = nil
        if !text.isEmpty, case .saved? = feedback[surface]?.value { feedback[surface] = nil }
        persistDrafts()
    }

    /// The first edit after launch establishes a base. If the smaller
    /// write fails, fall back to a full save and its error reporting.
    private func persistDrafts() {
        guard let stateStore, let draftBase else {
            persist()
            return
        }
        do {
            try stateStore.saveDrafts(state.drafts, base: draftBase)
        } catch {
            persist()
        }
    }

    /// Queues the draft of surface as a new task and clears the field. The
    /// submitted draft stays in the persisted outbox with its key until the
    /// core acknowledges it, so the task is created exactly once, also when
    /// the core is restarting or unavailable. The task goes into group, or
    /// into Inbox without one.
    @discardableResult
    public func capture(from surface: Surface, into group: String? = nil) -> CaptureOutcome {
        guard canCapture else { return .unavailable }
        let draft = state.drafts[surface.rawValue] ?? Draft()
        switch TitleCheck(draft.text) {
        case .empty:
            problems[surface] = draft.details.isEmpty ? .empty : .needsTitle
            return .empty
        case .tooLong(let count):
            problems[surface] = .tooLong(count: count)
            return .tooLong(count: count)
        case .invalidCharacter:
            problems[surface] = .invalidCharacter
            return .invalidCharacter
        case .valid(let title):
            let count = draft.details.unicodeScalars.count
            guard count <= BodyCheck.detailsLimit else {
                problems[surface] = .detailsTooLong(count: count)
                return .detailsTooLong(count: count)
            }
            problems[surface] = nil
            let id = Self.newKey()
            let details = draft.details.isEmpty ? nil : draft.details
            var params = IPC.CreateTaskParams(
                workspaceID: "", idempotencyKey: draft.key, id: id, title: title, details: details,
                groupID: group ?? draft.groupID, collectionGuide: collectionGuide(surface, draft, group))
            switch draft.organization {
            case .organization(let id):
                params.organizationAssignment = .explicit
                params.organizationID = id
            case .personal:
                params.organizationAssignment = .explicit
            case .inherited, nil: break
            }
            queueCapture(params, key: draft.key, surface: surface)
            state.drafts[surface.rawValue] = Draft()
            feedback[surface] = (id, .saving(title: title))
            persist()
            poke()
            return .queued(taskID: id)
        }
    }

    // MARK: Changes

    /// Completes the task at the revision shown. Returns whether a
    /// completion was queued, so the caller can offer Undo.
    @discardableResult
    public func complete(_ id: String) -> Bool {
        guard let task = tasks[id] else { return false }
        return queueCompletion(id, at: task.revision, origin: nil)
    }

    /// The origin of a command that a notification's action asked for. It
    /// names an occurrence instead of a revision, and the core refusing it
    /// needs no notice: the alert it answered is gone or out of date.
    static let notificationOrigin = "notification"

    /// The origin of an undo or a redo. The core refusing one means the
    /// task changed elsewhere since: the notice says Undo was not applied,
    /// and nothing waits to be applied again.
    static let undoOrigin = "undo"

    private func queueCompletion(_ id: String, at revision: Int64, origin: String?) -> Bool {
        guard revision > 0, pendingLifecycle(id) != .completing else { return false }
        if let task = tasks[id] { statusBeforeEnd[id] = task.status }
        let key = Self.newKey()
        let params = IPC.CompleteTaskParams(workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision)
        enqueue(PendingMutation(id: key, kind: .complete(params), queuedAt: now(), origin: origin))
        return true
    }

    /// Undoes a completion made in this run: the task shows again at once in
    /// the status it had, and is reopened to that status at the revision
    /// the completion left. A completion that the core has not acknowledged
    /// yet is still sent first, and the reopen follows it. A second undo of
    /// the same completion does nothing.
    public func undoComplete(_ id: String) {
        guard let expected = undoableRevision(id) else { return }
        let key = Self.newKey()
        let status = statusBeforeEnd[id]
        let params = IPC.ReopenTaskParams(
            workspaceID: "", idempotencyKey: key, id: id, expectedRevision: expected, status: status)
        if tasks[id] == nil, let completed = completedForUndo[id] {
            tasks[id] = Self.asWorking(completed, status: status)
        }
        recentlyCompleted[id] = nil
        completedForUndo[id] = nil
        enqueue(PendingMutation(id: key, kind: .reopen(params), queuedAt: now()))
    }

    /// Whether a completion of the task made in this run can be undone.
    public func canUndoComplete(_ id: String) -> Bool { undoableRevision(id) != nil }

    /// The revision a reopen that undoes the task's completion expects.
    private func undoableRevision(_ id: String) -> Int64? {
        guard pendingLifecycle(id) != .reopening else { return nil }
        if let queued = latestComplete(id) { return queued.expectedRevision }
        guard let revision = revisions[id], completedForUndo[id] != nil else { return nil }
        return revision
    }

    /// Pins the task to Next or unpins it. The row changes at once.
    @discardableResult
    public func setPinned(_ id: String, _ pinned: Bool) -> EditResult {
        edit(id, .pinned(pinned))
    }

    public func dismiss(_ notice: Notice) {
        notices.removeAll { $0.id == notice.id }
    }

    /// A queued change that takes a task out of the working lists or
    /// brings it back: shelving is an archive or a delete, unshelving an
    /// unarchive or a restore.
    enum Lifecycle { case completing, canceling, reopening, shelving, unshelving }

    /// The latest queued completion, cancel, reopen, archive, delete or
    /// their reverse of a task.
    func pendingLifecycle(_ id: String) -> Lifecycle? {
        for entry in state.outbox.reversed() where entry.taskID == id {
            switch entry.kind {
            case .complete: return .completing
            case .change(.cancel, _): return .canceling
            case .reopen: return .reopening
            case .change(.archive, _), .change(.delete, _): return .shelving
            case .change(.unarchive, _), .change(.restore, _): return .unshelving
            default: continue
            }
        }
        return nil
    }

    private func latestComplete(_ id: String) -> IPC.CompleteTaskParams? {
        for entry in state.outbox.reversed() {
            if case .complete(let params) = entry.kind, params.id == id { return params }
        }
        return nil
    }

    func enqueue(_ entry: PendingMutation) {
        state.outbox.append(entry)
        persist()
        poke()
        // The task's alerts end with it: the adapter withdraws its requests
        // now, not when the core has answered.
        if entry.endsAlerts { onAlerts?() }
    }

    static func newKey() -> String { UUID().uuidString.lowercased() }

    /// Writes the app state. A failure is reported once, until a later
    /// save succeeds; what was not saved stays in memory.
    func persist() {
        guard let stateStore else { return }
        do {
            let base = UUID()
            try stateStore.save(state, base: base)
            draftBase = base
            saveFailed = false
        } catch {
            draftBase = nil
            guard !saveFailed else { return }
            saveFailed = true
            notices.append(Notice(id: UUID(), kind: .saveFailed(reason: error.localizedDescription)))
        }
    }
}
