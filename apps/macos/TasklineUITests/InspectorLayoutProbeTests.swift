import XCTest

// PROBE (#78, deleted before review): the core dies with the inspector open,
// once per variant of the status banner.
final class InspectorLayoutProbeTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor func testBaseline() throws { try run("baseline") }
    @MainActor func testNone() throws { try run("none") }
    @MainActor func testText() throws { try run("text") }
    @MainActor func testNoSpinner() throws { try run("noSpinner") }
    @MainActor func testCenter() throws { try run("center") }
    @MainActor func testLineLimit() throws { try run("lineLimit") }
    @MainActor func testFixedHeight() throws { try run("fixedHeight") }

    @MainActor
    private func run(_ variant: String) throws {
        let taskline = try TestApp("probe-\(variant)", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.app.launchEnvironment["TASKLINE_PROBE_BANNER"] = variant
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let row = taskline.rows("Call the plumber").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30))
        row.click()
        taskline.app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(taskline.app.textFields["inspector.title"].waitForExistence(timeout: 10))
        for round in 1...2 {
            for pid in taskline.helperProcesses() { kill(pid, SIGKILL) }
            RunLoop.current.run(until: Date.now.addingTimeInterval(3))
            XCTAssertEqual(taskline.app.state, .runningForeground, "\(variant): the app ended in round \(round)")
            XCTAssert(row.waitForExistence(timeout: 30), "\(variant): the list did not come back")
        }
        taskline.quit()
    }
}
