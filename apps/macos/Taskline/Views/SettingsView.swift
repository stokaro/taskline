import AppKit
import ServiceManagement
import SwiftUI
import TasklineKit

/// Settings: what can be set now (docs/ux.md §2, §3). The window switches
/// the app to the regular activation policy while it is open, like the
/// main window, so its menus exist also with the Dock icon hidden.
struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @State private var loginItem = SMAppService.mainApp.status
    @State private var loginProblem: String?
    @State private var sheet: Sheet?

    private enum Sheet: Identifiable {
        case inferenceKeys, notificationChannels, organizations, sourceCoverage

        var id: Self { self }
    }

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
                        if model.notifications.permission == .notDetermined {
                            // The system asks once; the person starts it.
                            Button("Allow Notifications") { Task { await model.notifications.requestPermission() } }
                                .controlSize(.small)
                                .accessibilityIdentifier("settings.notifications.allow")
                        } else {
                            Button("Open Notification Settings") { model.openNotificationSettings() }
                                .controlSize(.small)
                                .accessibilityIdentifier("settings.notifications.open")
                        }
                    }
                }
                if model.notifications.permission == .denied {
                    Text("Reminders do not alert while notifications are off. They still show in Taskline.")
                        .font(.caption)
                        .foregroundStyle(Color(.secondaryText))
                        .accessibilityIdentifier("settings.notifications.denied")
                }
                Text(
                    """
                    Closing the window keeps reminders running. After Quit, macOS may still deliver \
                    scheduled alerts. Reopen Taskline to schedule more.
                    """
                )
                .font(.caption)
                .foregroundStyle(Color(.secondaryText))
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("settings.notifications.quit")
                Button("Notification Channels…") { sheet = .notificationChannels }
                    .accessibilityIdentifier("settings.notificationChannels")
            }
            Section {
                Button("Organizations…") { sheet = .organizations }
                    .accessibilityIdentifier("settings.organizations")
                Button("AI Keys…") { sheet = .inferenceKeys }
                    .accessibilityIdentifier("settings.inferenceKeys")
                Button("Source Coverage…") { sheet = .sourceCoverage }
                    .accessibilityIdentifier("settings.sourceCoverage")
            }
            WorkspaceSection()
        }
        .formStyle(.grouped)
        .accessibilityIdentifier("settings.form")
        .frame(width: 480, height: WindowViewport.height(ideal: 700))
        .hostingViewLabel(String(localized: "Settings"))
        .accessibilityHidden(sheet != nil)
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
        .task { await model.notifications.reconcile() }
        .sheet(item: $sheet) { sheet in
            switch sheet {
            case .inferenceKeys: InferenceKeysView()
            case .notificationChannels: NotificationChannelsView()
            case .organizations: OrganizationsView()
            case .sourceCoverage: SourceCoverageView()
            }
        }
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
        switch model.notifications.permission {
        case .authorized, .provisional: "Allowed"
        case .denied: "Not allowed"
        case .notDetermined: "Not asked yet"
        case nil: "Checking…"
        }
    }
}
