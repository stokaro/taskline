import XCTest

/// The first observation is cold. Discard three more for warm-up. Leave
/// 32 observations per action, collected only from these launches.
final class ActionPerformanceTests: XCTestCase {
    private static let rounds = 36

    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    private func launch(_ name: String, panel: Bool = false) throws -> TestApp {
        let taskline = try TestApp(name, welcomeShown: true, seed: .interactions, keepsCompletedRows: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        if panel { taskline.useQuickCaptureShortcut() }
        taskline.app.launchEnvironment["TASKLINE_MEASURE_ACTIONS"] = "1"
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 20))
        RunLoop.current.run(until: Date.now.addingTimeInterval(20))
        return taskline
    }

    @MainActor
    func testCaptureAndAcknowledge() throws {
        let taskline = try launch("perf-commit", panel: true)
        taskline.app.typeKey("w", modifierFlags: .command)
        XCTAssert(taskline.windowCapture.waitForNonExistence(timeout: 60))
        let finder = taskline.bringFinderToFront()
        let field = taskline.panelCapture
        let saved = taskline.app.staticTexts.matching(identifier: "capture.savedDestination").firstMatch
        for index in 0..<Self.rounds {
            taskline.openPanel(from: finder)
            XCTAssert(saved.waitForNonExistence(timeout: 10))
            field.typeText("Plan \(index)")
            field.typeKey(.return, modifierFlags: [])
            XCTAssert(field.waitForNonExistence(timeout: 10))
            XCTAssert(saved.waitForExistence(timeout: 10))
        }
        taskline.quit()
    }

    @MainActor
    func testMenuCompletionAndUndo() throws {
        let taskline = try launch("perf-complete")
        let app = taskline.app
        app.typeKey("w", modifierFlags: .command)
        XCTAssert(taskline.windowCapture.waitForNonExistence(timeout: 60))
        taskline.openMenu()
        let button = app.buttons.matching(identifier: "task.complete").firstMatch
        XCTAssert(button.waitForExistence(timeout: 10))
        for _ in 0..<Self.rounds {
            XCTAssert(taskline.waitForValue(button, "Not completed"))
            button.click()
            XCTAssert(taskline.waitForValue(button, "Completed"))
            XCTAssert(app.buttons["task.undo"].waitForExistence(timeout: 10))
            app.typeKey("z", modifierFlags: .command)
            XCTAssert(taskline.waitForValue(button, "Not completed"))
        }
        taskline.closeMenu()
        taskline.quit()
    }

    @MainActor
    func testParkOnCurrentCard() throws {
        let taskline = try launch("perf-park")
        let app = taskline.app
        taskline.openQuickly()
        app.typeKey("1", modifierFlags: .command)
        taskline.expectCard("Review the supplier plan")
        let field = app.descendants(matching: .any)["park.field"]
        for index in 0..<Self.rounds {
            app.typeKey("l", modifierFlags: .command)
            XCTAssert(field.waitForExistence(timeout: 10))
            app.typeKey("a", modifierFlags: .command)
            app.typeText("Step \(index)")
            app.typeKey(.return, modifierFlags: [])
            XCTAssert(field.waitForNonExistence(timeout: 10))
        }
        taskline.closeOpenQuicklyCard()
        taskline.quit()
    }

    @MainActor
    func testGroupedConflictAndMarkSeen() throws {
        let taskline = try launch("perf-evidence")
        let app = taskline.app
        app.descendants(matching: .any)["sidebar.inbox"].click()
        let review = app.buttons["task.reviewSources"]
        XCTAssert(review.waitForExistence(timeout: 20))
        for index in 0..<Self.rounds {
            review.click()
            XCTAssert(app.buttons["context.conflicts.useDeadline"].waitForExistence(timeout: 10))
            XCTAssert(app.staticTexts["The linked source closed this work."].waitForExistence(timeout: 10))
            if index < Self.rounds - 1 {
                app.buttons["task.reviewDone"].click()
                XCTAssert(app.buttons["task.reviewDone"].waitForNonExistence(timeout: 10))
            }
        }
        app.buttons["context.conflicts"].click()
        let changes = app.buttons["context.changes"]
        taskline.reveal(changes, in: app.scrollViews["task.reviewScroll"])
        changes.click()
        let button = app.buttons.matching(identifier: "context.change.seen").firstMatch
        for index in 0..<Self.rounds {
            XCTAssert(button.waitForExistence(timeout: 10))
            let text = String(format: "Review decision %02d", index)
            XCTAssert(app.staticTexts[text].waitForExistence(timeout: 10))
            taskline.reveal(button, in: app.scrollViews["task.reviewScroll"])
            button.click()
            XCTAssert(app.staticTexts[text].waitForNonExistence(timeout: 10))
        }
        // The source has no schedule. Empty local results cannot promise complete coverage.
        XCTAssert(app.staticTexts["context.changes.incompleteEmpty"].waitForExistence(timeout: 10))
        XCTAssertFalse(button.exists)
        app.buttons["task.reviewDone"].click()
        taskline.quit()
    }
}
