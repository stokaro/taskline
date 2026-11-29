import XCTest

/// The keyboard paths of docs/ux.md §3, without the pointer except to open
/// the menu bar popover, which has no keyboard path of its own until the
/// global shortcut arrives (P1-03).
final class KeyboardTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// In the main window: Cmd+N, type, Cmd+Return saves and selects the
    /// task, Cmd+Return completes it, and Cmd+Z brings it back.
    @MainActor
    func testCaptureCompleteAndUndoInTheWindow() throws {
        let taskline = try TestApp("keys-window", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))

        app.typeKey("n", modifierFlags: .command)
        app.typeText("Draft the report")
        app.typeKey(.return, modifierFlags: .command)
        let row = taskline.titles("Draft the report").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30), "Cmd+Return did not save and show the task")
        let complete = app.buttons["Complete “Draft the report”"]
        XCTAssert(
            complete.waitForExistence(timeout: 30) && complete.isEnabled,
            "the task was not saved, or its row cannot be completed")

        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(row.waitForNonExistence(timeout: 10), "Cmd+Return did not complete the selected task")
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(row.waitForExistence(timeout: 10), "Cmd+Z did not bring the task back")
        taskline.quit()
    }

    /// In the popover: the field has the focus, Return saves, and Escape
    /// closes the popover and keeps an unfinished draft.
    @MainActor
    func testThePopoverKeepsADraftOnEscape() throws {
        let taskline = try TestApp("keys-menu", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)

        taskline.openMenu()
        app.typeText("Water the plants\r")
        XCTAssert(app.staticTexts["capture.saved"].waitForExistence(timeout: 30))
        app.typeText("Half a thought")
        taskline.closeMenu()
        taskline.openMenu()
        XCTAssertEqual(taskline.menuCapture.value as? String, "Half a thought", "Escape lost the draft")
        taskline.closeMenu()

        // The draft is on disk too: it survives a restart.
        taskline.quit()
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        XCTAssertEqual(taskline.menuCapture.value as? String, "Half a thought", "the draft did not survive a restart")
        taskline.closeMenu()
        taskline.quit()
    }
}
