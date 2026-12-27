import XCTest

/// Launch, capture, restart (docs/quality-and-testing.md §5.2, "First
/// launch" and "Restart"; backlog P1-01, "Native launch/capture/restart
/// automation").
final class LaunchAndRestartTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// First launch shows the welcome window and no main window, with the
    /// focus in its capture field. The captured task survives Quit, which
    /// stops the core, and the next launch: it shows once, and one core
    /// serves it.
    @MainActor
    func testACaptureSurvivesARestart() throws {
        let taskline = try TestApp("restart")
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()

        XCTAssert(taskline.getStarted.waitForExistence(timeout: 15), "no welcome window on first launch")
        XCTAssertFalse(taskline.windowCapture.exists, "the main window opened on first launch")
        XCTAssertEqual(app.statusItems.count, 1, "one menu bar item")
        // The capture field has the focus: typing needs no click.
        app.typeText("Buy stamps\r")
        XCTAssert(app.staticTexts["capture.saved"].waitForExistence(timeout: 30), "the capture was not saved")

        XCTAssert(taskline.getStarted.isHittable, "Get Started is outside the visible welcome window")
        taskline.getStarted.click()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 10), "Get Started did not open the main window")
        taskline.showAllTasks()
        XCTAssert(taskline.titles("Buy stamps").firstMatch.waitForExistence(timeout: 10))
        XCTAssertEqual(taskline.helperProcesses().count, 1, "one core serves the app")

        taskline.quit()

        app.launch()
        XCTAssert(
            taskline.windowCapture.waitForExistence(timeout: 15), "the second launch did not open the main window")
        XCTAssertFalse(taskline.getStarted.exists, "the welcome window came back")
        taskline.showAllTasks()
        XCTAssert(taskline.titles("Buy stamps").firstMatch.waitForExistence(timeout: 30), "the task is gone")
        XCTAssertEqual(taskline.titles("Buy stamps").count, 1, "the task shows once")
        XCTAssertEqual(taskline.helperProcesses().count, 1, "one core after the restart")
        XCTAssertEqual(app.statusItems.count, 1, "one menu bar item after the restart")
        taskline.quit()
    }

    /// The core is killed while the window shows the list: the list stays,
    /// marked as stale, and the app starts a new core and catches up
    /// (§5.2, "IPC failure").
    @MainActor
    func testTheListSurvivesACoreCrash() throws {
        let taskline = try TestApp("crash", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeText("Renew the passport\r")
        taskline.showAllTasks()
        XCTAssert(taskline.titles("Renew the passport").firstMatch.waitForExistence(timeout: 30))

        let cores = taskline.helperProcesses()
        XCTAssertEqual(cores.count, 1)
        for pid in cores { kill(pid, SIGKILL) }
        XCTAssert(taskline.titles("Renew the passport").firstMatch.exists, "the list emptied when the core died")
        // A new core serves the same store, and a capture made now is saved.
        windowCaptureFocus(taskline)
        app.typeText("Book the dentist\r")
        XCTAssert(taskline.titles("Book the dentist").firstMatch.waitForExistence(timeout: 30))
        XCTAssert(
            app.staticTexts["capture.saved"].waitForExistence(timeout: 30), "the capture after the crash was not saved")
        XCTAssertEqual(taskline.helperProcesses().count, 1, "one new core")
        XCTAssertFalse(cores.contains(taskline.helperProcesses().first ?? 0), "the core was restarted")
        taskline.quit()
    }

    @MainActor
    private func windowCaptureFocus(_ taskline: TestApp) {
        taskline.app.typeKey("n", modifierFlags: .command)
    }
}
