import AppKit
import Darwin
import XCTest

/// The app under test with a store of its own. The lane builds the app with
/// the test identifier com.stokaro.taskline.test.ui and passes a
/// scratch directory below /private/tmp/taskline-ui as
/// TEST_RUNNER_TASKLINE_UI_SCRATCH; each test gets a data directory below
/// it and the runtime directory next to them, so no run sees the real
/// store, a Debug build's store, or their defaults and windows. Xcode runs
/// this runner in App Sandbox, and that tree is the one place outside its
/// container it may write (Config/UITests.entitlements).
@MainActor
final class TestApp {
    static var bundleID: String {
        ProcessInfo.processInfo.environment["TASKLINE_UI_APP_ID"] ?? "com.stokaro.taskline.test.ui"
    }

    /// Reports the failures of every test after the first TestApp.
    private static let failures: FailureReport = {
        let report = FailureReport()
        XCTestObservationCenter.shared.addTestObserver(report)
        return report
    }()

    let app = XCUIApplication()
    let data: String

    /// A store the lane leaves in seeds/ of the scratch directory
    /// (scripts/native-xcode.sh ui).
    enum Seed {
        /// That many synthetic tasks (scripts/seed-store.py).
        case tasks(Int)
        /// One task in each state that changes how a row looks: "Renew the
        /// passport" is overdue, "Pay the electricity bill" urgent and "Call
        /// the plumber" of high urgency. "Water the plants", for a test to
        /// complete, and "Book the dentist" are plain open tasks.
        case states
        /// One open task, "Water the plants", and in Inbox the proposal of
        /// a task from a source, "Fix the broken login link".
        case proposal
        case interactions
        /// The demo store of the README screenshots in a language, en or ru
        /// (scripts/seed-store.py demo).
        case demo(String)

        var directory: String {
            switch self {
            case .tasks(let count): "tasks-\(count)"
            case .states: "states"
            case .proposal: "proposal"
            case .interactions: "interactions"
            case .demo(let language): "demo-\(language)"
            }
        }
    }

    /// welcomeShown starts with the welcome window already seen, so the
    /// launch opens the main window; showsDockIcon false starts the app as
    /// an accessory (docs/ux.md §2). seed starts with a copy of a store the
    /// lane seeded. keepsCompletedRows keeps a completed row in the list
    /// for ten minutes instead of a few seconds, long enough for an
    /// accessibility audit to look at it.
    init(
        _ name: String, welcomeShown: Bool = false, showsDockIcon: Bool = true, seed: Seed? = nil,
        keepsCompletedRows: Bool = false
    ) throws {
        _ = Self.failures
        let base = try XCTUnwrap(
            ProcessInfo.processInfo.environment["TASKLINE_UI_SCRATCH"].flatMap { $0.isEmpty ? nil : $0 },
            "TASKLINE_UI_SCRATCH names no scratch directory; run the UI tests with make native-ui")
        let suffix = UUID().uuidString.prefix(6).lowercased()
        data = "\(base)/\(name)-\(suffix)/data"
        let manager = FileManager.default
        try manager.createDirectory(
            atPath: data + "/app", withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        if let seed {
            let store = "\(base)/seeds/\(seed.directory)/taskline.sqlite"
            XCTAssert(manager.fileExists(atPath: store), "no seeded store \(seed.directory); run make native-ui")
            try manager.copyItem(atPath: store, toPath: data + "/taskline.sqlite")
            try manager.setAttributes([.posixPermissions: 0o600], ofItemAtPath: data + "/taskline.sqlite")
        }
        if welcomeShown {
            let state = Data(#"{"version":1,"welcomeShown":true,"drafts":{},"outbox":[]}"#.utf8)
            XCTAssert(
                manager.createFile(
                    atPath: data + "/app/state.json", contents: state, attributes: [.posixPermissions: 0o600]))
        }
        app.launchEnvironment = ["TASKLINE_DATA_DIR": data, "TASKLINE_RUNTIME_DIR": base + "/run"]
        // The app takes the variable only under a test identifier
        // (TaskStore.completedLinger).
        if keepsCompletedRows { app.launchEnvironment["TASKLINE_COMPLETED_LINGER"] = "600" }
        app.launchArguments = [
            "-ApplePersistenceIgnoreState", "YES", "-AppleLanguages", "(en)", "-AppleLocale", "en_US",
            "-showsDockIcon", showsDockIcon ? "YES" : "NO",
        ]
    }

    // MARK: Elements

    var statusItem: XCUIElement { app.statusItems.firstMatch }
    var menuCapture: XCUIElement { app.textFields["capture.menu"] }
    var windowCapture: XCUIElement { app.textFields["capture.window"] }
    var getStarted: XCUIElement { app.buttons["welcome.start"] }

    /// The static texts that show title, in any window or the popover.
    func titles(_ title: String) -> XCUIElementQuery {
        app.staticTexts.matching(NSPredicate(format: "label == %@ OR value == %@", title, title))
    }

    /// The rows that show a task titled title.
    func rows(_ title: String) -> XCUIElementQuery {
        app.descendants(matching: .any).matching(identifier: "task.row")
            .containing(NSPredicate(format: "label == %@ OR value == %@", title, title))
    }

    /// Finds a group by the name exposed to accessibility, including a
    /// subgroup whose name is followed by its parent's name.
    func groupRow(_ name: String) -> XCUIElement {
        let prefix = name + ", in "
        return app.descendants(matching: .any).matching(identifier: "sidebar.group")
            .matching(
                NSPredicate(
                    format: "label == %@ OR value == %@ OR label BEGINSWITH %@ OR value BEGINSWITH %@",
                    name, name, prefix, prefix)
            ).firstMatch
    }

    /// Waits until the element's accessibility value is value.
    func waitForValue(_ element: XCUIElement, _ value: String, timeout: TimeInterval = 10) -> Bool {
        let expectation = XCTNSPredicateExpectation(
            predicate: NSPredicate(format: "value == %@", value), object: element)
        return XCTWaiter.wait(for: [expectation], timeout: timeout) == .completed
    }

    /// The types on the pasteboard of the last drag, which stay there after
    /// it ended, and its change count, for the message of a failed drop.
    var dragged: String {
        let board = NSPasteboard(name: .drag)
        return "\(board.changeCount): \((board.types ?? []).map(\.rawValue))"
    }

    /// Scrolls an existing control into its actual viewport on small screens.
    func reveal(_ element: XCUIElement, in container: XCUIElement, file: StaticString = #filePath, line: UInt = #line) {
        guard element.waitForExistence(timeout: 10), container.waitForExistence(timeout: 10) else {
            XCTFail("the control or its scroll container is missing", file: file, line: line)
            return
        }
        for _ in 0..<8 {
            let viewport = container.frame
            let target = element.frame
            if viewport.contains(CGPoint(x: target.midX, y: target.midY)), element.isHittable { return }
            let step = max(80, viewport.height * 0.65)
            container.scroll(byDeltaX: 0, deltaY: target.midY < viewport.midY ? step : -step)
        }
        XCTFail("the control did not scroll into view: \(element)", file: file, line: line)
    }

    func showAllTasks() {
        let all = app.descendants(matching: .any)["sidebar.all"]
        XCTAssert(all.waitForExistence(timeout: 10), "the sidebar has no All Tasks row")
        all.click()
    }

    /// Opens the menu popover with a click on the menu bar item, the way a
    /// person does (docs/quality-and-testing.md §5.2).
    func openMenu() {
        XCTAssert(statusItem.waitForExistence(timeout: 10), "no menu bar item")
        statusItem.click()
        XCTAssert(menuCapture.waitForExistence(timeout: 10), "the popover did not open")
    }

    func closeMenu() {
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(menuCapture.waitForNonExistence(timeout: 10), "Escape did not close the popover")
    }

    /// Opens the popover while front is the active app, as a click of the
    /// user does. Clicking the item's element would make XCTest activate
    /// Taskline first; a click at the item's place in front's menu bar
    /// does not. It returns once the popover's field has the focus, so
    /// keys typed in front go to the field.
    func openMenu(over front: XCUIApplication) {
        XCTAssert(front.wait(for: .runningForeground, timeout: 10), "the menu bar's app did not become active")
        let menuBar = front.menuBars.firstMatch
        XCTAssert(menuBar.waitForExistence(timeout: 10), "\(front) shows no menu bar")
        XCTAssert(statusItem.waitForExistence(timeout: 10), "no menu bar item")
        let item = statusItem.frame
        XCTAssert(
            menuBar.frame.contains(CGPoint(x: item.midX, y: item.midY)),
            "the status item is outside the visible menu bar")
        menuBar.coordinate(withNormalizedOffset: .zero)
            .withOffset(CGVector(dx: item.midX - menuBar.frame.minX, dy: item.midY - menuBar.frame.minY))
            .click()
        XCTAssert(menuCapture.waitForExistence(timeout: 10), "the popover did not open")
        let focused = XCTNSPredicateExpectation(
            predicate: NSPredicate(format: "hasKeyboardFocus == true"), object: menuCapture)
        XCTAssertEqual(
            XCTWaiter().wait(for: [focused], timeout: 5), .completed, "the popover's field did not take the focus")
    }

    /// Types text in front, one key at a time, into the popover or the
    /// capture panel, which has the keyboard focus while front stays the
    /// active app. XCTest then waits in vain for front to handle each key:
    /// typeText fails after about 30 seconds, and typeKey goes on after
    /// about ten seconds a key, so the texts are short. "\r" is Return.
    func type(_ text: String, in front: XCUIApplication) {
        for character in text {
            if character == "\r" {
                front.typeKey(.return, modifierFlags: [])
            } else {
                front.typeKey(String(character).lowercased(), modifierFlags: character.isUppercase ? .shift : [])
            }
        }
    }

    /// Presses Escape in front, which the popover takes while it is open.
    /// XCTest then waits in vain for front to handle the key, about ten
    /// seconds, before it goes on.
    func closeMenu(over front: XCUIApplication) {
        front.typeKey(.escape, modifierFlags: [])
        XCTAssert(menuCapture.waitForNonExistence(timeout: 10), "Escape did not close the popover")
    }

    // MARK: Process state

    /// The running app as AppKit sees it: its activation and Dock policy.
    var running: NSRunningApplication? {
        NSRunningApplication.runningApplications(withBundleIdentifier: Self.bundleID)
            .first { $0.bundleURL?.lastPathComponent == "Taskline.app" && !$0.isTerminated }
    }

    /// Waits until condition holds for the running app.
    func expect(
        _ description: String, timeout: TimeInterval = 10, file: StaticString = #filePath, line: UInt = #line,
        _ condition: @escaping (NSRunningApplication) -> Bool
    ) {
        let deadline = Date.now.addingTimeInterval(timeout)
        while Date.now < deadline {
            if let running, condition(running) { return }
            RunLoop.current.run(until: Date.now.addingTimeInterval(0.05))
        }
        XCTFail(description, file: file, line: line)
    }

    /// The processes that run this build's helper. A runner the sandbox
    /// keeps from listing processes fails the test, since every check of the
    /// core would otherwise pass on an empty list
    /// (Config/UITests.entitlements).
    func helperProcesses() -> [pid_t] {
        guard let bundle = running?.bundleURL ?? lastBundle else { return [] }
        lastBundle = bundle
        let helper = bundle.appending(path: "Contents/Helpers/taskline").resolvingSymlinksInPath().path
        let count = proc_listallpids(nil, 0)
        guard count > 0 else {
            XCTFail("the runner cannot list processes (errno \(errno)), so it cannot find the core")
            return []
        }
        var pids = [pid_t](repeating: 0, count: Int(count) * 2)
        let filled = proc_listallpids(&pids, Int32(pids.count * MemoryLayout<pid_t>.size))
        guard filled > 0 else {
            XCTFail("the runner counted processes but could not list them (errno \(errno)), so it cannot find the core")
            return []
        }
        return pids.prefix(Int(filled)).filter { pid in
            guard pid > 0 else { return false }
            var buffer = [CChar](repeating: 0, count: Int(MAXPATHLEN) * 4)
            let length = proc_pidpath(pid, &buffer, UInt32(buffer.count))
            guard length > 0 else { return false }
            guard let path = String(bytes: buffer.prefix(Int(length)).map { UInt8(bitPattern: $0) }, encoding: .utf8)
            else { return false }
            return URL(fileURLWithPath: path).resolvingSymlinksInPath().path == helper
        }
    }

    private var lastBundle: URL?

    /// Quits with Cmd+Q, which stops the core the app started, and waits
    /// for both to end. A core must run before: otherwise the check that
    /// Quit stopped it would pass on an empty list.
    func quit(file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertFalse(helperProcesses().isEmpty, "no core was running before Quit", file: file, line: line)
        if running?.isActive != true { app.activate() }
        app.typeKey("q", modifierFlags: .command)
        XCTAssert(app.wait(for: .notRunning, timeout: 20), "Taskline did not quit", file: file, line: line)
        let deadline = Date.now.addingTimeInterval(10)
        while !helperProcesses().isEmpty, Date.now < deadline {
            RunLoop.current.run(until: Date.now.addingTimeInterval(0.05))
        }
        XCTAssertEqual(helperProcesses(), [], "Quit left the core running", file: file, line: line)
    }

    /// Ends whatever a failed test left running.
    func finish() {
        _ = helperProcesses()
        if app.state != .notRunning { app.terminate() }
        for pid in helperProcesses() { kill(pid, SIGTERM) }
    }
}

/// Drags with the pointer. The `press` gestures are touches, which macOS has
/// only on a Touch Bar, so a drag starts with a click that is held. The move
/// is slow and ends with a pause, because the window server and a drop
/// target take the drag from the moves they see, and a runner sees few of a
/// fast one. The pause is long enough for a loaded runner: a drop that comes
/// before the target knows of the drag goes nowhere.
extension XCUICoordinate {
    @MainActor
    func drag(to target: XCUICoordinate, holding duration: TimeInterval = 0.6) {
        click(forDuration: duration, thenDragTo: target, withVelocity: .slow, thenHoldForDuration: 1.5)
    }
}

extension XCUIElement {
    @MainActor
    func drag(to target: XCUIElement) {
        let center = CGVector(dx: 0.5, dy: 0.5)
        coordinate(withNormalizedOffset: center).drag(to: target.coordinate(withNormalizedOffset: center))
    }
}
