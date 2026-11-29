import AppKit
import Observation
import SwiftUI
import TasklineKit

/// Open Quickly, Park and Resume across the app's scenes (docs/ux.md §3,
/// §4). Park opens its field where the target shows: the inspector for the
/// selected task of the main window, the popover's current context row,
/// or the context card in Open Quickly otherwise.
@MainActor
@Observable
final class ContextModel {
    /// The global shortcut of Open Quickly. It gives way to the one of quick
    /// capture, so the first run never proposes the same key for both.
    let shortcut: GlobalShortcut
    /// The task whose inspector opens the park field when it shows.
    var inspectorParkTarget: String?
    /// Raised to open the park field of the popover's current context.
    private(set) var popoverParkRequest = 0
    /// Whether the menu bar item shows the current context's title.
    var showsInMenuBar: Bool {
        didSet { UserDefaults.standard.set(showsInMenuBar, forKey: Self.menuBarKey) }
    }

    @ObservationIgnored private(set) lazy var switcher = OpenQuicklyController(model: model)
    @ObservationIgnored private unowned let model: AppModel

    static let menuBarKey = "showsContextInMenuBar"

    init(model: AppModel) {
        self.model = model
        shortcut = GlobalShortcut(.openQuickly, after: model.shortcut)
        showsInMenuBar = UserDefaults.standard.bool(forKey: Self.menuBarKey)
    }

    private var store: TaskStore { model.store }

    /// The selected task of the main window while the window is open.
    private var selectedTask: IPC.TaskSummary? {
        model.isMainWindowOpen ? model.selectedTask : nil
    }

    /// The group the sidebar selects while the main window is open.
    private var selectedGroup: GroupRow? {
        guard model.isMainWindowOpen, case .group(let id) = model.list else { return nil }
        return store.groupRow(id).flatMap { $0.isSaving ? nil : $0 }
    }

    /// What Context > Resume acts on: the selected task, or else the
    /// selected group, with its title.
    private var selectedContext: (ref: ContextRef, title: String)? {
        if let task = selectedTask { return (.task(task.id), task.title) }
        return selectedGroup.map { (.group($0.id), $0.name) }
    }

    /// Context > Park: the selected task or group, or the current context.
    var canPark: Bool { selectedContext != nil || store.currentContext != nil }

    /// Context > Resume: the selected task or group, unless it is current
    /// already.
    var canResume: Bool {
        guard let selected = selectedContext else { return false }
        return store.currentContext?.ref != selected.ref
    }

    /// Context > Park (Cmd+L): a task in the inspector, a group or the
    /// current context on its card.
    func park() {
        if let task = selectedTask {
            parkInInspector(task.id)
        } else if let ref = selectedContext?.ref ?? store.currentContext?.ref {
            switcher.showCard(ref, parking: true)
        }
    }

    /// Park in a row's context menu: the inspector shows the task's field.
    func parkInInspector(_ taskID: String) {
        model.selection = taskID
        model.showsInspector = true
        inspectorParkTarget = taskID
    }

    /// Cmd+L in the popover: its current context row shows the field.
    func parkInPopover() {
        guard store.currentContext != nil else { return }
        popoverParkRequest += 1
    }

    /// Context > Resume (Cmd+R) on the selected task or group.
    func resumeSelection() {
        guard let selected = selectedContext else { return }
        resume(selected.ref, title: selected.title)
    }

    /// Resumes ref from the main window or a row. A failure opens the card
    /// of the target, which says what went wrong and offers Resume again.
    func resume(_ ref: ContextRef, title: String) {
        Task {
            if let failure = await store.resume(ref) {
                switcher.showCard(ref, problem: Self.message(failure))
            } else {
                Self.announce(String(localized: "Resumed “\(title)”"))
            }
        }
    }

    /// The card's Start: an open task goes In Progress, with Undo.
    func start(_ taskID: String, undoManager: UndoManager?) {
        model.setStatus(.inProgress, of: taskID, undoManager: undoManager)
    }

    /// Shows a task of a card in the main window.
    func show(taskID: String) {
        switcher.close()
        model.show(taskID: taskID)
    }

    /// Runs a command of Open Quickly by its identifier.
    func run(_ command: String) {
        switcher.close()
        switch command {
        case Command.newTask.rawValue: model.newTask()
        case Command.quickCapture.rawValue: model.capturePanel.show()
        case Command.showMainWindow.rawValue: model.showMainWindow()
        case Command.settings.rawValue: Self.openSettings()
        case Command.parkCurrent.rawValue:
            if let current = store.currentContext { switcher.showCard(current.ref, parking: true) }
        default: break
        }
    }

    /// The commands Open Quickly lists, by the titles of their menu items.
    enum Command: String, CaseIterable {
        case newTask, quickCapture, showMainWindow, settings, parkCurrent

        var item: OpenQuicklyCommand {
            switch self {
            case .newTask:
                OpenQuicklyCommand(id: rawValue, title: String(localized: "New Task"), keywords: "add create")
            case .quickCapture:
                OpenQuicklyCommand(id: rawValue, title: String(localized: "Quick Capture"), keywords: "add")
            case .showMainWindow:
                OpenQuicklyCommand(id: rawValue, title: String(localized: "Open Taskline"), keywords: "window")
            case .settings:
                OpenQuicklyCommand(id: rawValue, title: String(localized: "Settings…"), keywords: "preferences")
            case .parkCurrent:
                OpenQuicklyCommand(
                    id: rawValue, title: String(localized: "Park Current Context"), keywords: "resume note")
            }
        }
    }

    /// The commands that apply now.
    var commands: [OpenQuicklyCommand] {
        Command.allCases.filter { $0 != .parkCurrent || store.currentContext != nil }.map(\.item)
    }

    /// What a failed context request says.
    static func message(_ failure: ContextFailure) -> String {
        switch failure {
        case .unavailable: String(localized: "Taskline cannot reach its store right now.")
        case .gone: String(localized: "This item was deleted.")
        case .refused(let reason): String(localized: "Taskline refused the change: \(reason)")
        }
    }

    static func announce(_ text: String) {
        NSAccessibility.post(
            element: NSApp as Any, notification: .announcementRequested,
            userInfo: [.announcement: text, .priority: NSAccessibilityPriorityLevel.high.rawValue])
    }

    /// Settings from a panel that does not activate the app: the window
    /// needs the app in front.
    private static func openSettings() {
        NSApp.activate()
        NSApp.sendAction(Selector(("showSettingsWindow:")), to: nil, from: nil)
    }
}
