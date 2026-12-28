import XCTest

/// A task captured in the main window survives a completion that is undone
/// inline and a restart of the app (docs/ux.md §1, "Nothing is lost" and
/// "Undo instead of confirmation").
final class CaptureAndUndoTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testPinFromTheRowMenuSupportsUndoAndRedo() throws {
        let taskline = try TestApp("undo-pin", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.capture(["Buy stamps"])
        let row = taskline.rows("Buy stamps").firstMatch
        row.click()
        row.rightClick()
        let pin = app.windows["main"].menuItems["Pin to Next"]
        XCTAssert(pin.waitForExistence(timeout: 5))
        pin.click()
        let mark = row.descendants(matching: .any)["task.pinned"]
        XCTAssert(mark.waitForExistence(timeout: 10))
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(mark.waitForNonExistence(timeout: 10))
        XCTAssert(row.exists, "Undo removed the task instead of its pin")
        app.typeKey("z", modifierFlags: [.command, .shift])
        XCTAssert(mark.waitForExistence(timeout: 10))
        taskline.quit()
    }

    @MainActor
    func testACaptureSurvivesAnUndoneCompletionAndARestart() throws {
        let taskline = try TestApp("undo-restart", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app

        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 30), "the main window did not open")
        taskline.windowCapture.click()
        app.typeText("Buy stamps\r")
        XCTAssert(app.staticTexts["capture.saved"].waitForExistence(timeout: 30), "the capture was not saved")
        taskline.showAllTasks()
        let row = taskline.rows("Buy stamps").firstMatch
        XCTAssert(row.waitForExistence(timeout: 10), "the task is not in All Tasks")
        XCTAssertEqual(taskline.helperProcesses().count, 1, "one core serves the app")

        let complete = row.buttons["task.complete"]
        complete.click()
        XCTAssert(taskline.waitForValue(complete, "Completed"), "the row does not show the completion")
        let undo = row.buttons["task.undo"]
        XCTAssert(undo.waitForExistence(timeout: 5), "the completed row offers no inline Undo")
        undo.click()
        XCTAssert(taskline.waitForValue(complete, "Not completed"), "Undo did not restore the task")
        XCTAssert(undo.waitForNonExistence(timeout: 10), "the inline Undo stayed after it was used")

        taskline.quit()

        app.launch()
        XCTAssert(
            taskline.windowCapture.waitForExistence(timeout: 30), "the second launch did not open the main window")
        taskline.showAllTasks()
        let again = taskline.rows("Buy stamps").firstMatch
        XCTAssert(again.waitForExistence(timeout: 30), "the task is gone after the restart")
        XCTAssertEqual(taskline.rows("Buy stamps").count, 1, "the task shows once")
        XCTAssertEqual(
            again.buttons["task.complete"].value as? String, "Not completed", "the undone completion came back")
        XCTAssertEqual(taskline.helperProcesses().count, 1, "one core after the restart")
        taskline.quit()
    }
}
