import Foundation

// Reminders, snoozes and the alert listing: the commands the person gives
// in the app, the ones a notification's actions ask for, and what the
// notification adapter reads (docs/notifications.md). Every command waits
// in the outbox with its idempotency key like any other change.
extension TaskStore: AlertSource {
    // MARK: The person's commands

    /// The caller's reminders of a task whose details a surface shows, with
    /// the changes that wait in the outbox applied; nil until they are read.
    public func reminders(of id: String) -> [IPC.Reminder]? {
        guard var list = remindersCache[id] else { return nil }
        for entry in state.outbox {
            guard case .reminder(let mutation) = entry.kind, mutation.taskID == id else { continue }
            switch mutation {
            case .create(let params):
                guard let reminder = params.reminderID, !list.contains(where: { $0.id == reminder }) else { continue }
                list.append(
                    IPC.Reminder(
                        id: reminder, revision: 0, remindAt: params.remindAt, state: .active, generation: 1,
                        bySnooze: false, createdAt: Timestamp(entry.queuedAt), updatedAt: Timestamp(entry.queuedAt),
                        occurrence: nil))
            case .update(let params):
                guard let index = list.firstIndex(where: { $0.id == params.reminderID }) else { continue }
                list[index].remindAt = params.remindAt
                list[index].bySnooze = false
                // The new time has an occurrence of its own, which the
                // core's answer brings.
                list[index].occurrence = nil
            case .delete(let params):
                list.removeAll { $0.id == params.reminderID }
            case .snooze, .endSnooze, .acknowledge:
                continue
            }
        }
        return list
    }

    /// Adds a reminder of the task at an instant and returns its ID, which
    /// the app chooses so the reminder shows at once. Nil when the task is
    /// not loaded.
    @discardableResult
    public func addReminder(to id: String, at instant: Date) -> String? {
        guard tasks[id] != nil else { return nil }
        let reminder = Self.newKey()
        let key = Self.newKey()
        let params = IPC.CreateReminderParams(
            workspaceID: "", idempotencyKey: key, id: id, reminderID: reminder, remindAt: Timestamp(instant))
        enqueue(PendingMutation(id: key, kind: .reminder(.create(params)), queuedAt: now()))
        return reminder
    }

    /// Moves a reminder of the task to another instant.
    public func moveReminder(_ reminder: String, of id: String, to instant: Date) {
        let key = Self.newKey()
        let params = IPC.UpdateReminderParams(
            workspaceID: "", idempotencyKey: key, id: id, reminderID: reminder, remindAt: Timestamp(instant))
        enqueue(PendingMutation(id: key, kind: .reminder(.update(params)), queuedAt: now()))
    }

    /// Removes a reminder of the task.
    public func removeReminder(_ reminder: String, of id: String) {
        let key = Self.newKey()
        let params = IPC.DeleteReminderParams(workspaceID: "", idempotencyKey: key, id: id, reminderID: reminder)
        enqueue(PendingMutation(id: key, kind: .reminder(.delete(params)), queuedAt: now()))
    }

    /// Snoozes the task until an instant: no alert of it comes before then,
    /// and one comes at it (docs/data-model.md §7). The task, its deadline
    /// and its urgency stay as they are.
    public func snooze(_ id: String, until: Date) {
        let key = Self.newKey()
        let params = IPC.SnoozeTaskParams(workspaceID: "", idempotencyKey: key, id: id, until: Timestamp(until))
        enqueue(PendingMutation(id: key, kind: .reminder(.snooze(params)), queuedAt: now()))
    }

    /// Ends the snoozes of the task.
    public func endSnooze(_ id: String) {
        let key = Self.newKey()
        let params = IPC.EndSnoozeParams(workspaceID: "", idempotencyKey: key, id: id)
        enqueue(PendingMutation(id: key, kind: .reminder(.endSnooze(params)), queuedAt: now()))
    }

    /// When the snooze of the task ends, by the alert listing: the earliest
    /// snoozed alert of it; nil when none is snoozed.
    public func snoozedUntil(_ id: String) -> Date? {
        if shownShelf == .snoozed, let loaded = shelves[.snoozed] {
            guard let end = loaded.first(where: { $0.id == id })?.snoozedUntil?.date, end > now() else { return nil }
            return end
        }
        guard let alerts else { return nil }
        return (alerts.due + alerts.upcoming).filter { $0.taskID == id && $0.state == .snoozed }
            .map(\.alertAt.date).min()
    }

    // MARK: The notification adapter

    public var deliveryLedger: DeliveryLedger {
        get { state.deliveries }
        set {
            guard state.deliveries != newValue else { return }
            state.deliveries = newValue
            persist()
        }
    }

    public var answeredOccurrences: Set<String> { Set(state.outbox.compactMap(\.answeredOccurrence)) }

    public var leavingTasks: Set<String> {
        Set(state.outbox.filter(\.endsAlerts).map(\.taskID))
    }

    public func refreshAlerts() {
        alertsStale = true
        poke()
    }

    public func refreshAfterWake() {
        // A queued callback can run before the fresh listing arrives.
        alerts = nil
        refreshAlerts()
    }

    /// A notification's Complete: it names the occurrence in place of a
    /// revision, so an edit made since does not refuse it, and a reopen made
    /// since makes it stale (docs/data-model.md §7). The task need not be
    /// loaded: the action can launch the app before the first list. The
    /// system delivering the response twice sends one command, by its key.
    public func completeFromAlert(_ alert: AlertRef, key: String) {
        guard !isQueued(key), pendingLifecycle(alert.taskID) != .completing else { return }
        if let task = tasks[alert.taskID] { statusBeforeEnd[alert.taskID] = task.status }
        let params = IPC.CompleteTaskParams(
            workspaceID: "", idempotencyKey: key, id: alert.taskID, expectedRevision: nil,
            occurrenceID: alert.occurrenceID, generation: alert.generation)
        enqueue(
            PendingMutation(id: key, kind: .complete(params), queuedAt: now(), origin: Self.notificationOrigin))
    }

    /// A notification's Snooze: only its occurrence moves.
    public func snooze(_ alert: AlertRef, until: Date, key: String) {
        guard !isQueued(key) else { return }
        let params = IPC.SnoozeTaskParams(
            workspaceID: "", idempotencyKey: key, id: alert.taskID, until: Timestamp(until),
            occurrenceID: alert.occurrenceID, generation: alert.generation)
        enqueue(
            PendingMutation(
                id: key, kind: .reminder(.snooze(params)), queuedAt: now(), origin: Self.notificationOrigin))
    }

    /// Records that the person saw the alert: they clicked or closed its
    /// notification.
    public func acknowledge(_ alert: AlertRef, key: String) {
        guard !isQueued(key) else { return }
        let params = IPC.AcknowledgeReminderParams(
            workspaceID: "", idempotencyKey: key, id: alert.taskID, occurrenceID: alert.occurrenceID,
            generation: alert.generation)
        enqueue(
            PendingMutation(
                id: key, kind: .reminder(.acknowledge(params)), queuedAt: now(), origin: Self.notificationOrigin))
    }

    private func isQueued(_ key: String) -> Bool { state.outbox.contains { $0.id == key } }

    // MARK: Sync

    /// Lists the caller's open alerts when the listing is out of date. A
    /// core without alerts.list, as an older one met during a handoff, is
    /// not asked.
    func loadAlerts(_ session: any CoreCalling) async throws {
        guard followsAlerts || shownShelf == .snoozed, alertsStale,
            session.hello.methods.contains(IPC.Method.alertsList.rawValue)
        else {
            return
        }
        let workspace = try workspace(session)
        // A refresh asked for while the call runs marks the listing stale
        // again, and the next pass reads it once more.
        alertsStale = false
        do {
            let listing = try await session.call(
                .alertsList, IPC.ListAlertsParams(workspaceID: workspace), as: IPC.ListAlertsResult.self,
                timeout: IPC.defaultTimeout)
            // A wake or another refresh invalidated the in-flight response.
            guard !alertsStale else { return }
            alerts = listing
        } catch {
            alertsStale = true
            throw error
        }
        onAlerts?()
    }

    func send(_ mutation: ReminderMutation, _ session: any CoreCalling) async throws -> IPC.MutationResult {
        let timeout = IPC.defaultTimeout
        let method = mutation.method
        switch mutation {
        case .snooze(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .endSnooze(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .acknowledge(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .create(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .update(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .delete(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        }
    }

    /// The core refused a command on reminders or an action of a
    /// notification. The task is read again, which also finds one that is
    /// gone, and the alerts are listed again. An action of a notification
    /// gets no notice: the alert it answered is gone or out of date, or its
    /// snooze ended while the command waited, and then the listing brings
    /// the alert back. The person's own command says why it was refused.
    func refusedAlertCommand(
        _ entry: PendingMutation, _ refusal: Refusal, session: any CoreCalling, workspace: String
    ) async {
        alertsStale = true
        let title = tasks[entry.taskID]?.title ?? ""
        try? await reload(entry.taskID, session: session, workspace: workspace)
        guard entry.origin != Self.notificationOrigin else {
            // The action did not reach the alert, so the alert is handed
            // to the system again if the listing still has it as due.
            if let occurrence = entry.answeredOccurrence {
                var ledger = deliveryLedger
                ledger.forget(occurrence: occurrence)
                deliveryLedger = ledger
            }
            return
        }
        notices.append(Notice(id: UUID(), kind: .refused(title: title, message: refusal.message)))
    }
}

extension PendingMutation {
    /// Whether the change is a command on reminders or an action of a
    /// notification, which name no revision of the task.
    var isAlertCommand: Bool {
        if case .reminder = kind { return true }
        return answeredOccurrence != nil
    }

    /// Whether the change takes the task out of the alertable state, which
    /// cancels its alerts (docs/data-model.md §4).
    var endsAlerts: Bool {
        switch kind {
        case .complete: true
        case .change(let command, _): command == .cancel || command == .archive || command == .delete
        case .create, .reopen, .update, .setStatus, .move, .group, .reminder, .assign, .reference: false
        }
    }
}
