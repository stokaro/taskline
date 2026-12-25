import AppKit
import SwiftUI
import TasklineKit

/// The Open Quickly panel (docs/ux.md §3): the context switcher and the
/// command palette. Like the capture panel it takes the keyboard without
/// activating the app, so the activation policy does not change, and it
/// handles its own Command keys, which the main menu does not get while
/// the app is inactive. Return, the arrows and Escape reach it from its
/// search field.
final class OpenQuicklyPanel: NSPanel {
    static let contentWidth: CGFloat = 560

    /// Cmd+R, Cmd+L, and Cmd+1 to Cmd+5 with the index of the recent context.
    var onResume: () -> Void = {}
    var onPark: () -> Void = {}
    var onRecent: (Int) -> Void = { _ in }
    var onEscape: () -> Void = {}

    private static let editing: [(AppShortcut, Selector)] = [
        (.switcherCut, #selector(NSText.cut(_:))), (.switcherCopy, #selector(NSText.copy(_:))),
        (.switcherPaste, #selector(NSText.paste(_:))), (.switcherSelectAll, #selector(NSText.selectAll(_:))),
        (.switcherUndo, Selector(("undo:"))), (.switcherRedo, Selector(("redo:"))),
    ]

    init() {
        super.init(
            contentRect: NSRect(x: 0, y: 0, width: Self.contentWidth, height: 120),
            styleMask: [.nonactivatingPanel, .titled, .closable, .utilityWindow, .fullSizeContentView],
            backing: .buffered, defer: true)
        title = String(localized: "Open Quickly")
        titlebarAppearsTransparent = true
        isFloatingPanel = true
        level = .floating
        hidesOnDeactivate = false
        isReleasedWhenClosed = false
        isMovableByWindowBackground = true
        collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .transient, .ignoresCycle]
        setAccessibilityIdentifier("openQuickly.panel")
    }

    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }

    /// A change of height keeps the top edge where it is: the hosting view
    /// resizes the panel when the list grows or a card replaces it, and
    /// AppKit would keep the bottom edge and move the search field. A move
    /// keeps its size and passes unchanged.
    override func setFrame(_ frameRect: NSRect, display flag: Bool) {
        var target = frameRect
        if isVisible, target.height != frame.height, target.minY == frame.minY {
            target.origin.y = frame.maxY - target.height
        }
        super.setFrame(target, display: flag)
    }

    override func cancelOperation(_ sender: Any?) { onEscape() }

    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        let layout = KeyboardLayout.current
        if AppShortcut.switcherResume.combo.matches(event, on: layout) {
            onResume()
            return true
        }
        if AppShortcut.switcherPark.combo.matches(event, on: layout) {
            onPark()
            return true
        }
        if let index = AppShortcut.switcherRecent.firstIndex(where: { $0.combo.matches(event, on: layout) }) {
            onRecent(index)
            return true
        }
        if let action = Self.editing.first(where: { $0.0.combo.matches(event, on: layout) })?.1 {
            return NSApp.sendAction(action, to: nil, from: self)
        }
        return super.performKeyEquivalent(with: event)
    }
}

/// Shows Open Quickly and runs what its keys ask for. The panel is made
/// once and kept, as the capture panel is.
@MainActor
@Observable
final class OpenQuicklyController {
    let list = OpenQuicklyModel()
    /// Raised to move the focus to the search field.
    private(set) var focusRequest = 0
    private(set) var isShown = false
    /// The card in the panel, once the core answered.
    private(set) var card: ContextCardContent?
    /// What went wrong with the card or its last command.
    private(set) var problem: String?
    /// The park field of the card, while it is open.
    private(set) var parkEditor: ParkEditor?
    /// Whether the card takes long enough for the panel to say so.
    private var isCardLate = false
    /// How long the list stays for a card that has not come.
    private static let cardPatience: Duration = .milliseconds(200)

    private var excludedTaskLinks: Set<String>?
    @ObservationIgnored private var onChooseTask: ((ContextEntry) -> Void)?
    @ObservationIgnored private var panel: OpenQuicklyPanel?
    @ObservationIgnored private var closeObserver: (any NSObjectProtocol)?
    @ObservationIgnored private var cardRequest = 0
    @ObservationIgnored private unowned let model: AppModel

    init(model: AppModel) {
        self.model = model
    }

    private var store: TaskStore { model.store }

    var isChoosingTask: Bool { excludedTaskLinks != nil }

    func chooseTask(excluding ids: Set<String>, onChoose: @escaping (ContextEntry) -> Void) {
        excludedTaskLinks = ids
        onChooseTask = onChoose
        if isShown {
            list.query = ""
            parkEditor = nil
            backToList()
        }
        show()
    }

    /// The target of the card mode, if the panel shows a card.
    var cardRef: ContextRef? {
        if case .card(let ref, _) = list.mode { return ref }
        return nil
    }

    /// Whether the card, or what became of it, takes the place of the list.
    /// The core answers within a few milliseconds, so the list stays until
    /// then: a notice in between would only flash by, and laying it out
    /// would hold up the card.
    var showsCard: Bool { cardRef != nil && (card != nil || problem != nil || isCardLate) }

    /// Shift+Cmd+O and the global shortcut: opens the panel with an empty
    /// query, or closes it when it is the key window.
    func toggle() {
        if let panel, panel.isKeyWindow {
            panel.close()
        } else {
            show()
        }
    }

    func show() {
        let panel = self.panel ?? makePanel()
        if !isShown {
            list.query = ""
            list.mode = .list
            card = nil
            problem = nil
            parkEditor = nil
            position(panel)
        }
        store.setVisible(.switcher, true)
        store.refreshContexts()
        refresh(queryChanged: true)
        isShown = true
        focusRequest += 1
        panel.makeKeyAndOrderFront(nil)
    }

    func close() {
        panel?.close()
    }

    /// Lists the rows for the query again; the selection stays on its row
    /// unless the query changed.
    func refresh(queryChanged: Bool) {
        let items = OpenQuickly.items(
            query: list.query, in: store.openQuicklySources(commands: model.context.commands))
        let displayed =
            excludedTaskLinks.map { excluded in
                items.filter { item in
                    guard let ref = item.ref, ref.kind == .task else { return false }
                    return !excluded.contains(ref.id)
                }
            } ?? items
        list.show(displayed, queryChanged: queryChanged)
    }

    /// The search field changed: the list shows again in place of a card.
    func setQuery(_ query: String) {
        guard query != list.query else { return }
        list.query = query
        if cardRef != nil, parkEditor == nil { backToList() }
        refresh(queryChanged: true)
        Metrics.openQuicklyChanged(query) { [list] in list.items.count }
    }

    /// The arrows of the search field.
    func move(_ delta: Int) {
        guard cardRef == nil else { return }
        list.move(delta)
    }

    /// Return: the selected row's card, or its command.
    func activate() {
        guard cardRef == nil else { return }
        if let onChooseTask {
            guard case .context(let entry) = list.selectedItem, entry.ref.kind == .task else { return }
            close()
            onChooseTask(entry)
            return
        }
        switch list.activate() {
        case .showCard(let ref): showCard(ref)
        case .run(let command): model.context.run(command)
        case .resume, nil: break
        }
    }

    /// A click on a row selects it and opens it, as Return does.
    func open(_ id: String) {
        list.select(id)
        activate()
    }

    /// Cmd+R: the card's context, or the selected row's without a card.
    func resume() {
        guard !isChoosingTask else { return }
        if let card {
            resume(card.ref, title: card.title)
        } else if cardRef == nil, case .context(let entry) = list.selectedItem {
            resume(entry.ref, title: entry.title)
        }
    }

    /// Cmd+L: the park field of the card, or the selected row's card with
    /// its field.
    func park() {
        guard !isChoosingTask else { return }
        if cardRef != nil {
            startParking()
        } else if let ref = list.selectedItem?.ref {
            showCard(ref, parking: true)
        }
    }

    /// Cmd+1 to Cmd+5: the card of a recent context. Not while the park
    /// field is open, which would lose what was typed.
    func recent(_ index: Int) {
        guard !isChoosingTask, parkEditor == nil, case .showCard(let ref) = list.recent(index, in: store.recentContexts)
        else {
            return
        }
        showCard(ref)
    }

    /// Escape: closes the park field, goes back from a card to the list it
    /// came from, or closes the panel.
    func escape() {
        if parkEditor != nil {
            endParking()
        } else if case .card(_, let fromList) = list.mode, fromList {
            backToList()
        } else {
            close()
        }
    }

    /// Shows the card of ref, opening the panel first when it is closed.
    /// With parking the park field opens once the card arrived; problem is
    /// a failure to show on it.
    func showCard(_ ref: ContextRef, parking: Bool = false, problem: String? = nil) {
        endChoosingTask()
        Metrics.contextCardRequested()
        let fromList = isShown && list.mode == .list
        if !isShown { show() }
        list.mode = .card(ref, fromList: fromList)
        card = nil
        parkEditor = nil
        self.problem = problem
        cardRequest += 1
        let request = cardRequest
        isCardLate = !fromList
        if fromList {
            Task {
                try? await Task.sleep(for: Self.cardPatience)
                if request == cardRequest, card == nil { isCardLate = true }
            }
        }
        Task {
            let result = await store.card(for: ref)
            guard request == cardRequest, cardRef == ref else { return }
            switch result {
            case .success(let found):
                card = ContextCardContent(found)
                if parking { startParking() }
            case .failure(let failure):
                self.problem = ContextModel.message(failure)
            }
        }
    }

    /// Refreshes the card after an explicit conflict resolution. A request
    /// finishing after the user switched cards cannot replace the new card.
    func refreshCard(_ ref: ContextRef) async {
        guard cardRef == ref else { return }
        cardRequest += 1
        let request = cardRequest
        let result = await store.card(for: ref)
        guard request == cardRequest, cardRef == ref else { return }
        switch result {
        case .success(let found):
            problem = nil
            card = ContextCardContent(found)
        case .failure(let failure): problem = ContextModel.message(failure)
        }
    }

    /// The card's Start: the task goes In Progress.
    func start(undoManager: UndoManager?) {
        guard let card, card.canStart else { return }
        model.context.start(card.ref.id, undoManager: undoManager)
        self.card?.status = .inProgress
    }

    func startParking() {
        guard let card else { return }
        parkEditor = ParkEditor(ref: card.ref, note: card.note, revision: card.revision)
    }

    /// Closes the park field; the card shows the note as it was saved.
    func endParking() {
        if let editor = parkEditor, editor.phase == .saved {
            card?.note = editor.base
            card?.revision = editor.revision
            card?.noteUpdatedAt = .now
        }
        parkEditor = nil
        focusRequest += 1
    }

    /// Saves a note, for the park field.
    var parkAction: ParkEditor.Park {
        { [store] ref, note, revision in await store.park(ref, note: note, expectedRevision: revision) }
    }

    private func resume(_ ref: ContextRef, title: String) {
        Task {
            if let failure = await store.resume(ref) {
                problem = ContextModel.message(failure)
            } else {
                close()
                ContextModel.announce(String(localized: "Resumed “\(title)”"))
            }
        }
    }

    private func backToList() {
        list.mode = .list
        card = nil
        problem = nil
        refresh(queryChanged: false)
        focusRequest += 1
    }

    private func endChoosingTask() {
        excludedTaskLinks = nil
        onChooseTask = nil
    }

    private func makePanel() -> OpenQuicklyPanel {
        let panel = OpenQuicklyPanel()
        let content = OpenQuicklyView(controller: self)
            .environment(model)
            .environment(model.store)
        let host = NSHostingController(rootView: content)
        host.sizingOptions = [.preferredContentSize]
        panel.contentViewController = host
        panel.onResume = { [weak self] in self?.resume() }
        panel.onPark = { [weak self] in self?.park() }
        panel.onRecent = { [weak self] in self?.recent($0) }
        panel.onEscape = { [weak self] in self?.escape() }
        closeObserver = NotificationCenter.default.addObserver(
            forName: NSWindow.willCloseNotification, object: panel, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated {
                self?.endChoosingTask()
                self?.isShown = false
                self?.store.setVisible(.switcher, false)
            }
        }
        self.panel = panel
        return panel
    }

    /// The upper part of the screen the pointer is on, as Spotlight opens.
    /// The top edge is fixed, so a card taller than the list grows down
    /// instead of past the top of a small screen.
    private func position(_ panel: NSPanel) {
        let mouse = NSEvent.mouseLocation
        guard let screen = NSScreen.screens.first(where: { $0.frame.contains(mouse) }) ?? NSScreen.main else {
            panel.center()
            return
        }
        let visible = screen.visibleFrame
        // SwiftUI may not have measured the hosting controller on its first show.
        let width = OpenQuicklyPanel.contentWidth
        panel.setFrameTopLeftPoint(NSPoint(x: visible.midX - width / 2, y: visible.minY + visible.height * 0.85))
    }
}
