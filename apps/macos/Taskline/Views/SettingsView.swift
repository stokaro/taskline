import AppKit
import ServiceManagement
import SwiftUI
import TasklineKit
import UserNotifications

/// Settings: what can be set now (docs/ux.md §2, §3). The window switches
/// the app to the regular activation policy while it is open, like the
/// main window, so its menus exist also with the Dock icon hidden.
struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @State private var loginItem = SMAppService.mainApp.status
    @State private var loginProblem: String?
    @State private var notifications: UNAuthorizationStatus?

    var body: some View {
        Form {
            Section {
                GlobalShortcutSetting(kind: .quickCapture)
                GlobalShortcutSetting(kind: .openQuickly)
            }
            Section {
                Toggle("Show Current Context in Menu Bar", isOn: showsContext)
                    .accessibilityIdentifier("settings.contextInMenuBar")
                Text("The title of what you resumed last, shortened to fit.")
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
            }
            Section {
                Toggle("Show Dock Icon", isOn: dockIcon)
                    .accessibilityIdentifier("settings.dockIcon")
                Text("Without it, Taskline is in the menu bar. The main window and Settings show the icon while open.")
                    .font(.caption)
                    .foregroundStyle(Color(.secondaryText))
                Toggle("Open at Login", isOn: openAtLogin)
                    .accessibilityIdentifier("settings.openAtLogin")
                if loginItem == .requiresApproval {
                    HStack {
                        Text("Allow Taskline in Login Items to open it at login.")
                            .font(.caption)
                            .foregroundStyle(Color(.secondaryText))
                        Button("Open Login Items") { SMAppService.openSystemSettingsLoginItems() }
                            .controlSize(.small)
                    }
                }
                if let loginProblem {
                    Text(loginProblem)
                        .font(.caption)
                        .foregroundStyle(Color(.alertText))
                }
            }
            Section {
                LabeledContent("Notifications:") {
                    HStack {
                        // The form would draw it in the secondary label
                        // color, which reaches only about 3:1.
                        Text(notificationStatus)
                            .foregroundStyle(Color(.secondaryText))
                            .accessibilityIdentifier("settings.notifications")
                        Button("Open Notification Settings") { openNotificationSettings() }
                            .controlSize(.small)
                    }
                }
            }
        }
        .formStyle(.grouped)
        .frame(width: 480)
        .fixedSize(horizontal: false, vertical: true)
        .hostingViewLabel(String(localized: "Settings"))
        .onAppear {
            model.windowOpened(AppModel.settingsWindow)
            NSApp.activate()
            loginItem = SMAppService.mainApp.status
            model.shortcut.refresh()
        }
        .onDisappear { model.windowClosed(AppModel.settingsWindow) }
        // The user may approve or remove the login item in System Settings
        // and come back.
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            loginItem = SMAppService.mainApp.status
        }
        .task { notifications = await UNUserNotificationCenter.current().notificationSettings().authorizationStatus }
    }

    private var showsContext: Binding<Bool> {
        Binding(get: { model.context.showsInMenuBar }, set: { model.context.showsInMenuBar = $0 })
    }

    private var dockIcon: Binding<Bool> {
        Binding(get: { model.dock.showsDockIcon }, set: { model.setShowsDockIcon($0) })
    }

    private var openAtLogin: Binding<Bool> {
        Binding(
            get: { loginItem == .enabled || loginItem == .requiresApproval },
            set: { open in
                loginProblem = nil
                do {
                    if open { try SMAppService.mainApp.register() } else { try SMAppService.mainApp.unregister() }
                } catch {
                    loginProblem = String(
                        localized: "The login item could not be changed: \(error.localizedDescription)")
                }
                loginItem = SMAppService.mainApp.status
            })
    }

    private var notificationStatus: LocalizedStringKey {
        switch notifications {
        case .authorized, .provisional, .ephemeral: "Allowed"
        case .denied: "Not allowed"
        case .notDetermined: "Not asked yet"
        case nil: "Checking…"
        @unknown default: "Unknown"
        }
    }

    private func openNotificationSettings() {
        let id = Bundle.main.bundleIdentifier ?? ""
        guard let url = URL(string: "x-apple.systempreferences:com.apple.Notifications-Settings.extension?id=\(id)")
        else { return }
        NSWorkspace.shared.open(url)
    }
}
