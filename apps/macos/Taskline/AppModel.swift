import AppKit
import Observation
import SwiftUI
import TasklineKit
import UserNotifications

/// The app's state across its scenes: the task store, what the main window
/// shows and the actions that move between the scenes.
@MainActor
@Observable
final class AppModel {
    static let mainWindow = "main"
    static let welcomeWindow = "welcome"
    static let settingsWindow = "settings"

    let store: TaskStore
    /// The log of the helper the app starts, when it has one.
    let coreLog: URL?
    /// Task notifications and their actions.
    let notifications: TaskNotifications
    let missingReplica: Bool
    /// The delegate of the notification center, which holds it weakly.
    let notificationDelegate: TaskNotificationDelegate
    /// The observer of the system's time events (AppModel+Reminders.swift).
    @ObservationIgnored var timeEvents: SystemEvents?
    /// Whether the app shows a Dock icon now.
    private(set) var dock = DockIconPolicy(defaults: .standard)

    /// The filter the main window shows while it shows no group.
    var filter: TaskFilter = .next
    /// The group the main window shows in place of the filter.
    var group: String?
    /// Completed, Archived or Recently Deleted, shown in place of the filter
    /// or the group.
    var shelf: Shelf?
    /// The new group or the new name the window asks for.
    var groupSheet: GroupSheet?
    /// The list the menu popover shows: Next until the user picks another,
    /// kept between runs.
    var menuList: TaskList {
        get { store.menuList }
        set { store.menuList = newValue }
    }
    /// The words typed in the menu popover's search field.
    var menuSearch = ""
    /// The selected row of the main window.
    var selection: String?
    /// Incremented to move the focus to the main window's capture field.
    private(set) var captureFocusRequest = 0
    /// Whether the main window's capture field has the focus.
    var windowCaptureFocused = false

    /// Whether the main window shows the inspector (Option+Cmd+I).
    var showsInspector = false

    /// The text of the main window's search field (Cmd+F). While it has a
    /// word, the window lists the matching tasks of every list.
    var search = ""

    /// What the main window shows, which the next launch restores.
    var windowState: WindowState {
        WindowState(filter: filter, selection: selection, group: group, shelf: shelf)
    }

    /// The list the main window shows: a filter or a group.
    var list: TaskList {
        get { shelf.map(TaskList.shelf) ?? group.map(TaskList.group) ?? .filter(filter) }
        set {
            switch newValue {
            case .filter(let shown):
                filter = shown
                group = nil
                shelf = nil
            case .group(let id):
                group = id
                shelf = nil
            case .shelf(let shown):
                shelf = shown
            }
        }
    }

    /// The task the user completed last, which Cmd+Z in the menu undoes.
    private(set) var lastCompleted: String?

    /// The quick capture panel and its global shortcut.
    @ObservationIgnored private(set) lazy var capturePanel = CapturePanelController(model: self)
    let shortcut = GlobalShortcut(.quickCapture)
    /// Open Quickly, Park and Resume.
    @ObservationIgnored private(set) lazy var context = ContextModel(model: self)

    @ObservationIgnored private var openWindow: OpenWindowAction?
    @ObservationIgnored private var openSettings: OpenSettingsAction?
    /// The object each completion's undo actions are registered for, by
    /// task, so an inline Undo can take them out of the undo manager.
    @ObservationIgnored private var undoTargets: [String: CompletionUndo] = [:]

    init(environment: [String: String] = ProcessInfo.processInfo.environment, bundle: Bundle = .main) {
        let client = IPC.ClientInfo(name: "Taskline for Mac", buildID: Self.version(of: bundle))
        do throws(CorePaths.Failure) {
            // Only the release app opens the real store by default; a Debug
            // build uses the development store, and a test build only the
            // store its environment names. The runtime directory, which the
            // data directory selects, follows.
            let environment = try CorePaths.appEnvironment(
                environment, bundleID: bundle.bundleIdentifier,
                replica: UserDefaults.standard.string(forKey: CorePaths.replicaPreference))
            let paths = try CorePaths.resolve(environment: environment)
            let log = Self.logURL(paths: paths, environment: environment)
            let helper = bundle.bundleURL.appending(path: "Contents/Helpers/taskline")
            let launcher = HelperLauncher(
                configuration: .init(helper: helper, paths: paths, environment: environment, log: log, client: client))
            store = TaskStore(provider: launcher, stateStore: AppStateStore(paths: paths))
            missingReplica = false
            coreLog = log
        } catch {
            // Without a store there is nowhere to keep a capture, so the
            // capture fields say why instead of accepting text that would
            // be lost.
            store = TaskStore(
                provider: UnavailableCore(failure: .misconfigured(error)), stateStore: nil, canCapture: false)
            missingReplica = error == .missingReplica
            coreLog = nil
        }
        let store = store
        InteractionTrace.observeCaptures(in: store)
        notifications = TaskNotifications(
            center: Self.notificationCenter(environment: environment, bundle: bundle), source: store,
            texts: Self.notificationTexts)
        notificationDelegate = TaskNotificationDelegate(notifications: notifications)
        notifications.onOpen = { [weak self] id in self?.show(taskID: id) }
        store.onNotice = { notice in Self.announce(String(localized: notice.kind.message)) }
        if let linger = TaskStore.completedLinger(environment: environment, bundleID: bundle.bundleIdentifier) {
            store.completedLinger = linger
        }
        // The main window opens as it was left (docs/ux.md §10).
        let restored = store.windowState
        filter = restored.filter
        group = restored.group
        shelf = restored.shelf
        selection = restored.selection
    }

    /// Takes the notification callbacks and registers the task category.
    /// The app delegate calls this before launching finishes, so an action
    /// that launched the app reaches it.
    func startNotifications() {
        UNUserNotificationCenter.current().delegate = notificationDelegate
        notifications.register()
        startReminders()
    }

    // MARK: Dock icon

    /// Applies the activation policy the Dock icon setting and the open
    /// windows ask for (docs/ux.md §2).
    func applyDockPolicy() {
        let wanted: NSApplication.ActivationPolicy = dock.activation == .regular ? .regular : .accessory
        if NSApp.activationPolicy() != wanted { NSApp.setActivationPolicy(wanted) }
    }

    /// The Dock icon setting, kept in the user defaults.
    func setShowsDockIcon(_ shows: Bool) {
        dock.showsDockIcon = shows
        UserDefaults.standard.set(shows, forKey: DockIconPolicy.defaultsKey)
        applyDockPolicy()
    }

    /// A window that needs the main menu opened or closed.
    /// Whether the main window is open.
    var isMainWindowOpen: Bool { dock.openWindows.contains(Self.mainWindow) }

    func windowOpened(_ id: String) {
        dock.windowOpened(id)
        applyDockPolicy()
    }

    func windowClosed(_ id: String) {
        dock.windowClosed(id)
        applyDockPolicy()
    }

    /// The version the app reports in hello, for the core's audit trail.
    private static func version(of bundle: Bundle) -> String {
        let short = bundle.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "0"
        let build = bundle.object(forInfoDictionaryKey: "CFBundleVersion") as? String ?? "0"
        return "\(short)+\(build)"
    }

    /// ~/Library/Logs/Taskline/core.log, or logs/core.log in the data
    /// directory when TASKLINE_DATA_DIR chooses one, so a scratch run keeps
    /// its log with its data.
    private static func logURL(paths: CorePaths, environment: [String: String]) -> URL {
        if environment[CorePaths.dataDirVariable] != nil {
            return URL(fileURLWithPath: paths.dataDir).appending(path: "logs/core.log")
        }
        return FileManager.default.homeDirectoryForCurrentUser.appending(path: "Library/Logs/Taskline/core.log")
    }

    /// Records the window actions of the SwiftUI environment, which the app
    /// delegate and the commands use.
    func adopt(openWindow: OpenWindowAction, openSettings: OpenSettingsAction) {
        self.openWindow = openWindow
        self.openSettings = openSettings
    }

    func showMainWindow() {
        openWindow?(id: Self.mainWindow)
        NSApp.activate()
    }

    /// The main window with the task selected, as a click on its
    /// notification asks.
    func show(taskID: String) {
        list = .filter(.all)
        selection = taskID
        showMainWindow()
    }

    /// File > New Task: the main window with the focus in its capture field.
    func newTask() {
        showMainWindow()
        captureFocusRequest += 1
    }

    func showSettings() {
        NSApp.activate()
        openSettings?()
    }

    func showWelcome() {
        openWindow?(id: Self.welcomeWindow)
        NSApp.activate()
    }

    func revealCoreLog() {
        guard let coreLog else { return }
        if FileManager.default.fileExists(atPath: coreLog.path) {
            NSWorkspace.shared.activateFileViewerSelecting([coreLog])
        } else {
            NSWorkspace.shared.open(coreLog.deletingLastPathComponent())
        }
    }

    // MARK: Commands

    var selectedTask: IPC.TaskSummary? { selection.flatMap(store.task) }

    /// Cmd+Return in the main window: saves the capture field when it has
    /// the focus and text, and selects the new task; otherwise completes the
    /// selected task (docs/ux.md §3).
    var canCommandReturn: Bool { commandReturnSaves || selectedTask != nil }

    /// Whether Cmd+Return saves the main window's capture field.
    var commandReturnSaves: Bool { windowCaptureFocused && !store.draft(.window).isEmpty }

    func commandReturn() {
        if commandReturnSaves {
            if case .queued(let id) = store.capture(from: .window, into: group) {
                showCaptured(id)
            }
            return
        }
        completeSelection()
    }

    func completeSelection() {
        guard let task = selectedTask else { return }
        complete(task.id, undoManager: NSApp.keyWindow?.undoManager)
    }

    /// Completes a task and offers Undo Complete Task, with Redo, in the
    /// undo manager of the window it was completed in, next to the inline
    /// Undo of its row (docs/ux.md §1, "Undo instead of confirmation").
    func complete(_ id: String, undoManager: UndoManager?) {
        let timing = InteractionTrace.start(.complete)
        guard let title = store.task(id)?.title, store.complete(id) else { return }
        timing?.wait(for: id)
        lastCompleted = id
        Self.announce(String(localized: "Completed “\(title)”"))
        guard let undoManager else { return }
        let target = CompletionUndo(id: id, model: self)
        undoTargets[id] = target
        undoManager.registerUndo(withTarget: target) { target in
            target.model?.reopen(target.id)
            undoManager.registerUndo(withTarget: target) { target in
                target.model?.complete(target.id, undoManager: undoManager)
            }
            undoManager.setActionName(Self.completeActionName)
        }
        undoManager.setActionName(Self.completeActionName)
    }

    /// The inline Undo of a just-completed row: Undo Complete Task, which
    /// then leaves the undo manager, so Cmd+Z does not undo it twice.
    func undoComplete(_ id: String, undoManager: UndoManager?) {
        guard store.canUndoComplete(id) else { return }
        if let target = undoTargets.removeValue(forKey: id) {
            undoManager?.removeAllActions(withTarget: target)
        }
        reopen(id)
    }

    /// Whether Cmd+Z in the menu undoes the last completion. Text typed in
    /// the menu's field takes Cmd+Z for itself.
    var canUndoLastCompletion: Bool {
        guard let lastCompleted else { return false }
        return store.draft(.menu).isEmpty && store.canUndoComplete(lastCompleted)
    }

    /// Cmd+Z in the menu, which has no Edit menu while the app is inactive.
    func undoLastCompletion() {
        guard canUndoLastCompletion, let lastCompleted else { return }
        undoComplete(lastCompleted, undoManager: NSApp.keyWindow?.undoManager)
    }

    private func reopen(_ id: String) {
        guard store.canUndoComplete(id) else { return }
        let title = store.title(of: id)
        InteractionTrace.start(.undo)?.wait(for: id)
        store.undoComplete(id)
        if lastCompleted == id { lastCompleted = nil }
        if let title { Self.announce(String(localized: "Reopened “\(title)”")) }
    }

    /// Says text to VoiceOver (docs/ux.md §9).
    static func announce(_ text: String) {
        AccessibilityNotification.Announcement(text).post()
    }

    func togglePinSelection() {
        guard let task = selectedTask else { return }
        edit(task.id, .pinned(!task.pinned), undoManager: NSApp.keyWindow?.undoManager)
    }

    // MARK: Inspector

    /// Changes a field of a task and offers its Undo, with Redo, in the
    /// undo manager of the window it was changed in, named after the
    /// change (docs/ux.md §2). An Undo never overwrites a change made
    /// elsewhere since; the store then says so in a notice.
    /// A field the user typed into passes the value the typing started
    /// from as base (``TaskStore/edit(_:_:over:)``).
    @discardableResult
    func edit(_ id: String, _ edit: TaskEdit, over base: TaskEdit? = nil, undoManager: UndoManager?) -> EditResult {
        let result = store.edit(id, edit, over: base)
        if let step = result.undo {
            registerUndo(step, of: id, name: Self.actionName(edit), undoManager: undoManager)
        }
        return result
    }

    /// The inspector's status: Completed is a completion, with its inline
    /// Undo in the row; any other status is an edit.
    func setStatus(_ status: IPC.TaskStatus, of id: String, undoManager: UndoManager?) {
        if status == .completed {
            complete(id, undoManager: undoManager)
        } else {
            edit(id, .status(status), undoManager: undoManager)
        }
    }

    /// Applies the edits the core refused because the task changed
    /// elsewhere again, on its current revision, each with its Undo.
    func reapplyConflicts(of id: String, undoManager: UndoManager?) {
        let edits = store.conflicts(of: id)
        for (edit, result) in zip(edits, store.reapplyConflicts(of: id)) {
            if let step = result.undo {
                registerUndo(step, of: id, name: Self.actionName(edit), undoManager: undoManager)
            }
        }
    }

    /// The inspector stopped showing a task: its details are dropped once
    /// the fields saved what was typed in them, unless it shows the task
    /// again by then.
    func inspectorLeft(_ id: String) {
        Task { @MainActor in
            guard !showsInspector || selection != id else { return }
            store.dropDetails(id)
        }
    }

    /// Offers the step in the undo manager. The undo is tied to its change
    /// by the step's key, and its own step becomes the redo.
    private func registerUndo(_ step: UndoStep, of id: String, name: String, undoManager: UndoManager?) {
        guard let undoManager else { return }
        // An action registered while the undo manager undoes is its redo.
        undoManager.registerUndo(withTarget: self) { model in
            if let redo = model.store.undo(step, of: id).undo {
                model.registerUndo(redo, of: id, name: name, undoManager: undoManager)
            }
        }
        undoManager.setActionName(name)
    }

    /// The name of an edit in Undo and Redo: "Undo Change Title". In
    /// Russian it reads inside "Не применять: %@" and "Повторить %@", so
    /// it is a lower-case noun phrase that both verbs take as their object.
    /// Each name has a key of its own, so a command with the same English
    /// name keeps its own Russian form.
    static func actionName(_ edit: TaskEdit) -> String {
        switch edit {
        case .title:
            String(localized: "undo.title", defaultValue: "Change Title", comment: "Undo and Redo name the change.")
        case .excerpt:
            String(localized: "undo.summary", defaultValue: "Change Summary", comment: "Undo and Redo name the change.")
        case .details:
            String(localized: "undo.details", defaultValue: "Change Details", comment: "Undo and Redo name the change.")
        case .urgency:
            String(localized: "undo.urgency", defaultValue: "Change Urgency", comment: "Undo and Redo name the change.")
        case .pinned(true):
            String(localized: "undo.pin", defaultValue: "Pin to Next", comment: "Undo and Redo name the change.")
        case .pinned(false):
            String(localized: "undo.unpin", defaultValue: "Unpin from Next", comment: "Undo and Redo name the change.")
        case .status(.canceled):
            String(localized: "undo.cancel", defaultValue: "Cancel Task", comment: "Undo and Redo name the change.")
        case .status:
            String(localized: "undo.status", defaultValue: "Change Status", comment: "Undo and Redo name the change.")
        case .deadline(let spec) where spec.kind == .noDeadline:
            String(
                localized: "undo.removeDeadline", defaultValue: "Remove Deadline",
                comment: "Undo and Redo name the change.")
        case .deadline:
            String(
                localized: "undo.deadline", defaultValue: "Change Deadline",
                comment: "Undo and Redo name the change.")
        case .group:
            String(localized: "undo.move", defaultValue: "Move Task", comment: "Undo and Redo name the change.")
        case .organization:
            String(
                localized: "undo.organization", defaultValue: "Change Organization",
                comment: "Undo and Redo name the change.")
        case .archived(true):
            String(localized: "undo.archive", defaultValue: "Archive Task", comment: "Undo and Redo name the change.")
        case .archived(false):
            String(
                localized: "undo.unarchive", defaultValue: "Unarchive Task", comment: "Undo and Redo name the change.")
        case .deleted(true):
            String(
                localized: "undo.delete", defaultValue: "Move to Recently Deleted",
                comment: "Undo and Redo name the change.")
        case .deleted(false):
            String(localized: "undo.restore", defaultValue: "Restore Task", comment: "Undo and Redo name the change.")
        }
    }

    /// The name of a completion in Undo and Redo.
    static var completeActionName: String {
        String(localized: "undo.complete", defaultValue: "Complete Task", comment: "Undo and Redo name the change.")
    }

    /// Cmd+Return in the menu: with text in its capture field, saves it and
    /// shows the task in the main window; otherwise completes the top task of
    /// the list the menu shows, Next by default, the one-step completion of
    /// docs/ux.md §8.
    func menuCommandReturn() {
        if !store.draft(.menu).isEmpty {
            if case .queued(let id) = store.capture(from: .menu) {
                list = .filter(.all)
                selection = id
                showMainWindow()
            }
            return
        }
        if let top = menuRows.first(where: { $0.state == .saved }) {
            complete(top.id, undoManager: NSApp.keyWindow?.undoManager)
        }
    }
}

/// The target of one completion's undo actions.
@MainActor
private final class CompletionUndo {
    let id: String
    weak var model: AppModel?

    init(id: String, model: AppModel) {
        self.id = id
        self.model = model
    }
}
