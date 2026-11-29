import Darwin
import XCTest

/// The quick capture panel (docs/ux.md §3, P1-03a). The keys go to the app
/// in front, Finder, as they do when the user works in another app: the
/// global shortcut reaches Taskline through the system, and the panel
/// takes the typing without activating it.
final class CapturePanelTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// The shortcut opens the panel over another app, and Return saves one
    /// task and closes the panel; neither activates Taskline.
    @MainActor
    func testTheShortcutCapturesFromAnotherApp() throws {
        let taskline = try TestApp("panel-capture", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.app.typeKey("w", modifierFlags: .command)
        let front = taskline.bringFinderToFront()

        taskline.openPanel(from: front)
        taskline.expect("opening the panel activated Taskline", timeout: 2) { !$0.isActive }
        front.typeText("Call the bank\r")
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10), "Return did not close the panel")
        taskline.expect("saving activated Taskline", timeout: 2) { !$0.isActive }

        taskline.showWindowWithAllTasks()
        XCTAssert(taskline.rows("Call the bank").firstMatch.waitForExistence(timeout: 30), "the task was not saved")
        XCTAssertEqual(taskline.rows("Call the bank").count, 1)
        taskline.quit()
    }

    /// Escape closes the panel and keeps the draft, which is still there
    /// after a relaunch.
    @MainActor
    func testADraftSurvivesEscapeAndARelaunch() throws {
        let taskline = try TestApp("panel-draft", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.app.typeKey("w", modifierFlags: .command)
        var front = taskline.bringFinderToFront()

        taskline.openPanel(from: front)
        front.typeText("Half a thought")
        front.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10), "Escape did not close the panel")
        taskline.openPanel(from: front)
        XCTAssert(taskline.waitForValue(taskline.panelCapture, "Half a thought"), "Escape lost the draft")
        front.typeKey(.escape, modifierFlags: [])

        taskline.quit()
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.app.typeKey("w", modifierFlags: .command)
        front = taskline.bringFinderToFront()
        taskline.openPanel(from: front)
        XCTAssert(
            taskline.waitForValue(taskline.panelCapture, "Half a thought"), "the draft did not survive a relaunch")
        front.typeKey(.escape, modifierFlags: [])
        taskline.quit()
    }

    /// The core is killed right after Return: the app sends the capture
    /// again with the same key once a core serves the store, and there is
    /// exactly one task.
    @MainActor
    func testKillingTheCoreDuringASaveMakesOneTask() throws {
        let taskline = try TestApp("panel-kill", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        let cores = taskline.helperProcesses()
        XCTAssertFalse(cores.isEmpty, "the app started no core")
        taskline.app.typeKey("w", modifierFlags: .command)
        let front = taskline.bringFinderToFront()

        taskline.openPanel(from: front)
        front.typeText("Pay the rent")
        front.typeKey(.return, modifierFlags: [])
        for pid in cores { kill(pid, SIGKILL) }

        taskline.showWindowWithAllTasks()
        XCTAssert(taskline.rows("Pay the rent").firstMatch.waitForExistence(timeout: 60), "the task was not saved")
        // Long enough for a second create to arrive, were there one.
        RunLoop.current.run(until: Date.now.addingTimeInterval(5))
        XCTAssertEqual(taskline.rows("Pay the rent").count, 1)
        taskline.quit()
    }
}

extension TestApp {
    var panelCapture: XCUIElement { app.textFields["capture.panel"] }

    /// Sets ⌃⇧⌘F18 as the quick capture shortcut for the run: the user
    /// default that KeyboardShortcuts reads, as a quoted string so that the
    /// argument domain keeps it one. The tests press the key system-wide,
    /// so it is none of the candidates a user's Taskline may have taken and
    /// no common app's menu key; the UI lane also refuses to start while
    /// another Taskline runs.
    func useQuickCaptureShortcut() {
        app.launchArguments += [
            "-KeyboardShortcuts_quickCapture", #""{\"carbonKeyCode\":79,\"carbonModifiers\":4864}""#,
        ]
    }

    /// Activates Finder and waits until Taskline is no longer active.
    func bringFinderToFront() -> XCUIApplication {
        let finder = XCUIApplication(bundleIdentifier: "com.apple.finder")
        finder.activate()
        expect("Finder did not come to the front") { !$0.isActive }
        return finder
    }

    /// Presses the shortcut in front, the app in front. The panel's title
    /// field then has the keyboard focus, which is where VoiceOver starts.
    func openPanel(from front: XCUIApplication) {
        front.typeKey(.F18, modifierFlags: [.control, .shift, .command])
        XCTAssert(panelCapture.waitForExistence(timeout: 10), "the shortcut did not open the panel")
        let focused = XCTNSPredicateExpectation(
            predicate: NSPredicate(format: "hasKeyboardFocus == true"), object: panelCapture)
        XCTAssertEqual(
            XCTWaiter().wait(for: [focused], timeout: 5), .completed, "the panel's title field did not take the focus")
    }

    /// The main window through File > New Task, with All Tasks shown.
    func showWindowWithAllTasks() {
        app.activate()
        app.typeKey("n", modifierFlags: .command)
        XCTAssert(windowCapture.waitForExistence(timeout: 15), "the main window did not open")
        showAllTasks()
    }
}
