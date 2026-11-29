import Foundation
import TasklineKit
import Testing
import UserNotifications

/// With notifications denied, the adapter asks for nothing and posts
/// nothing, and the system would refuse a request anyway, so the in-app
/// list stays the way to see what is due (docs/notifications.md, "Native
/// macOS").
/// The fixed test identifier whose notification permission the owner
/// denied once (`make native-notifications-setup`).
private let denied = "com.stokaro.taskline.test.denied"

@MainActor
@Suite("Notification smoke, permission denied", .serialized)
struct DeniedSmokeTests {
    @Test func postsNothing() async throws {
        #expect(Bundle.main.bundleIdentifier == denied, "the tests run in another host")
        let center = UNUserNotificationCenter.current()
        let permission = await center.permission()
        try #require(
            permission == .denied,
            Comment(
                rawValue: "notifications are \(permission) for \(denied); "
                    + "run make native-notifications-setup and deny them"))

        try await SmokeCore.run { core in
            let store = core.store
            store.followsAlerts = true
            let notifications = TaskNotifications(center: center, source: store, texts: SmokeCore.texts)
            store.onAlerts = { Task { await notifications.reconcile() } }
            defer { notifications.stop() }
            notifications.register()
            let task = try await core.capture("Call the plumber")
            try #require(store.addReminder(to: task.id, at: Date().addingTimeInterval(3600)) != nil)
            await eventually("the reminder is listed", timeout: .seconds(30)) {
                store.alerts?.upcoming.contains { $0.taskID == task.id } == true
            }
            await notifications.reconcile()
            #expect(notifications.permission == .denied)
            #expect(await center.pendingNotificationRequests().isEmpty, "nothing is scheduled without permission")
            #expect(store.deliveryLedger.isEmpty, "and nothing counts as handed over")

            let content = UNMutableNotificationContent()
            content.title = "Probe"
            await #expect(throws: (any Error).self, "the system accepted a notification without permission") {
                try await center.add(UNNotificationRequest(identifier: "probe", content: content, trigger: nil))
            }
            center.removeAllPendingNotificationRequests()
        }
    }
}
