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
        taskline.type("Bank\r", in: front)
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10), "Return did not close the panel")
        taskline.expect("saving activated Taskline", timeout: 2) { !$0.isActive }

        taskline.showWindowWithAllTasks()
        XCTAssert(taskline.rows("Bank").firstMatch.waitForExistence(timeout: 30), "the task was not saved")
        XCTAssertEqual(taskline.rows("Bank").count, 1)
        taskline.quit()
    }

    /// Type Return into the field itself. Sending it through the Finder
    /// waits long enough for the save notice to expire before the query.
    @MainActor
    func testTheSaveNoticeNamesTheDestinationAndOffersUndo() throws {
        let taskline = try TestApp("panel-confirmation", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.app.typeKey("w", modifierFlags: .command)
        let front = taskline.bringFinderToFront()
        taskline.openPanel(from: front)

        taskline.panelCapture.typeText("Desk guide")
        taskline.panelCapture.typeKey(.return, modifierFlags: [])
        let saved = taskline.app.staticTexts.matching(identifier: "capture.savedDestination")
        let inbox = NSPredicate(format: "label == %@ OR value == %@", "Saved to Inbox", "Saved to Inbox")
        let destination = saved.matching(inbox).firstMatch
        XCTAssert(destination.waitForExistence(timeout: 10), "the panel did not confirm the destination")
        XCTAssert(taskline.app.buttons["capture.undo"].exists, "the save confirmation did not offer Undo")
        taskline.quit()
    }

    @MainActor
    func testRemindAddsACollectionChecklistWithoutCredentials() throws {
        let taskline = try TestApp("panel-remind", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        taskline.openPanel(from: taskline.bringFinderToFront())
        let remind = app.descendants(matching: .any).matching(NSPredicate(format: "label == %@", "Remind")).firstMatch
        XCTAssert(remind.waitForExistence(timeout: 10), "Quick Capture did not expose Remind")
        remind.click()
        taskline.panelCapture.click()
        taskline.panelCapture.typeText("Review the supplier plan\r")
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10))

        taskline.showWindowWithAllTasks()
        let row = taskline.rows("Review the supplier plan").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30))
        row.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(app.staticTexts["Information to Collect"].waitForExistence(timeout: 10))
        XCTAssert(app.staticTexts["Source Link"].exists)
        XCTAssert(app.staticTexts["Assignee"].exists)
        taskline.expect("all three items should be ready to collect", timeout: 10) { _ in
            app.staticTexts.matching(identifier: "To Collect").count >= 3
        }
        taskline.quit()
    }

    @MainActor
    func testGatherKeepsTheNoteWithoutConfiguredSources() throws {
        let taskline = try TestApp("panel-gather", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        taskline.openPanel(from: taskline.bringFinderToFront())
        let gather = app.descendants(matching: .any).matching(NSPredicate(format: "label == %@", "Gather")).firstMatch
        XCTAssert(gather.waitForExistence(timeout: 10), "Quick Capture did not expose Gather")
        gather.click()
        taskline.panelCapture.click()
        taskline.panelCapture.typeText("Review the launch plan\r")
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10))
        taskline.showWindowWithAllTasks()
        let row = taskline.rows("Review the launch plan").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30))
        row.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(app.staticTexts["Information to Collect"].waitForExistence(timeout: 10))
        XCTAssert(app.staticTexts["No Eligible Sources"].waitForExistence(timeout: 10))
        XCTAssert(app.buttons["Gather"].waitForExistence(timeout: 10), "Gather must allow a retry")
        XCTAssertFalse(app.buttons["Attach Evidence"].exists, "no evidence is available without sources")
        taskline.quit()
    }

    /// The shortcut Settings proposes, once taken, opens the panel over
    /// another app. The other tests set a shortcut of their own; this one
    /// registers the proposal, the first free one of
    /// AppShortcut.quickCaptureCandidates (docs/ux.md §3).
    @MainActor
    func testTheProposedShortcutOpensThePanel() throws {
        let taskline = try TestApp("panel-proposal", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        app.typeKey(",", modifierFlags: .command)
        let use = app.buttons["settings.useProposedShortcut"]
        XCTAssert(use.waitForExistence(timeout: 10), "Settings proposes no shortcut")
        // "Use ⌃⇧⌘O": the candidates differ only in the letter.
        let key = try XCTUnwrap(use.label.last.map { String($0).lowercased() }, "the proposal names no key")
        use.click()
        XCTAssert(use.waitForNonExistence(timeout: 10), "the proposal was not taken")
        app.typeKey("w", modifierFlags: .command)
        let front = taskline.bringFinderToFront()

        front.typeKey(key, modifierFlags: [.control, .shift, .command])
        XCTAssert(taskline.panelCapture.waitForExistence(timeout: 10), "the proposed shortcut did not open the panel")
        taskline.expect("opening the panel activated Taskline", timeout: 2) { !$0.isActive }
        front.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10), "Escape did not close the panel")

        // The test app keeps the shortcut in its defaults: Delete in the
        // recorder clears it, and Settings proposes it again. The recorder
        // keeps recording until Escape, and would take Cmd+W as a shortcut.
        app.activate()
        app.typeKey(",", modifierFlags: .command)
        let recorder = app.descendants(matching: .any)["settings.quickCaptureShortcut"]
        XCTAssert(recorder.waitForExistence(timeout: 10), "Cmd+, did not open Settings")
        recorder.click()
        app.typeKey(.delete, modifierFlags: [])
        XCTAssert(use.waitForExistence(timeout: 10), "Delete did not clear the shortcut")
        app.typeKey(.escape, modifierFlags: [])
        app.typeKey("w", modifierFlags: .command)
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
        taskline.type("Idea", in: front)
        front.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10), "Escape did not close the panel")
        taskline.openPanel(from: front)
        XCTAssert(taskline.waitForValue(taskline.panelCapture, "Idea"), "Escape lost the draft")
        front.typeKey(.escape, modifierFlags: [])

        taskline.quit()
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.app.typeKey("w", modifierFlags: .command)
        front = taskline.bringFinderToFront()
        taskline.openPanel(from: front)
        XCTAssert(taskline.waitForValue(taskline.panelCapture, "Idea"), "the draft did not survive a relaunch")
        front.typeKey(.escape, modifierFlags: [])
        taskline.quit()
    }

    /// The core is killed right after Return: the app sends the capture
    /// again with the same key once a core serves the store, and there is
    /// exactly one task. The kill has to follow Return at once, and XCTest
    /// waits about ten seconds after each key typed through the Finder, so
    /// this test types into the panel's field itself. That activates
    /// Taskline, which this test does not check.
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
        taskline.panelCapture.typeText("Pay the rent")
        taskline.panelCapture.typeKey(.return, modifierFlags: [])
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

    /// Sets ⌃⇧⌘J as the quick capture shortcut for the run: the user
    /// default that KeyboardShortcuts reads, as a quoted string so that the
    /// argument domain keeps it one. The tests press the key system-wide,
    /// so it is none of the candidates a user's Taskline may have taken and
    /// no common app's menu key; the UI lane also refuses to start while
    /// another Taskline runs. It is a letter key: a function key that XCTest
    /// presses reaches the app in front as a plain key press and never
    /// triggers the global shortcut (macOS 27).
    func useQuickCaptureShortcut() {
        app.launchArguments += [
            "-KeyboardShortcuts_quickCapture", #""{\"carbonKeyCode\":38,\"carbonModifiers\":4864}""#,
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
        front.typeKey("j", modifierFlags: [.control, .shift, .command])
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
