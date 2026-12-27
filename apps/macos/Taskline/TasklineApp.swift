import AppIntents
import AppKit
import SwiftUI
import TasklineKit

@main
struct TasklineApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate

    var body: some Scene {
        let model = delegate.model
        Window("Taskline", id: AppModel.mainWindow) {
            MainWindow()
                .environment(model)
                .environment(model.store)
        }
        .defaultSize(WindowSize.current)
        .defaultLaunchBehavior(model.store.welcomeShown ? .presented : .suppressed)
        .commands {
            TaskCommands(model: model)
            ContextCommands(model: model)
        }

        Window("Welcome to Taskline", id: AppModel.welcomeWindow) {
            WelcomeView()
                .environment(model)
                .environment(model.store)
        }
        .windowResizability(.contentSize)
        .windowStyle(.hiddenTitleBar)
        .defaultPosition(.center)
        .defaultLaunchBehavior(model.store.welcomeShown ? .suppressed : .presented)
        .restorationBehavior(.disabled)

        Settings {
            SettingsView()
                .environment(model)
                .environment(model.store)
        }

        MenuBarExtra {
            MenuContent()
                .environment(model)
                .environment(model.store)
        } label: {
            MenuBarLabel(model: model)
        }
        .menuBarExtraStyle(.window)
    }
}

/// Fits fixed-width windows on displays where system chrome leaves less room.
@MainActor
enum WindowViewport {
    static func height(ideal: CGFloat) -> CGFloat {
        guard let screen = NSScreen.main else { return ideal }
        return min(ideal, max(1, screen.visibleFrame.height - 48))
    }
}

/// The menu bar item, with the current context's title when Settings asks
/// for it, cut to a fixed width (docs/ux.md §2). It also hands the window
/// actions to the model: the item exists from launch on, before any window.
private struct MenuBarLabel: View {
    let model: AppModel
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings

    var body: some View {
        HStack(spacing: 4) {
            Image(systemName: "checklist")
                .accessibilityLabel(Text("Taskline"))
            if model.context.showsInMenuBar, let current = model.store.currentContext {
                Text(MenuBarText.truncated(current.displayTitle, width: Self.width))
            }
        }
        .onAppear { model.adopt(openWindow: openWindow, openSettings: openSettings) }
    }

    /// The width of text in the menu bar's font.
    private static func width(_ text: String) -> Double {
        NSAttributedString(string: text, attributes: [.font: NSFont.menuBarFont(ofSize: 0)]).size().width
    }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    let model = AppModel()
    private var quitting = false
    private lazy var services = ServicesProvider(model: model)

    /// Hands the store to the App Intents (Intents/TaskIntents.swift) as
    /// early as the app starts: the system may launch the app to run one.
    override init() {
        super.init()
        let store = model.store
        AppDependencyManager.shared.add(dependency: store)
    }

    /// Takes the notification callbacks before launching finishes, so a
    /// notification action that launched the app reaches it, and applies
    /// the Dock icon setting before any window shows.
    func applicationWillFinishLaunching(_ notification: Notification) {
        // The system guesses which fields take a contact or a code and
        // hangs a list of suggestions below them. It guessed Open Quickly's
        // search field at times: the list was empty, and it took the Escape
        // that closes the panel. No field of Taskline wants a guess; one
        // that takes a contact says so (textContentType).
        UserDefaults.standard.register(defaults: ["NSAutoFillHeuristicControllerEnabled": false])
        model.startNotifications()
        model.applyDockPolicy()
        Metrics.start(
            clicksElsewhere: MenuTiming.watchesClicksElsewhere(
                environment: ProcessInfo.processInfo.environment, bundleID: Bundle.main.bundleIdentifier))
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        model.store.start()
        model.shortcut.start { [model] in model.capturePanel.toggle() }
        model.context.shortcut.start { [model] in model.context.switcher.toggle() }
        NSApp.servicesProvider = services
        NSUpdateDynamicServices()
    }

    /// Anyone can invoke a URL scheme. Show the complete proposed link
    /// before touching the draft, even when the app is already running.
    func application(_ application: NSApplication, open urls: [URL]) {
        guard urls.count == 1, let request = urls.first, let appID = Bundle.main.bundleIdentifier,
            let page = SharedPage.read(request, appID: appID)
        else { return }
        let alert = NSAlert()
        alert.messageText = String(localized: "Add Link to Quick Capture?")
        alert.informativeText = page.absoluteString
        alert.addButton(withTitle: String(localized: "Add Link"))
        alert.addButton(withTitle: String(localized: "Cancel"))
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        model.store.sharePage(page)
        model.capturePanel.show()
    }

    /// Opening the app again from the Finder, Spotlight or the Dock shows
    /// the main window, so Taskline stays reachable when the system hides
    /// its menu bar item (docs/ux.md §2).
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows: Bool) -> Bool {
        guard !hasVisibleWindows else { return true }
        model.showMainWindow()
        return false
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

    /// Sends what is queued, briefly, and stops the core the app started
    /// before the app exits.
    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        guard !quitting else { return .terminateLater }
        quitting = true
        let store = model.store
        model.stopReminders()
        Task {
            await store.prepareForQuit()
            sender.reply(toApplicationShouldTerminate: true)
        }
        return .terminateLater
    }
}
