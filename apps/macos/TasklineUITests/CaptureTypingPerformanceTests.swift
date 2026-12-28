import XCTest

/// Measure the delay of synchronous draft edits separately from opening
/// the panel and saving a task with Return. The UI lane discards a cold
/// edit and three warm-ups before summarizing at least 30 more.
final class CaptureTypingPerformanceTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testTypingIntoQuickCaptureWithTenThousandTasks() throws {
        let taskline = try TestApp("perf-typing", welcomeShown: true, seed: .tasks(10000))
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        let app = taskline.app
        app.launchEnvironment["TASKLINE_MEASURE_CAPTURE"] = "1"
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        taskline.openPanel(from: taskline.bringFinderToFront())
        let field = taskline.panelCapture
        let title = "checkallthemonthlyinvoicesbeforefriday"
        for character in title {
            field.typeKey(String(character), modifierFlags: [])
        }
        XCTAssert(taskline.waitForValue(field, title), "Quick Capture dropped or replaced a keystroke")
        field.typeKey(.escape, modifierFlags: [])
        XCTAssert(field.waitForNonExistence(timeout: 10))
        taskline.quit()
    }
}
