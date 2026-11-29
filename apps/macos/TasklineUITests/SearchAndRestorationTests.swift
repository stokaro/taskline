import XCTest

/// Find any task (docs/ux.md §8) and window and state restoration (§10).
final class SearchAndRestorationTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// Cmd+F moves the focus to the search field. A word lists the
    /// matching tasks of every list, Next included, and a word that matches
    /// nothing says so. Clearing the field shows the list again.
    @MainActor
    func testSearchFindsTasksInEveryList() throws {
        let taskline = try TestApp("search", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        // Next lists the urgent task only; the high one is in All Tasks.
        XCTAssert(taskline.rows("Pay the electricity bill").firstMatch.waitForExistence(timeout: 30))
        XCTAssertFalse(taskline.rows("Call the plumber").firstMatch.exists)

        app.typeKey("f", modifierFlags: .command)
        let search = app.searchFields.firstMatch
        XCTAssert(search.waitForExistence(timeout: 10), "the window has no search field")
        let focused = XCTNSPredicateExpectation(
            predicate: NSPredicate(format: "hasKeyboardFocus == true"), object: search)
        XCTAssertEqual(XCTWaiter().wait(for: [focused], timeout: 5), .completed, "Cmd+F did not focus the search field")

        app.typeText("PLUMBER")
        XCTAssert(taskline.rows("Call the plumber").firstMatch.waitForExistence(timeout: 5), "the search found nothing")
        XCTAssertFalse(
            taskline.rows("Pay the electricity bill").firstMatch.exists, "the search kept a task it does not match")

        app.typeKey("a", modifierFlags: .command)
        app.typeText("the passport renew")
        XCTAssert(taskline.rows("Renew the passport").firstMatch.waitForExistence(timeout: 5), "words in another order")

        app.typeKey("a", modifierFlags: .command)
        app.typeText("nothing like this")
        XCTAssert(app.descendants(matching: .any)["search.empty"].waitForExistence(timeout: 5), "no empty result")

        app.typeKey("a", modifierFlags: .command)
        app.typeKey(.delete, modifierFlags: [])
        XCTAssert(taskline.rows("Pay the electricity bill").firstMatch.waitForExistence(timeout: 5))
        XCTAssertFalse(taskline.rows("Call the plumber").firstMatch.exists, "the cleared search kept its results")
        taskline.quit()
    }

    /// The list, the selected task and the inspector come back after Quit
    /// and a new launch, and so does the window's place on the screen,
    /// which the system keeps with the window state that this launch does
    /// not ignore.
    @MainActor
    func testTheWindowOpensAsItWasLeft() throws {
        let taskline = try TestApp("restore", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        let persistence = try XCTUnwrap(app.launchArguments.firstIndex(of: "-ApplePersistenceIgnoreState"))
        app.launchArguments[persistence + 1] = "NO"
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let row = taskline.rows("Call the plumber").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30))
        row.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let title = app.textFields["inspector.title"]
        XCTAssert(title.waitForExistence(timeout: 10), "Option+Cmd+I did not show the inspector")

        // A launch that restores the system's window state may bring back
        // other windows too; this is the one with the list.
        let window = app.windows.containing(.textField, identifier: "capture.window").firstMatch
        let before = window.frame
        drag(window, by: CGVector(dx: -40, dy: -20))
        let moved = window.frame
        XCTAssertEqual(moved.minX, before.minX - 40, accuracy: 2, "the window did not move")
        taskline.quit()

        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15), "the main window did not open")
        XCTAssert(title.waitForExistence(timeout: 30), "the inspector is not shown")
        // The inspector shows the selected task, and the window is named
        // after its list.
        XCTAssert(taskline.waitForValue(title, "Call the plumber"), "the inspector does not show the selected task")
        XCTAssertEqual(window.title, "All Tasks", "All Tasks is not the selected list")
        XCTAssertEqual(window.frame.minX, moved.minX, accuracy: 2, "the window moved back")
        XCTAssertEqual(window.frame.minY, moved.minY, accuracy: 2, "the window moved back")

        // The next tests find the window where it was.
        drag(window, by: CGVector(dx: 40, dy: 20))
        taskline.quit()
    }

    /// Drags a window by its title bar.
    @MainActor
    private func drag(_ window: XCUIElement, by offset: CGVector) {
        let bar = window.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0)).withOffset(CGVector(dx: 0, dy: 8))
        bar.press(forDuration: 0.3, thenDragTo: bar.withOffset(offset))
    }
}
