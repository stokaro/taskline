import XCTest

/// Menu responsiveness for docs/measurements/p1-01.md, over a store of
/// 10,000 tasks as docs/product.md budgets it: the popover is opened with a
/// click and closed with Escape 34 times, a cold opening, three warm-up
/// runs and 30 measured ones (docs/ux.md, section 8). The app logs each
/// opening, from the click to the popover's content on screen, as a
/// `menu-open` line (Taskline/Metrics.swift); the UI lane collects those
/// lines with `log stream` and computes the percentiles. The test itself
/// checks only that each opening worked.
final class MenuPerformanceTests: XCTestCase {
    private static let openings = 34

    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testOpeningTheMenu() throws {
        let taskline = try TestApp("perf-menu", welcomeShown: true, seed: .tasks(10000))
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        // The app times an opening from a click that the system takes only
        // when asked for, in a test build (TasklineKit/Core/MenuTiming.swift).
        app.launchEnvironment["TASKLINE_MENU_TIMING"] = "1"
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        for title in ["Call the bank", "Read the lease", "Pay the rent"] {
            app.typeText(title + "\r")
            XCTAssert(app.staticTexts["capture.saved"].waitForExistence(timeout: 30))
        }
        app.typeKey("w", modifierFlags: .command)
        // The first opening builds the popover; it counts as the cold one.
        // The lane drops the three after it as warm-up runs.
        for _ in 0..<Self.openings {
            taskline.openMenu()
            taskline.closeMenu()
        }
        taskline.quit()
    }
}
