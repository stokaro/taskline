import Foundation

/// The app's own acknowledged changes of a task since anyone else last
/// changed it.
struct OwnChain {
    /// Every revision the changes moved the task past, and the revisions
    /// the changes were queued at.
    var from: Set<Int64>
    /// The revision the last of them left.
    var to: Int64
    /// The revision each change left, by its idempotency key. An undo is
    /// tied to its change by the key.
    var left: [String: Int64]
}

/// A position in the change feed: the last commit the store applied
/// entirely, and how many records of the next one it applied.
struct FeedPosition {
    var epoch: String
    var next: Int64
    var index: Int
}

/// A task that left the list while the app had changes of it.
struct Departure {
    var title: String
    /// Whether the core no longer has it, rather than it being completed,
    /// canceled or archived.
    var deleted: Bool
}

/// Why the core refused a queued change.
struct Refusal {
    var code: IPC.ErrorCode?
    var message: String
    /// The stored task of a revision conflict.
    var current: IPC.Task?
    /// The invalid fields of a validation_failed error.
    var fields: [IPC.FieldError] = []
}

// The outbox: sending queued changes in order with their idempotency keys
// and handling what the core refuses.
extension TaskStore {
    /// Sends the queued changes in order. A retryable refusal stops the
    /// flush, so a later change of the same task waits for the earlier one.
    /// The state is written once for the batch: an acknowledged entry that
    /// a crash leaves on disk is sent again with its key, and the core
    /// replays it.
    func flush(_ session: any CoreCalling) async throws {
        let workspace = try workspace(session)
        let before = state.outbox.count
        defer {
            if state.outbox.count != before { persist() }
        }
        while var entry = state.outbox.first {
            // A change queued behind the app's own earlier changes of the same
            // task expects the revision the last of them left. It was queued
            // at the revision shown then: the one before all of them, as
            // changes queued while the core is away are, or one that an
            // earlier change of the app left. So every revision the app's own
            // changes moved past counts, until someone else changes the task.
            // The adjusted entry is stored before it is sent, so a retry
            // sends the same payload. The revision it was queued at is stored
            // with it, so a crash between the two keeps the chain: the next
            // run has no record of the app's own advances. A completion a
            // notification asked for is never moved: it expects the
            // notification's revision, and a later change, the app's own
            // included, must make the core refuse it.
            if entry.origin != Self.notificationOrigin, let expected = entry.expectedRevision,
                let chain = ownAdvance[entry.taskID], chain.from.contains(expected)
            {
                entry = entry.expecting(chain.to)
                entry.rebasedFrom = entry.rebasedFrom ?? expected
                state.outbox[0] = entry
                persist()
            }
            let result: IPC.MutationResult
            do {
                result = try await send(entry.withWorkspace(workspace), session)
                if case .create = entry.kind, let saved = result.task?.summary.id, saved == entry.taskID {
                    onCaptureAcknowledged?(saved)
                }
            } catch let error as CallError where !error.isRetryable {
                dequeue(entry)
                let refusal = Refusal(
                    code: error.code, message: error.error.message, current: error.error.data?.current,
                    fields: error.error.data?.fields ?? [])
                await refused(entry, refusal, session: session, workspace: workspace)
                continue
            } catch SessionError.requestTooLarge {
                dequeue(entry)
                await refused(entry, Refusal(message: "too large"), session: session, workspace: workspace)
                continue
            }
            dequeue(entry)
            queueSharedLinks(entry, session: session)
            // Any change of a task or of its reminders may change what
            // alerts.
            alertsStale = true
            if let sent = entry.expectedRevision, let after = result.affected.first(where: { $0.id == entry.taskID }) {
                // A change at the revision the chain left continues it;
                // any other starts a new one, and the undos of the changes
                // before it are no longer possible.
                var chain =
                    ownAdvance[entry.taskID].flatMap { $0.to == sent ? $0 : nil }
                    ?? OwnChain(from: [], to: sent, left: [:])
                chain.from.insert(sent)
                if let queuedAt = entry.rebasedFrom { chain.from.insert(queuedAt) }
                chain.to = after.revision
                chain.left[entry.id] = after.revision
                ownAdvance[entry.taskID] = chain
            }
            try await apply(result, of: entry, session: session, workspace: workspace)
        }
    }

    private func send(_ kind: PendingMutation.Kind, _ session: any CoreCalling) async throws -> IPC.MutationResult {
        let timeout = IPC.defaultTimeout
        switch kind {
        case .create(let params):
            return try await session.call(.tasksCreate, params, as: IPC.MutationResult.self, timeout: timeout)
        case .complete(let params):
            return try await session.call(.tasksComplete, params, as: IPC.MutationResult.self, timeout: timeout)
        case .reopen(let params):
            return try await session.call(.tasksReopen, params, as: IPC.MutationResult.self, timeout: timeout)
        case .update(let params):
            return try await session.call(.tasksUpdate, params, as: IPC.MutationResult.self, timeout: timeout)
        case .setStatus(let params):
            return try await session.call(.tasksSetStatus, params, as: IPC.MutationResult.self, timeout: timeout)
        case .change(let command, let params):
            return try await session.call(command.method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .move(let params):
            return try await session.call(.tasksMove, params, as: IPC.MutationResult.self, timeout: timeout)
        case .assign(let params):
            return try await session.call(
                .tasksAssignOrganization, params, as: IPC.MutationResult.self, timeout: timeout)
        case .group(.create(let params)):
            return try await session.call(.groupsCreate, params, as: IPC.MutationResult.self, timeout: timeout)
        case .group(.update(let params)):
            return try await session.call(.groupsUpdate, params, as: IPC.MutationResult.self, timeout: timeout)
        case .reminder(let mutation):
            return try await send(mutation, session)
        case .reference(let mutation):
            return try await send(mutation, session)
        }
    }

    private func dequeue(_ entry: PendingMutation) {
        state.outbox.removeAll { $0.id == entry.id }
    }

    private func apply(
        _ result: IPC.MutationResult, of entry: PendingMutation, session: any CoreCalling, workspace: String
    ) async throws {
        defer { finishSharedLink(entry, result: result) }
        if let task = result.task {
            // Undo can run as soon as the outbox entry is gone. Publish the
            // acknowledged revision before awaiting the assignment author.
            upsert(task.summary)
            if case .assign = entry.kind {
                try await reload(task.summary.id, session: session, workspace: workspace)
            } else {
                storeDetails(task)
            }
            refreshShelf()
        }
        if let group = result.group { upsertGroup(group) }
        for ref in result.refetch ?? [] where ref.kind == "task" {
            try await reload(ref.id, session: session, workspace: workspace)
        }
        if result.refetch?.contains(where: { $0.kind == "group" }) == true { try await loadGroups(session) }
        if case .reference(let mutation) = entry.kind {
            try await applied(mutation, result, session: session, workspace: workspace)
        }
        if case .create(let params) = entry.kind, let id = params.id, params.collectionGuide == true {
            if entry.gatherAfterSave == true {
                gather(id)
            } else if canAssist {
                startAssistance(id, mode: .remind)
            }
        }
        if case .create(let params) = entry.kind, let origin = entry.origin.flatMap(Surface.init(rawValue:)),
            let shown = feedback[origin], shown.taskID == params.id
        {
            confirmCapture(params, on: origin)
            if origin == .panel, let task = result.task?.summary, task.id == params.id {
                publishCapture(
                    PanelCaptureReceipt(taskID: task.id, revision: task.revision, groupID: task.groupID))
            }
        }
    }

    /// Shows the brief "Saved" line of a capture field, then clears it.
    private func confirmCapture(_ params: IPC.CreateTaskParams, on origin: Surface) {
        let id = params.id ?? ""
        feedback[origin] = (id, .saved(title: params.title))
        Task { [weak self] in
            try? await Task.sleep(for: .seconds(4))
            guard let self, let current = self.feedback[origin], current.taskID == id, case .saved = current.value
            else { return }
            self.feedback[origin] = nil
        }
    }

    private func refused(
        _ entry: PendingMutation, _ refusal: Refusal, session: any CoreCalling, workspace: String
    ) async {
        defer { finishSharedLink(entry) }
        if case .group(let mutation) = entry.kind {
            await refusedGroup(mutation, refusal, session: session)
            return
        }
        if entry.isAlertCommand {
            await refusedAlertCommand(entry, refusal, session: session, workspace: workspace)
            return
        }
        let title = tasks[entry.taskID]?.title ?? refusal.current?.summary.title ?? ""
        let kind: Notice.Kind
        switch entry.kind {
        case .create(let params):
            // The text goes back to its field, after anything typed or
            // dropped there since, so it is never lost, even when the
            // details then pass the core's limit; the field says so at once.
            // A capture from a surface this build does not know goes to the
            // main window's field.
            let origin = entry.origin.flatMap(Surface.init(rawValue:)) ?? .window
            var draft = state.drafts[origin.rawValue] ?? Draft()
            if origin == .panel {
                draft.restoreCaptureDestination(params)
                draft.rememberPages(entry.sharedPages)
            }
            draft.text = draft.text.isEmpty ? params.title : draft.text + " " + params.title
            if let details = params.details { draft.restoreDetails(details) }
            state.drafts[origin.rawValue] = draft
            persist()
            if feedback[origin]?.taskID == params.id { feedback[origin] = nil }
            let count = draft.details.unicodeScalars.count
            if count > BodyCheck.detailsLimit { problems[origin] = .detailsTooLong(count: count) }
            kind = .captureRefused(title: params.title)
        case .complete, .reopen, .update, .setStatus, .change, .move, .group, .assign, .reminder, .reference:
            let isUndo = entry.origin == Self.undoOrigin
            if case .reference(let mutation) = entry.kind { refusedReference(mutation) }
            if case .change(let command, _) = entry.kind, command == .archive || command == .delete {
                shelvedForUndo[entry.taskID] = nil
            }
            switch refusal.code {
            case .revisionConflict?:
                if !isUndo { keepConflicted(entry) }
                canceledForUndo[entry.taskID] = nil
                if let current = refusal.current {
                    revisions[current.summary.id] = nil
                    upsert(current.summary)
                    storeDetails(current)
                } else {
                    try? await reload(entry.taskID, session: session, workspace: workspace)
                }
                let current = refusal.current?.summary.title ?? title
                kind = isUndo ? .cannotUndo(title: current) : .changedElsewhere(title: current)
            case .notFound?:
                leave(entry.taskID, title: title, deleted: true)
                canceledForUndo[entry.taskID] = nil
                kind = .gone(title: title)
            default:
                canceledForUndo[entry.taskID] = nil
                try? await reload(entry.taskID, session: session, workspace: workspace)
                if let question = Self.deadlineQuestion(entry, refusal) {
                    deadlineQuestions[entry.taskID] = question
                    kind = .deadlineNeedsChoice(title: title)
                } else {
                    kind = .refused(title: title, message: refusal.message)
                }
            }
        }
        notices.append(Notice(id: UUID(), kind: kind))
    }
}
