import Foundation

/// A change of one field of a task, as the inspector makes it and as Undo
/// makes it back (docs/ux.md §1, "Undo instead of confirmation"). Moving a
/// task to a group or to another place queues, shows and undoes the same
/// way.
public enum TaskEdit: Hashable, Sendable {
    case title(String)
    /// A short summary of what must be done; empty removes it.
    case excerpt(String)
    /// Longer plain text; empty removes it.
    case details(String)
    case urgency(IPC.Urgency)
    case pinned(Bool)
    /// An active status, or canceled. A completion goes through
    /// ``TaskStore/complete(_:)``, which keeps the row with its inline
    /// Undo for a moment.
    case status(IPC.TaskStatus)
    /// None, a date or a date and time, in a zone. A local time a clock
    /// change repeats or skips is asked about before anything is queued,
    /// and an Undo sends the date or the instant the core stored, never a
    /// local time.
    case deadline(IPC.DeadlineSpec)
    /// The group, nil for Inbox, and the place in its manual order: absent
    /// puts the task last, or keeps it where it is when the group does not
    /// change; null puts it first, and a task ID right after that task.
    case group(String?, after: IPC.Patch<String> = .absent)
    /// The organization: the group's, personal, or one of the workspace's,
    /// set for the task by hand (TaskStore+Organizations.swift).
    case organization(OrganizationChoice)
    /// Archived, out of the working lists, or back (TaskStore+Shelving.swift).
    case archived(Bool)
    /// In Recently Deleted, or restored.
    case deleted(Bool)

    public var field: TaskField {
        switch self {
        case .title: .title
        case .excerpt: .excerpt
        case .details: .details
        case .urgency: .urgency
        case .pinned: .pinned
        case .status: .status
        case .deadline: .deadline
        case .group: .group
        case .organization: .organization
        case .archived: .archived
        case .deleted: .deleted
        }
    }
}

/// A field of a task the user edits.
public enum TaskField: String, CaseIterable, Hashable, Sendable {
    case title, excerpt, details, urgency, pinned, status, deadline, group, organization, archived, deleted
}

/// The way back from a queued change: the edit that undoes it, and the
/// idempotency key of the change, which ties the undo to that change.
public struct UndoStep: Hashable, Sendable {
    public let edit: TaskEdit
    public let key: String
}

/// What became of an edit.
public enum EditResult: Equatable, Sendable {
    /// The change shows at once and is queued; the step's edit makes it
    /// back.
    case queued(UndoStep)
    /// The field already has the value.
    case unchanged
    /// The core would refuse the value, so nothing was queued.
    case invalid(FieldProblem)
    /// The task is not loaded, is being completed or canceled, or its
    /// details have not loaded yet.
    case unavailable
    /// The task changed elsewhere since, and the change would overwrite
    /// that: an undo since the change it undoes, an edit since the value it
    /// was typed over. A notice says so (docs/ux.md §1).
    case changedSince
    /// A clock change repeats or skips the local time of a deadline, so
    /// the person chooses the instant first; nothing was queued.
    case needsChoice(DeadlineQuestion)

    /// The way back from a queued change.
    public var undo: UndoStep? {
        if case .queued(let step) = self { step } else { nil }
    }
}

/// Why a value cannot be saved.
public enum FieldProblem: Equatable, Sendable {
    case empty
    case tooLong(count: Int, limit: Int)
    /// A character the core refuses: in a title any control character or
    /// a line or paragraph separator, in the excerpt and the details a
    /// control character other than tab, line feed and carriage return.
    case invalidCharacter
    /// A deadline outside 1900-01-01 to 9999-12-31, or a date or time that
    /// does not exist on the calendar.
    case outOfRange
    /// A local time in a zone this Mac does not know.
    case unknownTimeZone
    /// A deadline without a time zone.
    case missingTimeZone
}

// Editing the fields of a task: each edit shows at once, is queued at the
// revision shown and returns the edit that undoes it.
extension TaskStore {
    /// The details of a task as last read, with the user's unsent edit; nil
    /// until they load.
    public func details(of id: String) -> String? { detailsCache[id] }

    /// Asks for the details of a task, which the list does not carry. They
    /// load with the next sync, and stay current while the task changes.
    public func loadDetails(_ id: String) {
        guard detailsCache[id] == nil, detailsWanted.insert(id).inserted else { return }
        poke()
    }

    /// Whether the task can be edited now: it is loaded and is not being
    /// completed or canceled.
    public func canEdit(_ id: String) -> Bool {
        guard tasks[id] != nil else { return false }
        switch pendingLifecycle(id) {
        case .completing, .canceling, .shelving: return false
        case .reopening, .unshelving, nil: return true
        }
    }

    /// Changes a field of a task at the revision shown. A field the user
    /// typed into passes the value the typing started from as base: when
    /// the field changed elsewhere since, the edit is not queued but kept
    /// for the user to apply or discard, as one the core refused, so the
    /// other change is never replaced unseen.
    @discardableResult
    public func edit(_ id: String, _ edit: TaskEdit, over base: TaskEdit? = nil) -> EditResult {
        guard let task = known(id) else { return .unavailable }
        if let base, base.field == edit.field, let current = value(of: edit.field, of: id),
            !Self.setSameValue(current, base), !Self.setSameValue(current, edit)
        {
            if let problem = Self.problem(of: edit) { return .invalid(problem) }
            keepConflicted([edit], of: id)
            notices.append(Notice(id: UUID(), kind: .changedElsewhere(title: task.title)))
            return .changedSince
        }
        let revision = edit.field == .details ? detailsRead[id] ?? task.revision : task.revision
        return queue(edit, of: id, at: revision)
    }

    /// Makes the edit of an undo step, which undoes or redoes the change
    /// with the step's key. It expects the revision that change left, so a
    /// change made elsewhere since is never overwritten: the undo then does
    /// nothing and a notice says why, also when the task left the list.
    @discardableResult
    public func undo(_ step: UndoStep, of id: String) -> EditResult {
        guard let task = known(id) else {
            guard let gone = departed[id] else { return .unavailable }
            let kind: Notice.Kind = gone.deleted ? .gone(title: gone.title) : .cannotUndo(title: gone.title)
            notices.append(Notice(id: UUID(), kind: kind))
            return .changedSince
        }
        guard let revision = undoRevision(id, undoing: step.key) else {
            notices.append(Notice(id: UUID(), kind: .cannotUndo(title: task.title)))
            return .changedSince
        }
        return queue(step.edit, of: id, at: revision, origin: Self.undoOrigin)
    }

    /// Drops the details of a task no surface shows any more; they load
    /// again when one asks. An unsent edit of them stays queued.
    public func dropDetails(_ id: String) {
        detailsCache[id] = nil
        detailsRead[id] = nil
        detailsWanted.remove(id)
        remindersCache[id] = nil
    }

    /// The edits of a task the core refused because it changed elsewhere,
    /// latest per field, until the user applies or discards them.
    public func conflicts(of id: String) -> [TaskEdit] { conflictedEdits[id] ?? [] }

    /// Applies the refused edits of a task again, on its current revision.
    /// Each result carries the edit that undoes it.
    public func reapplyConflicts(of id: String) -> [EditResult] {
        let edits = conflictedEdits.removeValue(forKey: id) ?? []
        return edits.map { edit(id, $0) }
    }

    public func discardConflicts(of id: String) {
        conflictedEdits[id] = nil
    }

    /// The revision the undo of the change with the key expects. While the
    /// change waits in the outbox, the undo expects what the change expects,
    /// and the flush moves both onto the revisions the app's changes leave.
    /// Once the core acknowledged it, the undo is possible only while no one
    /// else changed the task since: the revision the change left is the one
    /// the app's own chain of changes left, or one the chain moved past, and
    /// the task is still at the end of the chain.
    func undoRevision(_ id: String, undoing key: String) -> Int64? {
        if let queued = state.outbox.first(where: { $0.id == key }) { return queued.expectedRevision }
        guard let chain = ownAdvance[id], chain.to == revisions[id], let left = chain.left[key],
            left == chain.to || chain.from.contains(left)
        else { return nil }
        return chain.to
    }

    /// A field's value as the user sees it, as the edit that would set it;
    /// nil for details that have not loaded.
    func value(of field: TaskField, of id: String) -> TaskEdit? {
        guard let task = tasks[id] else { return nil }
        switch field {
        case .title: return .title(task.title)
        case .excerpt: return .excerpt(task.excerpt ?? "")
        case .details: return detailsCache[id].map(TaskEdit.details)
        case .urgency: return .urgency(task.urgency)
        case .pinned: return .pinned(task.pinned)
        case .status: return .status(task.status)
        case .deadline: return .deadline(task.deadline.spec)
        case .group: return .group(task.groupID)
        case .organization: return .organization(OrganizationChoice(task))
        case .archived: return .archived(task.archivedAt != nil)
        case .deleted: return .deleted(task.deletedAt != nil)
        }
    }

    /// Why the core would refuse the edit's text.
    static func problem(of edit: TaskEdit) -> FieldProblem? {
        switch edit {
        case .title(let text):
            switch TitleCheck(text) {
            case .empty: .empty
            case .tooLong(let count): .tooLong(count: count, limit: TitleCheck.maxLength)
            case .invalidCharacter: .invalidCharacter
            case .valid: nil
            }
        case .excerpt(let text): BodyCheck.problem(text, limit: BodyCheck.excerptLimit)
        case .details(let text): BodyCheck.problem(text, limit: BodyCheck.detailsLimit)
        case .deadline(let spec): DeadlineCheck(spec).problem
        case .urgency, .pinned, .status, .group, .organization, .archived, .deleted: nil
        }
    }

    private func queue(_ edit: TaskEdit, of id: String, at revision: Int64, origin: String? = nil) -> EditResult {
        if case .status(let status) = edit { return queueStatus(status, of: id, at: revision, origin: origin) }
        if case .group(let group, let after) = edit {
            return queueMove(of: id, to: group, after: after, at: revision, origin: origin)
        }
        if case .organization(let choice) = edit {
            return queueAssignment(of: id, to: choice, at: revision, origin: origin)
        }
        if case .archived(let archived) = edit {
            return queueShelving(archived ? .archive : .unarchive, of: id, at: revision, origin: origin)
        }
        if case .deleted(let deleted) = edit {
            return queueShelving(deleted ? .delete : .restore, of: id, at: revision, origin: origin)
        }
        guard canEdit(id), var task = tasks[id] else { return .unavailable }
        let key = Self.newKey()
        var params = IPC.UpdateTaskParams(workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision)
        let undo: TaskEdit
        switch edit {
        case .title(let text):
            switch TitleCheck(text) {
            case .empty: return .invalid(.empty)
            case .tooLong(let count): return .invalid(.tooLong(count: count, limit: TitleCheck.maxLength))
            case .invalidCharacter: return .invalid(.invalidCharacter)
            case .valid(let title):
                guard title != task.title else { return .unchanged }
                undo = .title(task.title)
                task.title = title
                params.title = .set(title)
            }
        case .excerpt(let text):
            if let problem = BodyCheck.problem(text, limit: BodyCheck.excerptLimit) { return .invalid(problem) }
            let old = task.excerpt ?? ""
            guard text != old else { return .unchanged }
            undo = .excerpt(old)
            task.excerpt = text.isEmpty ? nil : text
            params.excerpt = text.isEmpty ? .null : .set(text)
        case .details(let text):
            guard let old = detailsCache[id] else { return .unavailable }
            if let problem = BodyCheck.problem(text, limit: BodyCheck.detailsLimit) { return .invalid(problem) }
            guard text != old else { return .unchanged }
            undo = .details(old)
            detailsCache[id] = text
            params.details = text.isEmpty ? .null : .set(text)
        case .urgency(let urgency):
            guard urgency != task.urgency else { return .unchanged }
            undo = .urgency(task.urgency)
            task.urgency = urgency
            params.urgency = .set(urgency)
        case .pinned(let pinned):
            guard pinned != task.pinned else { return .unchanged }
            undo = .pinned(task.pinned)
            task.pinned = pinned
            params.pinned = .set(pinned)
        case .deadline(let spec):
            switch changeDeadline(&task, &params, to: spec) {
            case .changed(let deadlineUndo): undo = deadlineUndo
            case .kept(let result): return result
            }
        case .status, .group, .organization, .archived, .deleted:
            return .unavailable
        }
        tasks[id] = task
        enqueue(PendingMutation(id: key, kind: .update(params), queuedAt: now(), origin: origin))
        return .queued(UndoStep(edit: undo, key: key))
    }

    /// Moves a task to an active status, cancels it, or brings a task the
    /// app canceled back to an active status.
    private func queueStatus(
        _ status: IPC.TaskStatus, of id: String, at revision: Int64, origin: String?
    ) -> EditResult {
        let key = Self.newKey()
        switch status {
        case .completed:
            return .unavailable
        case .canceled:
            guard canEdit(id), let task = tasks[id] else { return .unavailable }
            statusBeforeEnd[id] = task.status
            canceledForUndo[id] = task
            tasks[id] = nil
            let params = IPC.ChangeTaskParams(workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision)
            enqueue(
                PendingMutation(
                    id: key, kind: .change(command: .cancel, params: params), queuedAt: now(), origin: origin))
            return .queued(UndoStep(edit: .status(task.status), key: key))
        case .open, .inProgress, .waiting:
            if canEdit(id), var task = tasks[id] {
                guard task.status != status else { return .unchanged }
                let undo = TaskEdit.status(task.status)
                task.status = status
                tasks[id] = task
                let params = IPC.SetTaskStatusParams(
                    workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision, status: status)
                enqueue(PendingMutation(id: key, kind: .setStatus(params), queuedAt: now(), origin: origin))
                return .queued(UndoStep(edit: undo, key: key))
            }
            guard let canceled = canceledForUndo.removeValue(forKey: id) else { return .unavailable }
            statusBeforeEnd[id] = status
            tasks[id] = Self.asWorking(canceled, status: status)
            let params = IPC.ReopenTaskParams(
                workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision, status: status)
            enqueue(PendingMutation(id: key, kind: .reopen(params), queuedAt: now(), origin: origin))
            return .queued(UndoStep(edit: .status(.canceled), key: key))
        }
    }

    /// Shows a task as the core returned it with the user's changes that
    /// wait in the outbox, in the order they were made.
    func applyPending(to task: inout IPC.TaskSummary) {
        for (rank, entry) in state.outbox.enumerated() where entry.taskID == task.id {
            switch entry.kind {
            case .update(let params):
                if case .set(let title) = params.title { task.title = title }
                switch params.excerpt {
                case .set(let excerpt): task.excerpt = excerpt
                case .null: task.excerpt = nil
                case .absent: break
                }
                if case .set(let urgency) = params.urgency { task.urgency = urgency }
                if case .set(let pinned) = params.pinned { task.pinned = pinned }
                Self.applyPendingDeadline(params.deadline, to: &task)
            case .setStatus(let params):
                task.status = params.status
            case .move(let params):
                applyMove(params, rank: rank, to: &task)
            case .assign(let params):
                applyAssignment(params, to: &task)
            default:
                continue
            }
        }
    }

    /// The details of the task's last unsent edit, if one waits.
    func pendingDetails(_ id: String) -> String? {
        for entry in state.outbox.reversed() where entry.taskID == id {
            guard case .update(let params) = entry.kind else { continue }
            switch params.details {
            case .set(let details): return details
            case .null: return ""
            case .absent: continue
            }
        }
        return nil
    }

    /// Records the details the core returned for a task a surface shows.
    func storeDetails(_ task: IPC.Task) {
        recordNote(task)
        let id = task.summary.id
        guard detailsCache[id] != nil || detailsWanted.contains(id) else { return }
        detailsCache[id] = pendingDetails(id) ?? task.details ?? ""
        detailsRead[id] = task.summary.revision
        detailsWanted.remove(id)
        // The task's reminders come and go with its details: both are read
        // for the task a surface shows.
        remindersCache[id] = task.reminders ?? []
    }

    /// Reads the details that surfaces asked for.
    func loadWantedDetails(_ session: any CoreCalling) async throws {
        guard !detailsWanted.isEmpty else { return }
        let workspace = try workspace(session)
        for id in detailsWanted.sorted() {
            try await reload(id, session: session, workspace: workspace)
            detailsWanted.remove(id)
        }
    }

    /// Keeps the edits of a refused entry for the inspector to offer again.
    func keepConflicted(_ entry: PendingMutation) {
        var edits: [TaskEdit] = []
        switch entry.kind {
        case .update(let params):
            if case .set(let title) = params.title { edits.append(.title(title)) }
            switch params.excerpt {
            case .set(let excerpt): edits.append(.excerpt(excerpt))
            case .null: edits.append(.excerpt(""))
            case .absent: break
            }
            switch params.details {
            case .set(let details): edits.append(.details(details))
            case .null: edits.append(.details(""))
            case .absent: break
            }
            if case .set(let urgency) = params.urgency { edits.append(.urgency(urgency)) }
            if case .set(let pinned) = params.pinned { edits.append(.pinned(pinned)) }
            switch params.deadline {
            case .set(let spec): edits.append(.deadline(spec))
            case .null: edits.append(.deadline(IPC.DeadlineSpec(kind: .noDeadline)))
            case .absent: break
            }
        case .setStatus(let params):
            edits.append(.status(params.status))
        case .change(.cancel, _):
            edits.append(.status(.canceled))
        case .change(.archive, _):
            edits.append(.archived(true))
        case .change(.delete, _):
            edits.append(.deleted(true))
        case .move(let params):
            edits.append(.group(params.groupID, after: params.afterID))
        case .assign(let params):
            edits.append(.organization(OrganizationChoice(params)))
        default:
            return
        }
        keepConflicted(edits, of: entry.taskID)
    }

    /// Keeps edits for the inspector to offer again, latest per field.
    func keepConflicted(_ edits: [TaskEdit], of id: String) {
        guard !edits.isEmpty else { return }
        var kept = conflictedEdits[id] ?? []
        for edit in edits {
            kept.removeAll { $0.field == edit.field }
            kept.append(edit)
        }
        conflictedEdits[id] = kept
    }
}
