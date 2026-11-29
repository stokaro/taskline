import AppKit
import UserNotifications

// The host of the notification smoke tests (Config/NotificationHost.xcconfig).
// Run by Xcode, it only runs the app loop the injected tests need. With
// --request-permission FILE it asks for notification permission once, as
// `make native-notifications-setup` does, and with --report-permission
// FILE it only reads it, as the lane does before it runs the tests. Both
// write the permission to FILE and quit.

let arguments = CommandLine.arguments
let app = NSApplication.shared
app.setActivationPolicy(.accessory)

/// The option's file argument, if the option was given.
func file(after option: String) -> String? {
    guard let index = arguments.firstIndex(of: option), index + 1 < arguments.count else { return nil }
    return arguments[index + 1]
}

func name(of status: UNAuthorizationStatus) -> String {
    switch status {
    case .authorized: "authorized"
    case .denied: "denied"
    case .provisional: "provisional"
    case .notDetermined: "notDetermined"
    @unknown default: "unknown"
    }
}

if let report = file(after: "--request-permission") ?? file(after: "--report-permission") {
    let request = arguments.contains("--request-permission")
    Task { @MainActor in
        let center = UNUserNotificationCenter.current()
        if request {
            // The answer is what the owner chose; an error means the system
            // did not ask, and the status below says why.
            _ = try? await center.requestAuthorization(options: [.alert, .sound])
        }
        let status = await center.notificationSettings().authorizationStatus
        try? (name(of: status) + "\n").write(toFile: report, atomically: true, encoding: .utf8)
        app.terminate(nil)
    }
}

app.run()
