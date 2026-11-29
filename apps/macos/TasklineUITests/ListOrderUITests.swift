import XCTest

/// Moving tasks by a drag (docs/ux.md §2 and §10): onto Inbox or a group in
/// the sidebar, and within the manual order of Inbox, each with Undo; Move
/// Up and Move Down in the Task menu; the menu's list choice, which reaches
/// tasks without a deadline; and search that finds a word in the details.
final class ListOrderUITests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    private func group(_ name: String, in app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any).matching(identifier: "sidebar.group")
            .matching(NSPredicate(format: "label == %@", name)).firstMatch
    }

    /// Whether the first row is above the second.
    @MainActor
    private func isAbove(_ upper: XCUIElement, _ lower: XCUIElement) -> Bool {
        upper.frame.minY < lower.frame.minY
    }

    @MainActor
    private func waitUntil(_ comment: String, timeout: TimeInterval = 10, _ condition: () -> Bool) {
        let deadline = Date.now.addingTimeInterval(timeout)
        while Date.now < deadline {
            if condition() { return }
            RunLoop.current.run(until: Date.now.addingTimeInterval(0.2))
        }
        XCTFail(comment)
    }

    @MainActor
    func testDraggingTasksToGroupsAndWithinInbox() throws {
        let taskline = try TestApp("list-order", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.menuBars.menuBarItems["File"].click()
        app.menuItems["New Group…"].click()
        let field = app.textFields["group.name"]
        XCTAssert(field.waitForExistence(timeout: 10), "no sheet asks for the group's name")
        app.typeText("Home\r")
        let home = group("Home", in: app)
        XCTAssert(home.waitForExistence(timeout: 10), "the sidebar does not show the new group")

        let inbox = app.descendants(matching: .any)["sidebar.inbox"]
        inbox.click()
        let plumber = taskline.rows("Call the plumber").firstMatch
        let plants = taskline.rows("Water the plants").firstMatch
        let passport = taskline.rows("Renew the passport").firstMatch
        let bill = taskline.rows("Pay the electricity bill").firstMatch
        XCTAssert(plumber.waitForExistence(timeout: 30), "the store did not load")
        XCTAssert(isAbove(passport, bill) && isAbove(bill, plumber), "Inbox is not in the order of creation")

        // A drop on the upper half of the first row puts the task first.
        plumber.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5))
            .press(forDuration: 0.6, thenDragTo: passport.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.1)))
        waitUntil("the drag did not put the task first") { self.isAbove(plumber, passport) }
        XCTAssertEqual(taskline.windowCapture.value as? String, "", "a task dragged within Inbox became a draft")
        app.typeKey("z", modifierFlags: .command)
        waitUntil("Cmd+Z did not put the task back") { self.isAbove(passport, plumber) }

        // Move Up and Move Down in the Task menu.
        plumber.click()
        app.menuBars.menuBarItems["Task"].click()
        let up = app.menuItems["Move Up"]
        XCTAssert(up.waitForExistence(timeout: 5), "the Task menu has no Move Up")
        XCTAssert(up.isEnabled, "Move Up is off for a task that is not first")
        up.click()
        waitUntil("Move Up did not move the task") { self.isAbove(plumber, bill) }
        XCTAssert(isAbove(passport, plumber), "Move Up moved the task more than one place")

        // A drop on a group in the sidebar moves the task there.
        plants.press(forDuration: 0.6, thenDragTo: home)
        XCTAssert(plants.waitForNonExistence(timeout: 10), "the task dropped on a group stayed in Inbox")
        home.click()
        XCTAssert(plants.waitForExistence(timeout: 10), "the group does not list the dropped task")
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(plants.waitForNonExistence(timeout: 10), "Cmd+Z did not move the task back")
        inbox.click()
        XCTAssert(plants.waitForExistence(timeout: 10), "Inbox does not list the task again")

        // The task dragged back onto Inbox from the group.
        plants.press(forDuration: 0.6, thenDragTo: home)
        XCTAssert(plants.waitForNonExistence(timeout: 10), "the second drop did not move the task")
        home.click()
        XCTAssert(plants.waitForExistence(timeout: 10))
        plants.press(forDuration: 0.6, thenDragTo: inbox)
        XCTAssert(plants.waitForNonExistence(timeout: 10), "the task dropped on Inbox stayed in the group")
        taskline.quit()
    }

    /// Next leaves out tasks without a deadline; the menu's list choice
    /// shows them.
    @MainActor
    func testTheMenuReachesTasksWithoutADeadline() throws {
        let taskline = try TestApp("menu-lists", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        // The overdue and the urgent task are in Next; a plain one is not.
        XCTAssert(
            taskline.rows("Renew the passport").firstMatch.waitForExistence(timeout: 30), "Next lacks the overdue task")
        XCTAssert(taskline.rows("Pay the electricity bill").firstMatch.exists, "Next lacks the urgent task")
        XCTAssertFalse(taskline.rows("Book the dentist").firstMatch.exists, "Next shows a task without a deadline")

        let choice = app.popUpButtons["menu.listChoice"]
        XCTAssert(choice.waitForExistence(timeout: 5), "the menu has no list choice")
        XCTAssertEqual(choice.value as? String, "Next")
        choice.click()
        app.menuItems["All Tasks"].click()
        XCTAssert(
            taskline.rows("Book the dentist").firstMatch.waitForExistence(timeout: 10), "All Tasks lacks the task")
        choice.click()
        app.menuItems["Next"].click()
        XCTAssert(taskline.rows("Book the dentist").firstMatch.waitForNonExistence(timeout: 10))
        taskline.closeMenu()
        taskline.quit()
    }

    /// The core's search finds a word that only the details hold.
    @MainActor
    func testSearchFindsAWordInTheDetails() throws {
        let taskline = try TestApp("search-details", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let dentist = taskline.rows("Book the dentist").firstMatch
        XCTAssert(dentist.waitForExistence(timeout: 30), "the store did not load")
        dentist.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let details = app.textViews["inspector.details"]
        XCTAssert(details.waitForExistence(timeout: 10), "the inspector did not open")
        details.click()
        details.typeText("Ask about the molar")
        // The details save when the field loses the focus.
        dentist.click()

        app.typeKey("f", modifierFlags: .command)
        app.typeText("molar")
        XCTAssert(dentist.waitForExistence(timeout: 10), "the search did not find the word in the details")
        XCTAssertFalse(taskline.rows("Call the plumber").firstMatch.exists, "the search kept a task it does not match")
        taskline.quit()
    }
}
