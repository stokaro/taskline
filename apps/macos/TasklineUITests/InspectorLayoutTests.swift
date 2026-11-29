import XCTest

/// The main window's columns keep their minimum sizes while the inspector
/// opens and closes (#78). A minimum height that followed a column's width
/// made the split view lay the window out again and again, until AppKit
/// raised an exception and the app ended. Each test toggles the inspector in
/// one state of the window, at its default size of 720x520 and zoomed to
/// fill the screen, and fails as soon as the app is gone. A test zooms the
/// window back before it quits, since the app keeps the window's frame for
/// the next launch.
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
        toggle(taskline, "a task, zoomed")
        zoom(taskline, back: true)
        taskline.quit()
    }

    /// No task is selected, so the inspector says so instead of fields.
    @MainActor
    func testTogglingWithoutASelection() throws {
        let taskline = try launched("layout-none", seed: .states)
        XCTAssert(taskline.rows("Renew the passport").firstMatch.waitForExistence(timeout: 30))
        toggle(taskline, "no selection, 720x520")
        zoom(taskline)
        toggle(taskline, "no selection, zoomed")
        zoom(taskline, back: true)
        taskline.quit()
    }

    /// The list is empty and says so.
    @MainActor
    func testTogglingOverAnEmptyList() throws {
        let taskline = try launched("layout-empty", seed: nil)
        toggle(taskline, "an empty list, 720x520")
        zoom(taskline)
        toggle(taskline, "an empty list, zoomed")
        zoom(taskline, back: true)
        taskline.quit()
    }

    /// The core dies with the inspector open, so the status shows above the
    /// list, in the narrow list column, while the core restarts. With
    /// SwiftUI's inspector this ended the app in the first round (#78). The
    /// app starts the helper at most three times in two minutes
    /// (HelperLauncher.Configuration.maxStarts), so after the third death the
    /// status says that the core keeps stopping and offers Try Again: the
    /// widest status, here in the zoomed window.
    @MainActor
    func testTheCoreDyingWithTheInspectorOpen() throws {
        let taskline = try launched("layout-core", seed: .states)
        let row = taskline.rows("Call the plumber").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30))
        row.click()
        taskline.app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(taskline.app.textFields["inspector.title"].waitForExistence(timeout: 10))
        for round in 1...3 {
            if round == 3 { zoom(taskline) }
            for pid in taskline.helperProcesses() { kill(pid, SIGKILL) }
            pause(0.3)
            assertRunning(taskline, "the core died, round \(round)")
            toggle(taskline, "the core restarting, round \(round)", times: 2)
            if round < 3 { waitForCore(taskline, "round \(round)") }
        }
        let tryAgain = taskline.app.buttons["core.status.tryAgain"].firstMatch
        XCTAssert(tryAgain.waitForExistence(timeout: 30), "no Try Again after the core died three times")
        toggle(taskline, "the core stopped for good", times: 2)
        tryAgain.click()
        waitForCore(taskline, "after Try Again")
        zoom(taskline, back: true)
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

    /// Window > Zoom: the window fills the screen, or with back it returns
    /// to the size it had.
    @MainActor
    private func zoom(_ taskline: TestApp, back: Bool = false) {
        let window = taskline.app.windows["main"]
        let before = window.frame.width
        clickZoom(taskline)
        if !back {
            // The window keeps its frame for the next launch, so a test that
            // fails while zoomed must not leave the next one starting zoomed.
            addTeardownBlock { @MainActor in
                guard taskline.app.state == .runningForeground, window.frame.width > before else { return }
                self.clickZoom(taskline)
            }
        }
        assertRunning(taskline, back ? "zooming the window back" : "zooming the window")
        if back {
            XCTAssertLessThan(window.frame.width, before, "Zoom did not return the window to its size")
        } else {
            XCTAssertGreaterThan(window.frame.width, before, "Zoom did not widen the window")
        }
    }

    @MainActor
    private func clickZoom(_ taskline: TestApp) {
        taskline.app.menuBars.menuBarItems["Window"].click()
        taskline.app.menuBars.menuItems["Zoom"].click()
        pause(1)
    }

    /// Waits until the store started a new core and the status above the
    /// list went away. The rows stay while the core is gone, so they do not
    /// show that it is back, and Quit expects a core to stop.
    @MainActor
    private func waitForCore(_ taskline: TestApp, _ step: String) {
        let deadline = Date.now.addingTimeInterval(30)
        while taskline.helperProcesses().isEmpty, Date.now < deadline { pause(0.5) }
        XCTAssertFalse(taskline.helperProcesses().isEmpty, "no core came back, \(step)")
        XCTAssert(
            taskline.app.descendants(matching: .any)["core.status"].waitForNonExistence(timeout: 30),
            "the status stayed after the core came back, \(step)")
    }

    @MainActor
    private func assertRunning(_ taskline: TestApp, _ step: String) {
        XCTAssertEqual(taskline.app.state, .runningForeground, "the app ended at \(step)")
    }

    private func pause(_ seconds: TimeInterval) {
        RunLoop.current.run(until: Date.now.addingTimeInterval(seconds))
    }
}
