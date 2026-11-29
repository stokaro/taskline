import XCTest

/// The main window's columns keep their minimum sizes while the inspector
/// opens and closes (#78). A minimum size that changed with a column's width
/// made the split view lay the window out again and again, until AppKit
/// raised an exception and the app ended. Each test toggles the inspector in
/// one state of the window, at its default size of 720x520 and filling the
/// screen, and fails as soon as the app is gone.
final class InspectorLayoutTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// The inspector shows a task's fields: a deadline with a time and a
    /// zone, and urgency, in the narrowest list.
    @MainActor
    func testTogglingWithATask() throws {
        let taskline = try launched("layout-task", seed: .states)
        let row = taskline.rows("Renew the passport").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30), "the store did not load")
        row.click()
        toggle(taskline, "a task, 720x520")
        zoom(taskline)
        toggle(taskline, "a task, full screen")
        taskline.quit()
    }

    /// No task is selected, so the inspector says so instead of fields.
    @MainActor
    func testTogglingWithoutASelection() throws {
        let taskline = try launched("layout-none", seed: .states)
        XCTAssert(taskline.rows("Renew the passport").firstMatch.waitForExistence(timeout: 30))
        toggle(taskline, "no selection, 720x520")
        zoom(taskline)
        toggle(taskline, "no selection, full screen")
        taskline.quit()
    }

    /// The list is empty and says so.
    @MainActor
    func testTogglingOverAnEmptyList() throws {
        let taskline = try launched("layout-empty", seed: nil)
        toggle(taskline, "an empty list, 720x520")
        zoom(taskline)
        toggle(taskline, "an empty list, full screen")
        taskline.quit()
    }

    /// The core dies with the inspector open, so the status shows above the
    /// list while it restarts.
    @MainActor
    func testTheCoreDyingWithTheInspectorOpen() throws {
        let taskline = try launched("layout-core", seed: .states)
        let row = taskline.rows("Call the plumber").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30))
        row.click()
        taskline.app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(taskline.app.textFields["inspector.title"].waitForExistence(timeout: 10))
        for round in 1...3 {
            for pid in taskline.helperProcesses() { kill(pid, SIGKILL) }
            pause(0.3)
            assertRunning(taskline, "the core died, round \(round)")
            toggle(taskline, "the core restarting, round \(round)", times: 2)
            XCTAssert(row.waitForExistence(timeout: 30), "the list did not come back, round \(round)")
        }
        taskline.quit()
    }

    /// Quit with the inspector open, three times.
    @MainActor
    func testQuittingWithTheInspectorOpen() throws {
        let taskline = try launched("layout-quit", seed: .states)
        for round in 1...3 {
            if round > 1 {
                taskline.app.launch()
                XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15), "round \(round) did not launch")
            }
            let row = taskline.rows("Pay the electricity bill").firstMatch
            XCTAssert(row.waitForExistence(timeout: 30))
            row.click()
            taskline.app.typeKey("i", modifierFlags: [.option, .command])
            XCTAssert(taskline.app.textFields["inspector.title"].waitForExistence(timeout: 10))
            taskline.quit()
        }
    }

    // MARK: Helpers

    /// The app with its main window open, at its default size, on All Tasks.
    @MainActor
    private func launched(_ name: String, seed: TestApp.Seed?) throws -> TestApp {
        let taskline = try TestApp(name, welcomeShown: true, seed: seed)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        return taskline
    }

    /// Opens and closes the inspector, slowly and then within its
    /// animation, checking after each key that the app still runs.
    @MainActor
    private func toggle(_ taskline: TestApp, _ state: String, times: Int = 6) {
        for index in 0..<times {
            taskline.app.typeKey("i", modifierFlags: [.option, .command])
            pause(index < times / 2 ? 0.6 : 0.1)
            assertRunning(taskline, "toggle \(index + 1) with \(state)")
        }
        pause(0.6)
    }

    /// Window > Zoom: the window fills the screen.
    @MainActor
    private func zoom(_ taskline: TestApp) {
        let window = taskline.app.windows.containing(.textField, identifier: "capture.window").firstMatch
        let before = window.frame
        taskline.app.menuBars.menuBarItems["Window"].click()
        taskline.app.menuBars.menuItems["Zoom"].click()
        pause(1)
        assertRunning(taskline, "zooming the window")
        XCTAssertGreaterThan(window.frame.width, before.width, "Zoom did not widen the window")
    }

    @MainActor
    private func assertRunning(_ taskline: TestApp, _ step: String) {
        XCTAssertEqual(taskline.app.state, .runningForeground, "the app ended at \(step)")
    }

    private func pause(_ seconds: TimeInterval) {
        RunLoop.current.run(until: Date.now.addingTimeInterval(seconds))
    }
}
