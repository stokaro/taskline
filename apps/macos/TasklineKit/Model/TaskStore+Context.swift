import Foundation

// Resume notes and the current context (docs/ux.md §4): the card of a task
// or a group, park, resume, the current context and the lists Open Quickly
// shows. Park and resume go straight to the core rather than through the
// outbox: the park field stays open until the core answers, so a conflict
// can show both versions, and the text stays in the field while the core
// is away.
extension TaskStore {
    /// The most code points in a resume note (docs/data-model.md §4).
    public static let resumeNoteLimit = 1000

    /// The principal's current context, as last read.
    public var currentContext: IPC.ContextCard? { context.current }

    /// The contexts resumed last, latest first, as last read.
    public var recentContexts: [RecentContext] { context.recent }

    /// What Open Quickly lists, as last read, with the commands of the app.
    public func openQuicklySources(commands: [OpenQuicklyCommand]) -> OpenQuickly.Sources {
        OpenQuickly.Sources(
            recent: recentContexts, current: currentContext?.ref, groups: groupRows,
            tasks: { [weak self] in self?.rows(.all, matching: $0) ?? [] }, commands: commands)
    }

    /// The resume note of a task, as the app last read the task.
    public func resumeNote(of taskID: String) -> ResumeNote? { context.notes[taskID] }

    /// Reads the recent contexts again, as Open Quickly does when it opens.
    public func refreshContexts() {
        Task { await refreshContextLists() }
    }

    /// Reads the recent contexts again and waits for them, as an App Intent
    /// does before it offers them. The groups load with the tasks
    /// (TaskStore+Groups.swift).
    public func refreshContextLists() async {
        guard let session = await contextSession(), let workspace = try? workspace(session) else { return }
        if let recent = try? await shielded({ try await ContextWire.recent(session, workspace: workspace) }) {
            context.recent = recent
        }
    }

    /// The card of a task or a group, read now. A deleted target is gone.
    public func card(for ref: ContextRef) async -> Result<IPC.ContextCard, ContextFailure> {
        guard let session = await contextSession() else { return .failure(.unavailable) }
        do {
            let params = IPC.GetContextParams(
                workspaceID: try workspace(session), taskID: ref.taskID, groupID: ref.groupID)
            let result = try await shielded {
                try await session.call(.contextGet, params, as: IPC.GetContextResult.self, timeout: ContextWire.timeout)
            }
            guard let card = result.card, card.deletedAt == nil else { return .failure(.gone) }
            if card.current { context.current = card }
            if card.kind == .task {
                context.notes[card.id] = ResumeNote(
                    text: card.resumeNote ?? "", updatedAt: card.resumeUpdatedAt?.date, revision: card.revision)
            }
            return .success(card)
        } catch let error as CallError {
            return .failure(Self.contextFailure(error))
        } catch {
            return .failure(.unavailable)
        }
    }

    /// Applies a deadline that the user chose from a verified conflict.
    /// The core checks both revisions before updating its task and reminders.
    public func useSourceDeadline(_ conflict: IPC.ContextConflict) async -> ContextFailure? {
        guard let session = await contextSession() else { return .unavailable }
        let zone = tasks[conflict.taskID]?.deadline.timeZone ?? TimeZone.current.identifier
        let spec: IPC.DeadlineSpec
        if let day = conflict.sourceDueDate {
            spec = IPC.DeadlineSpec(kind: .date, date: day, timeZone: zone)
        } else if let at = conflict.sourceDueAt {
            spec = IPC.DeadlineSpec(kind: .datetime, at: at.text, timeZone: zone)
        } else {
            return .refused(String(localized: "The source has no deadline to use."))
        }
        do {
            var params = IPC.UpdateTaskParams(
                workspaceID: try workspace(session), idempotencyKey: Self.newKey(),
                id: conflict.taskID, expectedRevision: conflict.taskRevision)
            params.deadline = .set(spec)
            params.deadlineEvidence = conflict.observed
            let request = params
            _ = try await shielded {
                try await session.call(.tasksUpdate, request, as: IPC.MutationResult.self, timeout: ContextWire.timeout)
            }
            return nil
        } catch let error as CallError {
            let fields = error.error.data?.fields ?? []
            if error.code == .revisionConflict || fields.contains(where: { $0.field == "deadline_evidence" }) {
                return .refused(
                    String(
                        localized: "The task or its source changed. Review the current deadline before using it."))
            }
            return Self.contextFailure(error)
        } catch {
            return .unavailable
        }
    }

    /// Saves the resume note of a task or a group at the revision the user
    /// started from. Nothing else of the target changes. A note that
    /// changed elsewhere since is not replaced: the outcome carries the
    /// stored one.
    public func park(_ ref: ContextRef, note: String, expectedRevision: Int64) async -> ParkOutcome {
        if let problem = BodyCheck.problem(note, limit: Self.resumeNoteLimit) { return .invalid(problem) }
        guard let session = await contextSession() else { return .failed(.unavailable) }
        do {
            let params = ContextWire.park(
                workspace: try workspace(session), key: Self.newKey(), ref: ref, revision: expectedRevision, note: note)
            let result = try await shielded {
                try await session.call(.contextPark, params, as: IPC.MutationResult.self, timeout: ContextWire.timeout)
            }
            return .saved(revision: parked(ref, result, at: expectedRevision))
        } catch let error as CallError where error.code == .revisionConflict {
            switch await card(for: ref) {
            case .success(let card): return .conflict(stored: card.resumeNote ?? "", revision: card.revision)
            case .failure(let failure): return .failed(failure)
            }
        } catch let error as CallError {
            return .failed(Self.contextFailure(error))
        } catch {
            return .failed(.unavailable)
        }
    }

    /// Makes a task or a group the current context and returns nil, or why
    /// it did not. Nothing in the target changes; a completed or archived
    /// one can be resumed.
    public func resume(_ ref: ContextRef) async -> ContextFailure? {
        guard let session = await contextSession() else { return .unavailable }
        do {
            let params = IPC.ResumeContextParams(
                workspaceID: try workspace(session), idempotencyKey: Self.newKey(), taskID: ref.taskID,
                groupID: ref.groupID)
            _ = try await shielded {
                try await session.call(
                    .contextResume, params, as: IPC.MutationResult.self, timeout: ContextWire.timeout)
            }
        } catch let error as CallError {
            return Self.contextFailure(error)
        } catch {
            return .unavailable
        }
        // The menu and Open Quickly show the new current context at once.
        try? await refreshCurrentContext(session)
        await refreshContextLists()
        return nil
    }

    /// Reads the current context now, as an App Intent does before it
    /// parks it: the app may have started for the intent and not read it
    /// yet.
    public func readCurrentContext() async -> Result<IPC.ContextCard?, ContextFailure> {
        guard let session = await contextSession() else { return .failure(.unavailable) }
        do {
            try await refreshCurrentContext(session)
            return .success(context.current)
        } catch let error as CallError {
            return .failure(Self.contextFailure(error))
        } catch {
            return .failure(.unavailable)
        }
    }

    // MARK: Store internals

    /// Reads the current context; the sync loop calls it after connecting
    /// and when the change feed touched it. A failed read is not repeated
    /// until the next change, so a core that refuses it is not asked on
    /// every sync.
    func refreshCurrentContext(_ session: any CoreCalling) async throws {
        context.currentStale = false
        let params = IPC.GetContextParams(workspaceID: try workspace(session))
        let result = try await shielded {
            try await session.call(.contextGet, params, as: IPC.GetContextResult.self, timeout: ContextWire.timeout)
        }
        context.current = result.card
    }

    /// Marks the current context for reading again when a page of the
    /// change feed holds it or its target.
    func noteContextChanges(_ changes: [IPC.Change]) {
        let target = context.current?.id
        if changes.contains(where: { $0.kind == "current_context" || $0.id == target }) {
            context.currentStale = true
        }
    }

    /// Records the resume note of a task the core returned.
    func recordNote(_ task: IPC.Task) {
        context.notes[task.summary.id] = ResumeNote(
            text: task.resumeNote ?? "", updatedAt: task.resumeUpdatedAt?.date, revision: task.summary.revision)
    }

    /// Records what a park left: the task, its note, and the revision it
    /// moved to as one of the app's own changes, so a change queued at the
    /// revision the park started from follows it instead of failing as a
    /// conflict.
    private func parked(_ ref: ContextRef, _ result: IPC.MutationResult, at sent: Int64) -> Int64 {
        let after = result.affected.first { $0.id == ref.id }?.revision ?? sent
        if let task = result.task {
            upsert(task.summary)
            storeDetails(task)
        }
        if ref.kind == .task, after != sent {
            var chain =
                ownAdvance[ref.id].flatMap { $0.to == sent ? $0 : nil } ?? OwnChain(from: [], to: sent, left: [:])
            chain.from.insert(sent)
            chain.to = after
            ownAdvance[ref.id] = chain
        }
        if context.current?.ref == ref {
            context.currentStale = true
            poke()
        }
        return after
    }

    /// A session for a context request: the store's own, or the one it
    /// opens within timeout, since a request counts as a reason to connect.
    func contextSession(timeout: Duration = .seconds(3)) async -> (any CoreCalling)? {
        if let session, !session.isBroken, connection == .connected { return session }
        context.waiting += 1
        defer { context.waiting -= 1 }
        poke()
        let clock = ContinuousClock()
        let deadline = clock.now + timeout
        while clock.now < deadline {
            try? await Task.sleep(for: .milliseconds(20))
            if let session, !session.isBroken, connection == .connected { return session }
        }
        return nil
    }

    /// Runs a call of the core in a task of its own. Cancelling the caller,
    /// as SwiftUI does with the task of a view that goes away, must not
    /// reach the call: a cancelled call closes the session's connection.
    func shielded<T: Sendable>(_ call: @escaping @Sendable () async throws -> T) async throws -> T {
        try await Task { try await call() }.value
    }

    static func contextFailure(_ error: CallError) -> ContextFailure {
        if error.code == .notFound { return .gone }
        if error.isRetryable || error.code == .temporarilyUnavailable { return .unavailable }
        return .refused(error.error.message)
    }
}
