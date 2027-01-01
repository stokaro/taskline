import AppKit
import SwiftUI
import TasklineKit
import UserNotifications

// The app's side of reminders: the adapter's texts and its wiring to the
// store, the system events that ask for a reconcile, and the permission.
extension AppModel {
    /// The notification center the adapter talks to: the system's, or in a
    /// test build the fixed one its environment asks for.
    static func notificationCenter(environment: [String: String], bundle: Bundle) -> any NotificationCenterClient {
        FixedNotificationCenter.from(environment: environment, bundleID: bundle.bundleIdentifier)
            ?? UNUserNotificationCenter.current()
    }

    /// The texts of a notification. The four action titles are title case
    /// and say what happens without opening the app (docs/ux.md §2).
    static var notificationTexts: TaskNotifications.Texts {
        TaskNotifications.Texts(
            complete: String(localized: "Complete"),
            snooze: { preset in
                switch preset {
                case .fifteenMinutes: String(localized: "Snooze 15 Minutes")
                case .oneHour: String(localized: "Snooze 1 Hour")
                case .tomorrow: String(localized: "Snooze Until Tomorrow")
                }
            },
            reminder: String(localized: "Reminder"),
            missedTitle: { _ in String(localized: "Missed Reminders") },
            missedBody: { titles, count in
                let listed = titles.formatted(.list(type: .and, width: .narrow))
                let more = count - titles.count
                return more > 0 ? String(localized: "\(listed), and \(more) more") : listed
            })
    }

    /// Connects the adapter to the store and to the system's time events.
    /// The store then follows the alerts also while no window shows, and
    /// every listing reconciles the system's requests.
    func startReminders() {
        if missingReplica {
            Task { [notifications] in await notifications.withdrawReplicaAlerts() }
            return
        }
        store.followsAlerts = true
        store.onAlerts = { [notifications] in
            Task { await notifications.reconcile() }
        }
        notifications.onOpenDue = { [weak self] in self?.showMainWindow() }
        timeEvents = SystemEvents(Self.reminderEvents) { [notifications] name in
            // Before a sleep the pending requests go, so that the wake does
            // not show them all at once; every other event reads the
            // alerts again.
            if name == NSWorkspace.willSleepNotification {
                notifications.prepareForSleep()
            } else if name == NSWorkspace.didWakeNotification {
                notifications.wake()
            } else {
                notifications.refresh()
            }
        }
    }

    /// The system events after which what is due may have changed without
    /// any command (docs/notifications.md, "Native macOS"): a wake, a
    /// change of the time zone, a step of the clock and a new day; the app
    /// becoming active, since the person may have changed the permission in
    /// System Settings; and a sleep, before which the requests are
    /// withdrawn.
    static var reminderEvents: [(center: NotificationCenter, name: Notification.Name)] {
        let workspace = NSWorkspace.shared.notificationCenter
        return [
            (workspace, NSWorkspace.willSleepNotification),
            (workspace, NSWorkspace.didWakeNotification),
            (.default, .NSSystemTimeZoneDidChange),
            (.default, .NSSystemClockDidChange),
            (.default, .NSCalendarDayChanged),
            (.default, NSApplication.didBecomeActiveNotification),
        ]
    }

    /// Stops reconciling for an explicit Quit (docs/architecture.md,
    /// "Lifecycle"): the requests the system holds stay and may still be
    /// delivered.
    func stopReminders() {
        notifications.stop()
        timeEvents?.stop()
        timeEvents = nil
    }
}

// The person's commands on reminders. Each applies at once and can be
// undone (docs/ux.md §1): the undo runs the inverse command, and the
// inverse registers its own undo, which is the redo.
extension AppModel {
    /// The zone the app resolves presets and shows reminder times in.
    static var reminderZone: TimeZone { .current }

    /// A reminder time as text: the day and the time in the user's zone.
    static func reminderText(_ instant: Date) -> String {
        instant.formatted(
            Date.FormatStyle(date: .abbreviated, time: .shortened).weekday(.abbreviated))
    }

    @discardableResult
    func addReminder(to id: String, at instant: Date, undoManager: UndoManager?) -> String? {
        guard let reminder = store.addReminder(to: id, at: instant) else { return nil }
        Self.say(String(localized: "Reminder set for \(Self.reminderText(instant))"))
        registerUndo(named: Self.reminderAction(.add), undoManager) { model in
            model.removeReminder(reminder, of: id, at: instant, undoManager: undoManager)
        }
        return reminder
    }

    /// Removes a reminder; instant is its time, which an Undo sets again.
    func removeReminder(_ reminder: String, of id: String, at instant: Date, undoManager: UndoManager?) {
        store.removeReminder(reminder, of: id)
        Self.say(String(localized: "Reminder removed"))
        registerUndo(named: Self.reminderAction(.remove), undoManager) { model in
            model.addReminder(to: id, at: instant, undoManager: undoManager)
        }
    }

    func moveReminder(_ reminder: String, of id: String, from old: Date, to instant: Date, undoManager: UndoManager?) {
        guard old != instant else { return }
        store.moveReminder(reminder, of: id, to: instant)
        Self.say(String(localized: "Reminder set for \(Self.reminderText(instant))"))
        registerUndo(named: Self.reminderAction(.move), undoManager) { model in
            model.moveReminder(reminder, of: id, from: instant, to: old, undoManager: undoManager)
        }
    }

    /// Snoozes a task until an instant. The task, its deadline and its
    /// urgency stay; Undo ends the snooze.
    func snooze(_ id: String, until instant: Date, undoManager: UndoManager?) {
        guard store.task(id) != nil else { return }
        store.snooze(id, until: instant)
        Self.say(String(localized: "Snoozed until \(Self.reminderText(instant))"))
        registerUndo(named: Self.reminderAction(.snooze), undoManager) { model in
            model.endSnooze(id, undoManager: undoManager)
        }
    }

    func snooze(_ id: String, _ preset: SnoozePreset, undoManager: UndoManager?) {
        snooze(id, until: preset.until(from: Date(), in: Self.reminderZone), undoManager: undoManager)
    }

    func endSnooze(_ id: String, undoManager: UndoManager?) {
        let until = store.snoozedUntil(id)
        store.endSnooze(id)
        Self.say(String(localized: "Snooze ended"))
        guard let until else { return }
        registerUndo(named: Self.reminderAction(.endSnooze), undoManager) { model in
            model.snooze(id, until: until, undoManager: undoManager)
        }
    }

    /// The selected task's snooze from the Task menu.
    func snoozeSelection(_ preset: SnoozePreset) {
        guard let task = selectedTask else { return }
        snooze(task.id, preset, undoManager: NSApp.keyWindow?.undoManager)
    }

    func endSnoozeOfSelection() {
        guard let task = selectedTask else { return }
        endSnooze(task.id, undoManager: NSApp.keyWindow?.undoManager)
    }

    /// Task > Remind Tomorrow: a reminder at 09:00 on the next day.
    func remindSelectionTomorrow() {
        guard let task = selectedTask else { return }
        addReminder(
            to: task.id, at: ReminderTime.tomorrow(after: Date(), in: Self.reminderZone),
            undoManager: NSApp.keyWindow?.undoManager)
    }

    /// Shows the task of the alert that is due longest ago unanswered, for
    /// the banner's Show.
    func showDueReminder() {
        guard let alert = store.alerts?.due.last ?? store.alerts?.due.first else { return }
        show(taskID: alert.taskID)
    }

    /// Opens the page of System Settings where the person allows Taskline's
    /// notifications.
    func openNotificationSettings() {
        let id = Bundle.main.bundleIdentifier ?? ""
        guard let url = URL(string: "x-apple.systempreferences:com.apple.Notifications-Settings.extension?id=\(id)")
        else { return }
        NSWorkspace.shared.open(url)
    }

    private func registerUndo(
        named name: String, _ undoManager: UndoManager?, _ undo: @escaping @MainActor (AppModel) -> Void
    ) {
        guard let undoManager else { return }
        undoManager.registerUndo(withTarget: self) { model in undo(model) }
        undoManager.setActionName(name)
    }

    private static func say(_ text: String) {
        AccessibilityNotification.Announcement(text).post()
    }

    enum ReminderAction { case add, remove, move, snooze, endSnooze }

    /// The name of a reminder command in Undo and Redo; see actionName(_:)
    /// for the Russian form.
    static func reminderAction(_ action: ReminderAction) -> String {
        let comment: StaticString = "Undo and Redo name the change."
        return switch action {
        case .add: String(localized: "undo.addReminder", defaultValue: "Add Reminder", comment: comment)
        case .remove: String(localized: "undo.removeReminder", defaultValue: "Remove Reminder", comment: comment)
        case .move: String(localized: "undo.moveReminder", defaultValue: "Change Reminder", comment: comment)
        case .snooze: String(localized: "undo.snooze", defaultValue: "Snooze", comment: comment)
        case .endSnooze: String(localized: "undo.endSnooze", defaultValue: "End Snooze", comment: comment)
        }
    }
}
