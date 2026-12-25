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

        // From a shelf the search finds the same open tasks: to complete, not
        // to bring back.
        app.descendants(matching: .any)["sidebar.archived"].click()
        XCTAssert(
            taskline.rows("Pay the electricity bill").firstMatch.waitForNonExistence(timeout: 5),
            "Archived shows an open task")
        app.typeKey("f", modifierFlags: .command)
        app.typeText("plumber")
        let found = taskline.rows("Call the plumber").firstMatch
        XCTAssert(found.waitForExistence(timeout: 5), "a search from a shelf found nothing")
        XCTAssert(found.buttons["task.complete"].exists, "the found task cannot be completed")
        XCTAssertFalse(found.buttons["shelf.bringBack"].exists, "the found task is offered to be brought back")
        taskline.quit()
    }

    /// The list and the selected task come back after Quit and a new
    /// launch, and so does the window's place on the screen, which the
    /// system keeps with the window state that this launch does not ignore.
    /// The inspector starts hidden (WindowState).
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

        // A launch that restores the system's window state may bring back
        // other windows too; this is the one with the list.
        let window = app.windows.containing(.textField, identifier: "capture.window").firstMatch
        let before = window.frame
        drag(window, by: CGVector(dx: -40, dy: -20))
        let moved = window.frame
        XCTAssertEqual(moved.minX, before.minX - 40, accuracy: 2, "the window did not move")
        XCTAssertEqual(moved.minY, before.minY - 20, accuracy: 2, "the window did not move vertically")
        taskline.quit()

        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15), "the main window did not open")
        // The window is named after its list, and the inspector, once
        // shown, shows the selected task.
        XCTAssertEqual(window.title, "All Tasks", "All Tasks is not the selected list")
        XCTAssert(row.waitForExistence(timeout: 30), "the list did not load")
        app.typeKey("i", modifierFlags: [.option, .command])
        let title = app.textFields["inspector.title"]
        XCTAssert(title.waitForExistence(timeout: 10), "Option+Cmd+I did not show the inspector")
        XCTAssert(taskline.waitForValue(title, "Call the plumber"), "the selection did not come back")
        XCTAssertEqual(window.frame.minX, moved.minX, accuracy: 2, "the window moved back")
        XCTAssertEqual(window.frame.minY, moved.minY, accuracy: 2, "the window moved back")

        // The next tests find the window where it was.
        drag(window, by: CGVector(dx: 40, dy: 20))
        taskline.quit()
    }

    /// Drags the title bar in the space between the title and inspector
    /// button. The sidebar has its own toolbar area.
    @MainActor
    private func drag(_ window: XCUIElement, by offset: CGVector) {
        let bar = window.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: 320, dy: 26))
        bar.drag(to: bar.withOffset(offset), holding: 0.3)
    }
}
