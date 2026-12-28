import Darwin
import Foundation

/// A change the app sent, or will send, to the core. It keeps its
/// idempotency key until the core acknowledges it, so a retry after a
/// helper restart or a lost reply never applies it twice
/// (docs/architecture.md §4).
public struct PendingMutation: Codable, Hashable, Sendable, Identifiable {
    public enum Kind: Codable, Hashable, Sendable {
        case create(IPC.CreateTaskParams)
        case complete(IPC.CompleteTaskParams)
        case reopen(IPC.ReopenTaskParams)
        case update(IPC.UpdateTaskParams)
        case setStatus(IPC.SetTaskStatusParams)
        /// A lifecycle command that takes no more than the task and its
        /// revision.
        case change(command: LifecycleCommand, params: IPC.ChangeTaskParams)
        /// A task's move to a group or to Inbox, or to another place in its
        /// manual order.
        case move(IPC.MoveTaskParams)
        /// A change of a group.
        case group(GroupMutation)
        /// A task's organization: inherited from its group, or its own
        /// (TaskStore+Organizations.swift).
        case assign(IPC.AssignTaskOrganizationParams)
        /// A command on the caller's reminders of a task.
        case reminder(ReminderMutation)
        /// A change of a task's links or contacts (TaskStore+References.swift).
        case reference(ReferenceMutation)
    }

    public enum LifecycleCommand: String, Codable, Hashable, Sendable {
        case cancel, archive, unarchive, delete, restore

        var method: IPC.Method {
            switch self {
            case .cancel: .tasksCancel
            case .archive: .tasksArchive
            case .unarchive: .tasksUnarchive
            case .delete: .tasksDelete
            case .restore: .tasksRestore
            }
        }
    }

    /// The idempotency key.
    public var id: String
    public var kind: Kind
    public var queuedAt: Date
    /// The surface a capture came from, to give its text back there when
    /// the core refuses it, or what asked for a change, such as a
    /// notification.
    public var origin: String?
    /// The revision shown when the change was queued, kept once the flush
    /// moved the change onto the revision the app's own earlier changes
    /// left. Absent in files of earlier builds.
    public var rebasedFrom: Int64?
    public var gatherAfterSave: Bool?
    var sharedPages: [String]?

    public init(id: String, kind: Kind, queuedAt: Date, origin: String? = nil, rebasedFrom: Int64? = nil) {
        self.id = id
        self.kind = kind
        self.queuedAt = queuedAt
        self.origin = origin
        self.rebasedFrom = rebasedFrom
    }

    /// The revision the change expects, for the changes of an existing task.
    var expectedRevision: Int64? {
        switch kind {
        case .create: nil
        case .complete(let params): params.expectedRevision
        case .reopen(let params): params.expectedRevision
        case .update(let params): params.expectedRevision
        case .setStatus(let params): params.expectedRevision
        case .change(_, let params): params.expectedRevision
        case .move(let params): params.expectedRevision
        case .assign(let params): params.expectedRevision
        case .group(let mutation): mutation.expectedRevision
        case .reminder, .reference: nil
        }
    }

    /// The change with another expected revision.
    func expecting(_ revision: Int64) -> Self {
        var copy = self
        switch kind {
        case .create, .reminder, .reference: break
        case .complete(var params):
            params.expectedRevision = revision
            copy.kind = .complete(params)
        case .reopen(var params):
            params.expectedRevision = revision
            copy.kind = .reopen(params)
        case .update(var params):
            params.expectedRevision = revision
            copy.kind = .update(params)
        case .setStatus(var params):
            params.expectedRevision = revision
            copy.kind = .setStatus(params)
        case .change(let command, var params):
            params.expectedRevision = revision
            copy.kind = .change(command: command, params: params)
        case .move(var params):
            params.expectedRevision = revision
            copy.kind = .move(params)
        case .assign(var params):
            params.expectedRevision = revision
            copy.kind = .assign(params)
        case .group(let mutation):
            copy.kind = .group(mutation.expecting(revision))
        }
        return copy
    }

    /// The task the change is about, or for a change of a group the group.
    public var taskID: String {
        switch kind {
        case .create(let params): params.id ?? id
        case .complete(let params): params.id
        case .reopen(let params): params.id
        case .update(let params): params.id
        case .setStatus(let params): params.id
        case .change(_, let params): params.id
        case .move(let params): params.id
        case .assign(let params): params.id
        case .group(let mutation): mutation.groupID
        case .reminder(let mutation): mutation.taskID
        case .reference(let mutation): mutation.taskID
        }
    }

    /// The occurrence the change answers, when a notification asked for it.
    var answeredOccurrence: String? {
        switch kind {
        case .complete(let params): params.occurrenceID
        case .reminder(let mutation): mutation.occurrenceID
        case .create, .reopen, .update, .setStatus, .change, .move, .group, .assign, .reference: nil
        }
    }

    /// The params with the workspace the session serves. The app learns the
    /// workspace from hello, so a change queued before the first session
    /// gets it when it is sent. One local workspace exists, so a retry
    /// always sends the same payload.
    func withWorkspace(_ workspace: String) -> Kind {
        switch kind {
        case .create(var params):
            params.workspaceID = workspace
            return .create(params)
        case .complete(var params):
            params.workspaceID = workspace
            return .complete(params)
        case .reopen(var params):
            params.workspaceID = workspace
            return .reopen(params)
        case .update(var params):
            params.workspaceID = workspace
            return .update(params)
        case .setStatus(var params):
            params.workspaceID = workspace
            return .setStatus(params)
        case .change(let command, var params):
            params.workspaceID = workspace
            return .change(command: command, params: params)
        case .move(var params):
            params.workspaceID = workspace
            return .move(params)
        case .assign(var params):
            params.workspaceID = workspace
            return .assign(params)
        case .group(let mutation):
            return .group(mutation.withWorkspace(workspace))
        case .reminder(let mutation):
            return .reminder(mutation.withWorkspace(workspace))
        case .reference(let mutation):
            return .reference(mutation.withWorkspace(workspace))
        }
    }
}

/// The text of a capture field that was not saved yet, with the key that
/// will create its task (docs/ux.md §3, "Drafts").
public struct Draft: Codable, Hashable, Sendable {
    /// The title.
    public var text: String
    public var key: String
    /// What goes into the task's details: text and URLs dropped on the
    /// capture panel or sent through Services, one per line.
    public var details: String
    /// A destination and organization override chosen in Quick Capture.
    public var groupID: String?
    public var organization: OrganizationChoice?
    public var collectionGuide: Bool?
    var sharedPages: [String]?

    public init(text: String = "", key: String = UUID().uuidString.lowercased(), details: String = "") {
        self.text = text
        self.key = key
        self.details = details
    }

    /// Whether nothing was typed or dropped.
    public var isEmpty: Bool { !hasContent && groupID == nil && organization == nil && collectionGuide == nil }

    var hasContent: Bool { !text.isEmpty || !details.isEmpty }

    public enum CodingKeys: String, CodingKey {
        case text, key, details, groupID, organization, collectionGuide, sharedPages
    }

    /// A draft written before details existed has none.
    public init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        text = try container.decode(String.self, forKey: .text)
        key = try container.decode(String.self, forKey: .key)
        details = try container.decodeIfPresent(String.self, forKey: .details) ?? ""
        groupID = try container.decodeIfPresent(String.self, forKey: .groupID)
        organization = try container.decodeIfPresent(OrganizationChoice.self, forKey: .organization)
        collectionGuide = try container.decodeIfPresent(Bool.self, forKey: .collectionGuide)
        sharedPages = try container.decodeIfPresent([String].self, forKey: .sharedPages)
    }

    /// Details are written only when there are some, so a state without
    /// them is the version 1 file as it was.
    public func encode(to encoder: any Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(text, forKey: .text)
        try container.encode(key, forKey: .key)
        if !details.isEmpty { try container.encode(details, forKey: .details) }
        try container.encodeIfPresent(groupID, forKey: .groupID)
        try container.encodeIfPresent(organization, forKey: .organization)
        try container.encodeIfPresent(collectionGuide, forKey: .collectionGuide)
        try container.encodeIfPresent(sharedPages, forKey: .sharedPages)
    }

    mutating func restoreCaptureDestination(_ params: IPC.CreateTaskParams) {
        let restored: OrganizationChoice? =
            params.organizationAssignment == .explicit
            ? params.organizationID.map(OrganizationChoice.organization)
                ?? .personal : nil
        if !hasContent {
            groupID = params.groupID
            organization = restored
            collectionGuide = params.collectionGuide
        } else if groupID != params.groupID || organization != restored {
            // The field now holds a draft from two destinations. Keep it
            // personal until the user chooses where to put the merged text.
            groupID = nil
            organization = .personal
        }
    }
}

/// What can be dropped on a capture field, pasted into it or sent to it
/// through Services.
public enum CaptureContent: Equatable, Sendable {
    case text(String)
    case url(URL)
}

/// What became of content added to a draft.
public enum DropOutcome: Equatable, Sendable {
    case added
    /// Nothing new: the content was empty or already there.
    case nothing
    /// The details would grow past the core's limit, so nothing was added.
    case tooLong(count: Int)
    /// A file, which is not added: its path would put the user's name and
    /// folder names into the task.
    case file
    /// A link other than http, https or mailto.
    case unsupportedLink

    /// Whether the outcome is one the user should be told about.
    public var isRefusal: Bool {
        switch self {
        case .added, .nothing: false
        case .tooLong, .file, .unsupportedLink: true
        }
    }
}

extension Draft {
    /// The URL schemes a capture takes as links.
    public static let linkSchemes: Set<String> = ["http", "https", "mailto"]

    /// Adds dropped, pasted or sent content by the core's rules. Text is
    /// split at every line break (CRLF, a lone CR, U+2028 and the others
    /// Character.isNewline names). Its first line fills an empty title when
    /// the core takes it as a title, and the rest goes to the details;
    /// otherwise all of it goes to the details. The details keep no control
    /// character but tab. A web or email link goes to the details on a line
    /// of its own, once; it becomes a link when tasks have links. A file is
    /// refused, and so is content that would take the details past the
    /// core's limit; the draft is then unchanged.
    @discardableResult
    public mutating func add(_ content: CaptureContent) -> DropOutcome {
        var next = self
        switch content {
        case .text(let dropped):
            var lines = Self.lines(dropped)[...]
            guard let first = lines.first else { return .nothing }
            if TitleCheck(next.text) == .empty, case .valid(let title) = TitleCheck(first) {
                next.text = title
                lines = lines.dropFirst()
            }
            next.appendDetails(lines.joined(separator: "\n"))
        case .url(let url):
            if url.isFileURL { return .file }
            guard let scheme = url.scheme?.lowercased(), Self.linkSchemes.contains(scheme) else {
                return .unsupportedLink
            }
            let line = Self.lines(url.absoluteString).joined()
            guard !next.details.split(whereSeparator: \.isNewline).contains(where: { $0 == line }) else {
                return .nothing
            }
            next.appendDetails(line)
        }
        return take(next)
    }

    /// Adds text to the details only, as the lines of a paste after the
    /// first one.
    @discardableResult
    public mutating func addDetails(_ addition: String) -> DropOutcome {
        var next = self
        next.appendDetails(Self.lines(addition).joined(separator: "\n"))
        return take(next)
    }

    /// Puts the details of a refused capture back, after any the draft
    /// gained since. They stay even past the core's limit, so no text is
    /// lost; the capture then says the details are too long.
    public mutating func restoreDetails(_ restored: String) {
        appendDetails(Self.lines(restored).joined(separator: "\n"))
    }

    /// The text pasted into a one-line field: the first line, which goes
    /// where the cursor is, with a tab as a space and without other control
    /// characters, and the other lines for the details.
    public static func splitPaste(_ pasted: String) -> (line: String, rest: String) {
        let lines = Self.lines(pasted)
        guard let first = lines.first else { return ("", "") }
        var line = String.UnicodeScalarView()
        for scalar in first.unicodeScalars {
            if scalar == "\t" {
                line.append(" ")
            } else if !TitleCheck.isForbidden(scalar) {
                line.append(scalar)
            }
        }
        return (String(line), lines.dropFirst().joined(separator: "\n"))
    }

    /// A short description of the details for VoiceOver: their first line,
    /// shortened, rather than all of them.
    public var detailsSummary: String {
        let first = details.split(whereSeparator: \.isNewline).first.map(String.init) ?? ""
        let limit = 60
        let more = first.count > limit || details.count > first.count
        return more ? String(first.prefix(limit)) + "…" : first
    }

    /// The lines of text without control characters but tab, and without
    /// blank lines at the start and the end.
    static func lines(_ text: String) -> [String] {
        var lines = text.split(omittingEmptySubsequences: false, whereSeparator: \.isNewline).map { line in
            var kept = String.UnicodeScalarView()
            kept.append(contentsOf: line.unicodeScalars.filter(BodyCheck.isAllowed))
            return String(kept)
        }
        let blank = { (line: String) in line.unicodeScalars.allSatisfy(\.properties.isWhitespace) }
        while let first = lines.first, blank(first) { lines.removeFirst() }
        while let last = lines.last, blank(last) { lines.removeLast() }
        return lines
    }

    private mutating func appendDetails(_ addition: String) {
        let trimmed = addition.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        details = details.isEmpty ? trimmed : details + "\n" + trimmed
    }

    /// Takes next when it changed anything and keeps the details within the
    /// core's limit.
    private mutating func take(_ next: Self) -> DropOutcome {
        guard next != self else { return .nothing }
        let count = next.details.unicodeScalars.count
        guard count <= BodyCheck.detailsLimit else { return .tooLong(count: count) }
        self = next
        return .added
    }
}

/// What the main window showed: the list and the selected task. The next
/// launch shows them again. The inspector starts hidden: shown while a new
/// window was first laid out, it changed its minimum size once its task
/// loaded, and AppKit stopped the app for a layout loop (macOS 27).
public struct WindowState: Codable, Hashable, Sendable {
    public var filter: TaskFilter
    public var selection: String?
    /// The group the window shows in place of the filter. Absent in files
    /// of earlier builds and while a filter shows.
    public var group: String?
    /// Completed, Archived or Recently Deleted, which the window shows in
    /// place of the filter. Absent in files of earlier builds and while a
    /// filter or a group shows.
    public var shelf: Shelf?

    public init(filter: TaskFilter = .next, selection: String? = nil, group: String? = nil, shelf: Shelf? = nil) {
        self.filter = filter
        self.selection = selection
        self.group = group
        self.shelf = shelf
    }

    /// The list the window shows.
    public var list: TaskList {
        if let shelf { return .shelf(shelf) }
        return group.map(TaskList.group) ?? .filter(filter)
    }
}

/// What the app keeps between runs. It is the app's own state, separate from
/// the core's store: drafts, unacknowledged changes, whether the welcome
/// window was shown and what the main window showed. Every member but the outbox has a default, and the
/// outbox is read entry by entry, so a file that another version wrote
/// loses at most the entries this one cannot read.
public struct AppState: Codable, Hashable, Sendable {
    /// The version of the file format this build writes.
    public static let currentVersion = 1

    public var version = Self.currentVersion
    public var welcomeShown = false
    public var drafts: [String: Draft] = [:]
    /// Matches edits to this exact version of the outbox on disk.
    fileprivate var draftBase: UUID?
    /// Destinations whose Quick Capture defaults to Remind. An empty ID is Inbox.
    public var collectionGuideGroups: [String] = []
    var assistance = AssistancePreferences()
    public var outbox: [PendingMutation] = []
    public var window = WindowState()
    /// The list the menu popover shows; its selection is not used. Absent
    /// in files of earlier builds and while it shows Next.
    public var menu = WindowState()
    /// What this Mac handed to the system as notifications.
    public var deliveries = DeliveryLedger()
    /// How many queued changes in the file could not be read. Not written.
    public var unreadableChanges = 0

    public init() {}

    public enum CodingKeys: String, CodingKey {
        case assistance
        case version, welcomeShown, drafts, draftBase, outbox, window, menu, deliveries, collectionGuideGroups
    }

    public init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        version = try container.decodeIfPresent(Int.self, forKey: .version) ?? Self.currentVersion
        welcomeShown = (try? container.decodeIfPresent(Bool.self, forKey: .welcomeShown)) ?? false
        drafts = (try? container.decodeIfPresent([String: Draft].self, forKey: .drafts)) ?? [:]
        draftBase = try? container.decodeIfPresent(UUID.self, forKey: .draftBase)
        collectionGuideGroups = (try? container.decodeIfPresent([String].self, forKey: .collectionGuideGroups)) ?? []
        assistance =
            (try? container.decodeIfPresent(AssistancePreferences.self, forKey: .assistance)) ?? AssistancePreferences()
        window = (try? container.decodeIfPresent(WindowState.self, forKey: .window)) ?? WindowState()
        menu = (try? container.decodeIfPresent(WindowState.self, forKey: .menu)) ?? WindowState()
        deliveries = (try? container.decodeIfPresent(DeliveryLedger.self, forKey: .deliveries)) ?? DeliveryLedger()
        let entries = try container.decodeIfPresent([Readable<PendingMutation>].self, forKey: .outbox) ?? []
        outbox = entries.compactMap(\.value)
        unreadableChanges = entries.count - outbox.count
    }

    public func encode(to encoder: any Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(Self.currentVersion, forKey: .version)
        try container.encode(welcomeShown, forKey: .welcomeShown)
        try container.encode(drafts, forKey: .drafts)
        try container.encodeIfPresent(draftBase, forKey: .draftBase)
        if !collectionGuideGroups.isEmpty {
            try container.encode(collectionGuideGroups, forKey: .collectionGuideGroups)
        }
        if assistance != AssistancePreferences() { try container.encode(assistance, forKey: .assistance) }
        try container.encode(outbox, forKey: .outbox)
        // Written only once it differs from the default, so a file of a
        // version without it reads and writes back unchanged.
        if window != WindowState() { try container.encode(window, forKey: .window) }
        if menu != WindowState() { try container.encode(menu, forKey: .menu) }
        if !deliveries.isEmpty { try container.encode(deliveries, forKey: .deliveries) }
    }
}

/// An element that is nil when it does not decode, so the rest of an array
/// still does.
private struct Readable<Value: Decodable>: Decodable {
    var value: Value?

    init(from decoder: any Decoder) throws {
        value = try? Value(from: decoder)
    }
}

/// A full save atomically replaces the drafts and outbox together. Between
/// saves, typing only rewrites the drafts, even with a large offline queue.
public struct AppStateStore: Sendable {
    public let url: URL

    public init(url: URL) { self.url = url }

    /// The file for paths: app/state.json in the data directory, so a run
    /// with its own TASKLINE_DATA_DIR also has its own app state.
    public init(paths: CorePaths) {
        self.init(url: URL(fileURLWithPath: paths.dataDir).appending(path: "app/state.json"))
    }

    /// The state on disk; a fresh state when there is none or it cannot be
    /// read. It changes nothing on disk.
    public func load() -> AppState {
        guard let data = try? Data(contentsOf: url), let state = try? JSONDecoder().decode(AppState.self, from: data)
        else { return AppState() }
        return applyingEdits(to: state)
    }

    /// The state at launch, and where a file this build cannot fully read
    /// was kept.
    public struct Recovered: Sendable {
        public var state: AppState
        /// The kept file, or nil when the state was read as it is.
        public var keptAside: URL?
        /// Whether part of the file was read: the kept file is a copy, and
        /// the state holds what this build could read.
        public var partial: Bool
    }

    /// Reads the state before anything writes it. A file that does not
    /// decode is renamed to state.json.unreadable-<time>, and the app starts
    /// with a fresh state; a file with queued changes this build cannot
    /// read, or from a later version, is copied to that name first, since
    /// the next save drops what was not read.
    public func recover(now: Date = Date()) -> Recovered {
        guard let data = try? Data(contentsOf: url) else {
            return Recovered(state: AppState(), keptAside: nil, partial: false)
        }
        let aside = url.deletingLastPathComponent().appending(
            path: "\(url.lastPathComponent).unreadable-\(Self.stamp(now))")
        guard let decoded = try? JSONDecoder().decode(AppState.self, from: data) else {
            let kept = (try? FileManager.default.moveItem(at: url, to: aside)) != nil
            return Recovered(state: AppState(), keptAside: kept ? aside : nil, partial: false)
        }
        let state = applyingEdits(to: decoded)
        guard state.unreadableChanges > 0 || state.version > AppState.currentVersion else {
            return Recovered(state: state, keptAside: nil, partial: false)
        }
        let kept = (try? FileManager.default.copyItem(at: url, to: aside)) != nil
        return Recovered(state: state, keptAside: kept ? aside : nil, partial: true)
    }

    private struct Edits: Codable {
        let base: UUID
        let drafts: [String: Draft]
    }

    var editsURL: URL { url.appendingPathExtension("drafts") }

    private func applyingEdits(to state: AppState) -> AppState {
        guard let base = state.draftBase else { return state }
        var restored = state
        restored.draftBase = nil
        if let data = try? Data(contentsOf: editsURL),
            let edits = try? JSONDecoder().decode(Edits.self, from: data), edits.base == base
        {
            restored.drafts = edits.drafts
        }
        return restored
    }

    func saveDrafts(_ drafts: [String: Draft], base: UUID) throws {
        try write(Edits(base: base, drafts: drafts), to: editsURL)
    }

    public func save(_ state: AppState) throws {
        try save(state, base: nil)
    }

    func save(_ state: AppState, base: UUID?) throws {
        let directory = url.deletingLastPathComponent()
        try FileManager.default.createDirectory(
            at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        var snapshot = state
        snapshot.draftBase = base
        try write(snapshot, to: url)
        // A crash before cleanup is harmless. Only edits matching the new
        // base can be read, so Return cannot resurrect a submitted draft.
        unlink(editsURL.path)
    }

    private func write(_ value: some Encodable, to destination: URL) throws {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        try encoder.encode(value).write(to: destination, options: [.atomic])
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: destination.path)
    }

    /// The time in a file name: 20261128T101500Z.
    private static func stamp(_ date: Date) -> String {
        date.formatted(Date.ISO8601FormatStyle(dateSeparator: .omitted, timeSeparator: .omitted))
    }
}
