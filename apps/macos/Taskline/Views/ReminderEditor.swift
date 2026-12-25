import SwiftUI
import TasklineKit

/// The inspector's reminders (docs/notifications.md): the task's reminders
/// with their times, a menu that adds one, and the snooze. A reminder says
/// when to alert; it never moves the deadline or the urgency. Every change
/// applies at once and can be undone.
struct ReminderEditor: View {
    let task: IPC.TaskSummary
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager
    /// What the time picker sets: a new reminder, another time for one, or
    /// the end of a snooze.
    @State private var picking: Picking?

    enum Picking: Identifiable, Equatable {
        case add
        case move(reminder: String, from: Date)
        case snooze

        var id: String {
            switch self {
            case .add: "add"
            case .move(let reminder, _): reminder
            case .snooze: "snooze"
            }
        }
    }

    var body: some View {
        Section {
            if let reminders = store.reminders(of: task.id) {
                ForEach(reminders.filter { !$0.bySnooze }, id: \.id) { reminder in
                    ReminderRow(reminder: reminder) {
                        picking = .move(reminder: reminder.id, from: reminder.remindAt.date)
                    } remove: {
                        model.removeReminder(
                            reminder.id, of: task.id, at: reminder.remindAt.date, undoManager: undoManager)
                    }
                }
                if let until = snoozedUntil(reminders) {
                    snoozed(until)
                }
            }
            // The popover belongs to this row alone: on the section, each
            // row would present its own.
            HStack {
                addMenu
                snoozeMenu
            }
            .popover(item: $picking, arrowEdge: .leading) { picking in
                ReminderTimePicker(picking: picking) { instant in
                    set(picking, to: instant)
                    self.picking = nil
                } cancel: {
                    self.picking = nil
                }
            }
        } header: {
            Text("Reminders")
        }
    }

    /// The end of the task's snooze: of a snoozed reminder, or of the
    /// one-off reminder a snooze made.
    private func snoozedUntil(_ reminders: [IPC.Reminder]) -> Date? {
        reminders.compactMap { reminder -> Date? in
            guard reminder.occurrence?.state == .snoozed else { return nil }
            return reminder.occurrence?.snoozedUntil?.date
        }
        .min()
    }

    private func snoozed(_ until: Date) -> some View {
        HStack {
            Label {
                Text("Snoozed until \(AppModel.reminderText(until))")
            } icon: {
                Image(systemName: "moon.zzz")
            }
            .accessibilityIdentifier("inspector.snoozed")
            Spacer(minLength: 8)
            Button("End Snooze") { model.endSnooze(task.id, undoManager: undoManager) }
                .controlSize(.small)
                .accessibilityIdentifier("inspector.endSnooze")
        }
    }

    private var addMenu: some View {
        PullDownMenu(
            title: String(localized: "Add Reminder"), identifier: "inspector.reminder.add",
            sections: [
                [
                    .init(String(localized: "Tomorrow")) {
                        add(ReminderTime.tomorrow(after: Date(), in: AppModel.reminderZone))
                    },
                    .init(String(localized: "In One Hour")) { add(Date().addingTimeInterval(3600)) },
                    .init(String(localized: "Next Week")) { add(Self.nextWeek()) },
                ],
                [.init(String(localized: "Custom…")) { picking = .add }],
            ]
        )
        .fixedSize()
        .help(Text("Add a reminder for this task"))
    }

    private var snoozeMenu: some View {
        PullDownMenu(
            title: String(localized: "Snooze"), identifier: "inspector.snooze",
            sections: [
                [
                    .init(String(localized: "15 Minutes")) {
                        model.snooze(task.id, .fifteenMinutes, undoManager: undoManager)
                    },
                    .init(String(localized: "1 Hour")) { model.snooze(task.id, .oneHour, undoManager: undoManager) },
                    .init(String(localized: "Until Tomorrow")) {
                        model.snooze(task.id, .tomorrow, undoManager: undoManager)
                    },
                ],
                [.init(String(localized: "Custom…")) { picking = .snooze }],
            ]
        )
        .fixedSize()
        .help(Text("No reminder of this task before the time you choose. The deadline stays."))
    }

    private func add(_ instant: Date) {
        model.addReminder(to: task.id, at: instant, undoManager: undoManager)
    }

    private func set(_ picking: Picking, to instant: Date) {
        switch picking {
        case .add:
            add(instant)
        case .move(let reminder, let from):
            model.moveReminder(reminder, of: task.id, from: from, to: instant, undoManager: undoManager)
        case .snooze:
            model.snooze(task.id, until: instant, undoManager: undoManager)
        }
    }

    /// The default hour on the seventh day after today's date in zone. The
    /// calendar counts the days, so a clock change in between does not
    /// move the day.
    static func nextWeek(after now: Date = Date(), in zone: TimeZone = AppModel.reminderZone) -> Date {
        ReminderTime.daysAhead(7, after: now, in: zone)
    }
}

/// One reminder: its time, a button that changes it and one that removes it.
private struct ReminderRow: View {
    let reminder: IPC.Reminder
    let change: () -> Void
    let remove: () -> Void

    var body: some View {
        let time = AppModel.reminderText(reminder.remindAt.date)
        HStack {
            Label {
                Text(time)
            } icon: {
                Image(systemName: "bell")
            }
            .accessibilityIdentifier("inspector.reminder")
            Spacer(minLength: 8)
            Button(action: change) {
                Image(systemName: "pencil")
            }
            .accessibilityLabel(Text("Change the reminder for \(time)"))
            .help(Text("Change the time"))
            .accessibilityIdentifier("inspector.reminder.change")
            Button(action: remove) {
                Image(systemName: "minus.circle")
            }
            .accessibilityLabel(Text("Remove the reminder for \(time)"))
            .help(Text("Remove the reminder"))
            .accessibilityIdentifier("inspector.reminder.remove")
        }
        .buttonStyle(.borderless)
    }
}

/// Picks a day, and a time when the person wants one: a day alone means
/// 09:00 on it (ReminderTime.defaultHour). Return sets it, Escape cancels.
private struct ReminderTimePicker: View {
    let picking: ReminderEditor.Picking
    let set: (Date) -> Void
    let cancel: () -> Void
    @State private var day: Date
    @State private var time: Date
    @State private var hasTime: Bool
    @State private var problem = false
    @FocusState private var confirmFocused: Bool

    init(picking: ReminderEditor.Picking, set: @escaping (Date) -> Void, cancel: @escaping () -> Void) {
        self.picking = picking
        self.set = set
        self.cancel = cancel
        let zone = AppModel.reminderZone
        var start = ReminderTime.tomorrow(after: Date(), in: zone)
        var timed = false
        if case .move(_, let from) = picking {
            start = from
            timed = WallTime(from, in: zone).hour != ReminderTime.defaultHour || WallTime(from, in: zone).minute != 0
        }
        _day = State(initialValue: start)
        _time = State(initialValue: start)
        _hasTime = State(initialValue: timed)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(title).font(.headline)
            DatePicker("Day", selection: $day, displayedComponents: .date)
                .accessibilityIdentifier("reminder.picker.day")
            Toggle("At a Time", isOn: $hasTime)
                .accessibilityIdentifier("reminder.picker.hasTime")
            if hasTime {
                DatePicker("Time", selection: $time, displayedComponents: .hourAndMinute)
                    .accessibilityIdentifier("reminder.picker.time")
            } else {
                Text("At 09:00 on that day.")
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
            }
            if problem {
                Text("Choose a time that is still ahead.")
                    .font(.caption)
                    .foregroundStyle(Color(.alertText))
                    .accessibilityIdentifier("reminder.picker.problem")
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel, action: cancel)
                    .keyboardShortcut(.cancelAction)
                Button(confirm) { commit() }
                    .keyboardShortcut(.defaultAction)
                    .focusable()
                    .focused($confirmFocused)
                    .onKeyPress(.return) {
                        commit()
                        return .handled
                    }
                    .accessibilityIdentifier("reminder.picker.set")
            }
        }
        .padding(14)
        .frame(width: 260)
        .onAppear { confirmFocused = true }
    }

    private var title: LocalizedStringKey {
        switch picking {
        case .add: "Add Reminder"
        case .move: "Change Reminder"
        case .snooze: "Snooze Until"
        }
    }

    private var confirm: LocalizedStringKey { picking == .snooze ? "Snooze" : "Set" }

    /// The chosen instant: the day with the chosen time, or with 09:00.
    private var instant: Date {
        let zone = AppModel.reminderZone
        var wall = WallTime(day, in: zone).midnight
        guard hasTime else { return ReminderTime.morning(of: wall, in: zone) }
        let clock = WallTime(time, in: zone)
        wall.hour = clock.hour
        wall.minute = clock.minute
        return ReminderTime.instant(of: wall, in: zone)
    }

    private func commit() {
        let chosen = instant
        guard chosen > Date() else {
            problem = true
            AccessibilityNotification.Announcement(String(localized: "Choose a time that is still ahead.")).post()
            return
        }
        set(chosen)
    }
}

/// What the person should know about reminders outside the inspector: a
/// reminder that is due, and notifications that are off or were never asked
/// for, each with its one action (docs/ux.md §2). It asks for permission
/// only when the person presses Allow, after a reminder or a snooze exists.
struct ReminderBanner: View {
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        let alerts = store.alerts
        let due = alerts?.due ?? []
        let hasAlerts = !due.isEmpty || alerts?.upcoming.isEmpty == false
        VStack(alignment: .leading, spacing: 6) {
            if let latest = due.first {
                line(symbol: "bell.badge", text: dueText(latest, count: Set(due.map(\.taskID)).count)) {
                    Button("Show") { model.showDueReminder() }
                        .accessibilityIdentifier("reminders.due.show")
                }
                .accessibilityIdentifier("reminders.due")
            }
            if hasAlerts, let permission = model.notifications.permission, !permission.allowsDelivery {
                if permission == .denied {
                    line(symbol: "bell.slash", text: Text("Notifications are off, so reminders show only here.")) {
                        Button("Open Settings") { model.openNotificationSettings() }
                            .accessibilityIdentifier("reminders.permission.settings")
                    }
                    .accessibilityIdentifier("reminders.denied")
                } else {
                    line(symbol: "bell", text: allowText(alerts?.upcoming.first)) {
                        Button("Allow Notifications") { Task { await model.notifications.requestPermission() } }
                            .accessibilityIdentifier("reminders.permission.allow")
                    }
                    .accessibilityIdentifier("reminders.notAsked")
                }
            }
        }
    }

    private func dueText(_ latest: IPC.Alert, count: Int) -> Text {
        count > 1 ? Text("Reminders are due. Tasks: \(count)") : Text("Reminder due: \(latest.title)")
    }

    private func allowText(_ next: IPC.Alert?) -> Text {
        guard let next else { return Text("Allow notifications to be alerted of reminders.") }
        return Text("Allow notifications to be alerted at \(AppModel.reminderText(next.alertAt.date)).")
    }

    private func line(symbol: String, text: Text, @ViewBuilder action: () -> some View) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: symbol).foregroundStyle(.secondary).accessibilityHidden(true)
            text.font(.callout)
            Spacer(minLength: 8)
            action().controlSize(.small)
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 6)
        .background(.quaternary.opacity(0.5), in: .rect(cornerRadius: 8))
        .accessibilityElement(children: .contain)
    }
}
