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
        store.followsAlerts = true
        store.onAlerts = { [notifications] in
            Task { await notifications.reconcile() }
        }
        notifications.onOpenDue = { [weak self] in self?.showMainWindow() }
        // After a wake, a change of the time zone, a step of the clock or a
        // new day, what is due may have changed without any command
        // (docs/notifications.md, "Native macOS").
        let workspace = NSWorkspace.shared.notificationCenter
        let events: [(NotificationCenter, Notification.Name)] = [
            (workspace, NSWorkspace.didWakeNotification),
            (.default, .NSSystemTimeZoneDidChange),
            (.default, .NSSystemClockDidChange),
            (.default, .NSCalendarDayChanged),
            // The person may have changed the permission in System Settings.
            (.default, NSApplication.didBecomeActiveNotification),
        ]
        for (center, name) in events {
            timeObservers.append(
                center.addObserver(forName: name, object: nil, queue: .main) { [weak self] _ in
                    MainActor.assumeIsolated { self?.notifications.refresh() }
                })
        }
    }

    /// Stops reconciling for an explicit Quit (docs/architecture.md,
    /// "Lifecycle"): the requests the system holds stay and may still be
    /// delivered.
    func stopReminders() {
        notifications.stop()
        for observer in timeObservers {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
            NotificationCenter.default.removeObserver(observer)
        }
        timeObservers = []
    }
}
