import Foundation

// The loop that keeps the store in sync with the core: connecting, the
// initial load, following the change feed and recording what the core
// returns.
extension TaskStore {

    func poke() {
        Task { await wake.fire() }
    }

    var since: Date {
        if case .unavailable(_, let since) = connection { return since }
        return now()
    }

    func connectionLost() {
        session?.close()
        session = nil
        if connection == .connected { connection = .unavailable(nil, since: now()) }
        poke()
    }

    /// Whether the store needs a session now: something is visible or
    /// queued, nothing was loaded yet, or it follows the alerts.
    var needsSession: Bool {
        !hasLoaded || !visible.isEmpty || !state.outbox.isEmpty || context.waiting > 0 || followsAlerts
    }

    func run() async {
        while !Task.isCancelled {
            if let session, !session.isBroken {
                await sync(session)
            } else if needsSession {
                if session != nil { connectionLost() }
                await connect()
            } else {
                // A lost core is started again on demand, not while the app
                // sits in the background with nothing to send.
                await wake.wait(timeout: nil)
            }
        }
    }

    func sync(_ session: any CoreCalling) async {
        do {
            try await refreshReplica(session)
            if replicaStatus?.blocked == true {
                await wake.wait(timeout: hiddenPollInterval)
                return
            }
            try await flush(session)
            if !visible.isEmpty || followsAlerts { try await follow(session) }
            try await loadWantedDetails(session)
            if context.currentStale { try await refreshCurrentContext(session) }
            try await loadAlerts(session)
        } catch {
            if session.isBroken {
                connectionLost()
                return
            }
        }
        let pending = !state.outbox.isEmpty
        let retry: Duration? = pending ? nextBackoff() : nil
        if !pending { backoff = .milliseconds(500) }
        // A hidden store that follows the alerts asks again, slowly.
        let poll: Duration? = visible.isEmpty ? (followsAlerts ? hiddenPollInterval : nil) : pollInterval
        let timeout = poll.map { min(retry ?? $0, $0) } ?? retry
        await wake.wait(timeout: timeout)
    }

    func connect() async {
        if connection == .connected { connection = .unavailable(nil, since: now()) }
        do {
            let session = try await provider.session()
            self.session = session
            do {
                try await resync(session)
            } catch {
                session.close()
                self.session = nil
                throw error
            }
            connection = .connected
            backoff = .milliseconds(500)
        } catch let failure as LaunchFailure {
            connection = .unavailable(failure, since: since)
            await wake.wait(timeout: retryDelay(after: failure))
        } catch {
            connection = .unavailable(nil, since: since)
            await wake.wait(timeout: nextBackoff())
        }
    }

    func nextBackoff() -> Duration {
        defer { backoff = min(backoff * 2, .seconds(30)) }
        return backoff
    }

    /// When to try again on its own after failure; nil waits for the user.
    /// A core that is not the app's may go away, so the store checks again
    /// now and then; a missing or crashing helper needs the user.
    func retryDelay(after failure: LaunchFailure) -> Duration? {
        switch failure {
        case .incompatible, .insecure: .seconds(30)
        case .helperMissing, .helperKeepsExiting, .runtimePathTooLong, .misconfigured: nil
        case .handoffTimedOut, .startTimedOut, .unavailable: nextBackoff()
        }
    }

    func workspace(_ session: any CoreCalling) throws -> String {
        guard let workspace = session.hello.workspaces.first(where: { $0.kind == .local }) else {
            throw SessionError.malformed("the core serves no local workspace")
        }
        return workspace.id
    }

    /// Loads every working task and the feed position to follow from.
    func resync(_ session: any CoreCalling) async throws {
        try await refreshReplica(session)
        guard replicaStatus?.blocked != true else { return }
        let workspace = try workspace(session)
        // A position past the last commit and no epoch get a reset with the
        // feed's epoch and head, without reading the history.
        let head = try await session.call(
            .changesList,
            IPC.ListChangesParams(
                workspaceID: workspace, afterSeq: Int64(1) << 62, afterIndex: Self.indexes(session) ? 0 : nil),
            as: IPC.ListChangesResult.self, timeout: IPC.defaultTimeout)
        var loaded: [IPC.TaskSummary] = []
        var cursor: String?
        repeat {
            let page = try await session.call(
                .tasksList,
                IPC.ListTasksParams(
                    workspaceID: workspace, scope: .working, statuses: IPC.TaskStatus.active, cursor: cursor, limit: 500
                ),
                as: IPC.ListTasksResult.self, timeout: IPC.defaultTimeout)
            loaded += page.tasks
            cursor = page.nextCursor
        } while cursor != nil
        try await loadGroups(session)
        try await loadOrganizations(session)
        try await loadContacts(session)
        // Another epoch is another history, for example a store restored
        // from a backup: revisions seen before may be ahead of the store's.
        if let feed, feed.epoch != head.epoch {
            revisions = [:]
            ownAdvance = [:]
        }
        let shown = tasks
        tasks = [:]
        for task in loaded {
            revisions[task.id] = nil
            upsert(task)
        }
        for (id, task) in shown where tasks[id] == nil {
            leave(id, title: task.title, deleted: false)
        }
        // The list carries no details; the ones shown are read again, and
        // those of tasks that left are dropped.
        // Until then a details edit expects the revision they were read at.
        detailsCache = detailsCache.filter { tasks[$0.key] != nil }
        detailsRead = detailsRead.filter { detailsCache[$0.key] != nil }
        detailsWanted.formUnion(detailsCache.keys)
        remindersCache = remindersCache.filter { detailsCache[$0.key] != nil }
        alertsStale = true
        feed = FeedPosition(epoch: head.epoch, next: head.nextSeq, index: 0)
        context.currentStale = true
        hasLoaded = true
        lastSynced = now()
        refreshCoreSearch()
        refreshShelf()
    }

    /// Reads the commits after the last position and the tasks they changed,
    /// or loads the list again when the feed cannot be followed.
    func follow(_ session: any CoreCalling) async throws {
        if try await !followFeed(session) {
            try await resync(session)
        }
    }

    /// Applies the commits after the last position. It returns false when
    /// the list must be loaded again instead: there is no position, the feed
    /// was reset or refused the position, or too many tasks changed.
    private func followFeed(_ session: any CoreCalling) async throws -> Bool {
        guard var position = feed else { return false }
        let workspace = try workspace(session)
        // Without the feature, the next commit is read from its start; the
        // records of it read before are read again, which changes nothing.
        let indexed = Self.indexes(session)
        var groupsChanged = false
        var contactsChanged = false
        var tasksChanged = false
        while true {
            let page: IPC.ListChangesResult
            do {
                page = try await session.call(
                    .changesList,
                    IPC.ListChangesParams(
                        workspaceID: workspace, epoch: position.epoch, afterSeq: position.next,
                        afterIndex: indexed ? position.index : nil, limit: 500),
                    as: IPC.ListChangesResult.self, timeout: IPC.defaultTimeout)
            } catch let error as CallError where !error.isRetryable {
                return false
            }
            guard !page.reset else { return false }
            noteContextChanges(page.changes)
            if page.changes.contains(where: { $0.kind == "assistance" }) {
                recentAssistance.removeAll()
                assistanceVersion += 1
            }
            // A derived record keeps the task's revision: a commit changed
            // what the task shows, such as its effective organization after
            // a group change. An operation this app does not know, from a
            // newer core, is read again too. A changed record at a revision
            // the app has, such as its own acknowledged change, is not.
            let changed = Set(
                page.changes.filter {
                    $0.kind == "task" && ($0.op != .changed || $0.revision > (revisions[$0.id] ?? 0))
                }
                .map(\.id))
            guard changed.count <= 50 else { return false }
            tasksChanged = tasksChanged || !changed.isEmpty
            for id in changed.sorted() {
                try await reload(id, session: session, workspace: workspace)
            }
            // A group change of any kind, a derived one included, reads
            // every group again: there are at most 500.
            if page.changes.contains(where: { $0.kind == "group" || $0.kind == "organization" }) {
                groupsChanged = true
            }
            if page.changes.contains(where: { $0.kind == "contact" }) { contactsChanged = true }
            // A change of a reminder, or of a task that may have one,
            // changes what alerts.
            if page.changes.contains(where: { $0.kind == "task" || $0.kind == "reminder" }) { alertsStale = true }
            position = FeedPosition(epoch: page.epoch, next: page.nextSeq, index: page.nextIndex ?? 0)
            feed = position
            if !page.more { break }
        }
        if groupsChanged {
            try await loadGroups(session)
            try await loadOrganizations(session)
        }
        if contactsChanged { try await loadContacts(session) }
        if tasksChanged {
            refreshCoreSearch()
            refreshShelf()
        }
        lastSynced = now()
        return true
    }

    /// Whether the core continues the change feed inside a commit, so the
    /// app may send after_index. An older core refuses the member.
    static func indexes(_ session: any CoreCalling) -> Bool {
        session.hello.features?.contains(IPC.featureFeedIndex) == true
    }

    func reload(_ id: String, session: any CoreCalling, workspace: String) async throws {
        do {
            let detail = try await session.call(
                .tasksGet, IPC.GetTaskParams(workspaceID: workspace, id: id), as: IPC.TaskDetail.self,
                timeout: IPC.defaultTimeout)
            upsert(detail.task.summary, reviewAuthoritative: true)
            storeDetails(detail.task)
            references[id] = TaskReferences(detail)
        } catch let error as CallError where error.code == .notFound {
            leave(id, title: tasks[id]?.title, deleted: true)
        }
    }

    /// Records a task as the core returned it; it is shown while it is
    /// working, with the user's changes that wait in the outbox. An older
    /// revision than the one seen is ignored.
    func upsert(_ incoming: IPC.TaskSummary, reviewAuthoritative: Bool = false) {
        var task = incoming
        if !reviewAuthoritative, task.isWorking {
            task.reviewAt = task.reviewAt ?? tasks[task.id]?.reviewAt
        }
        if let known = revisions[task.id], known > task.revision { return }
        revisions[task.id] = task.revision
        let lifecycle = pendingLifecycle(task.id)
        let reopening = lifecycle == .reopening
        if task.status == .completed { completedForUndo[task.id] = task }
        if task.status == .canceled, canceledForUndo[task.id] != nil { canceledForUndo[task.id] = task }
        if shelvedForUndo[task.id] != nil { shelvedForUndo[task.id] = task }
        // A task the user canceled, archived or deleted stays hidden until
        // the core says so.
        guard lifecycle != .canceling else {
            if task.isWorking { canceledForUndo[task.id] = task }
            tasks[task.id] = nil
            return
        }
        guard lifecycle != .shelving else {
            shelvedForUndo[task.id] = task
            tasks[task.id] = nil
            return
        }
        // One the user unarchived or restored shows at once, as reopening
        // does.
        let unshelving = lifecycle == .unshelving && task.status.isActive
        guard
            task.isWorking || unshelving || (reopening && task.archivedAt == nil && task.deletedAt == nil)
        else {
            if tasks[task.id] != nil, task.status == .completed { remember(completed: task) }
            leave(task.id, title: task.title, deleted: task.deletedAt != nil)
            return
        }
        departed[task.id] = nil
        // A task the user reopened shows as open until the core says so, and
        // unacknowledged edits keep showing as the user made them.
        var shown =
            task.isWorking
            ? task : unshelving ? Self.unshelved(task) : Self.asWorking(task, status: statusBeforeEnd[task.id])
        applyPending(to: &shown)
        if let question = deadlineQuestions[task.id], let before = tasks[task.id],
            !shown.deadline.isSame(as: before.deadline)
        {
            deadlineChangedElsewhere(task.id, question: question, title: shown.title)
        }
        tasks[task.id] = shown
    }

    /// Takes a task out of the list: its details are dropped, and while
    /// the app has changes of it, its title is kept for the notice an Undo
    /// of them gives.
    func leave(_ id: String, title: String?, deleted: Bool) {
        if let title, ownAdvance[id] != nil || state.outbox.contains(where: { $0.taskID == id }) {
            departed[id] = Departure(title: title, deleted: deleted)
        }
        tasks[id] = nil
        detailsCache[id] = nil
        detailsRead[id] = nil
        detailsWanted.remove(id)
        remindersCache[id] = nil
    }

    func remember(completed task: IPC.TaskSummary) {
        recentlyCompleted[task.id] = task
        let linger = completedLinger
        Task { [weak self] in
            try? await Task.sleep(for: linger)
            self?.recentlyCompleted[task.id] = nil
        }
    }

}

/// Runs operation and gives up after duration.
func withTimeout<T: Sendable>(
    _ duration: Duration, _ operation: @escaping @Sendable () async throws -> T
) async throws
    -> T
{
    try await withThrowingTaskGroup(of: T.self) { group in
        group.addTask { try await operation() }
        group.addTask {
            try await Task.sleep(for: duration)
            throw CancellationError()
        }
        defer { group.cancelAll() }
        guard let first = try await group.next() else { throw CancellationError() }
        return first
    }
}

extension TaskStore {
    func settingsSession() async throws -> any CoreCalling {
        try Task.checkCancellation()
        if let session { return session }
        return try await provider.session()
    }
}
