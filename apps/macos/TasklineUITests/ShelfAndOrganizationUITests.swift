import XCTest

/// Completed, Archived and Recently Deleted in the sidebar, the
/// inspector's organization with where it comes from, and the menu
/// popover's search and kept list choice (docs/product.md, "Menu bar" and
/// "Main window").
final class ShelfAndOrganizationUITests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testACompletedTaskComesBackFromCompleted() throws {
        let taskline = try TestApp("shelf", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let plants = taskline.rows("Water the plants").firstMatch
        XCTAssert(plants.waitForExistence(timeout: 30), "the store did not load")
        plants.click()
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(plants.waitForNonExistence(timeout: 15), "Cmd+Return did not complete the task")

        app.descendants(matching: .any)["sidebar.completed"].click()
        XCTAssert(plants.waitForExistence(timeout: 10), "Completed does not list the completed task")
        let reopen = plants.buttons["shelf.bringBack"]
        XCTAssert(reopen.exists, "the row has no Reopen")
        reopen.click()
        XCTAssert(plants.waitForNonExistence(timeout: 10), "Reopen left the task in Completed")
        taskline.showAllTasks()
        XCTAssert(plants.waitForExistence(timeout: 10), "the reopened task is not in All Tasks")

        app.descendants(matching: .any)["sidebar.deleted"].click()
        XCTAssert(
            app.descendants(matching: .any)["list.empty"].waitForExistence(timeout: 10), "Recently Deleted is not empty"
        )
        taskline.quit()
    }

    /// An Inbox task inherits personal; choosing Personal sets it for the
    /// task, and Undo returns it to the group's.
    @MainActor
    func testTheOrganizationSaysWhereItComesFrom() throws {
        let taskline = try TestApp("organization", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let dentist = taskline.rows("Book the dentist").firstMatch
        XCTAssert(dentist.waitForExistence(timeout: 30), "the store did not load")
        dentist.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let field = app.popUpButtons["inspector.organization"]
        XCTAssert(field.waitForExistence(timeout: 10), "the inspector has no organization")
        let form = app.descendants(matching: .any)["inspector"].firstMatch
        let inherited = organizationSource("Inherited: tasks in Inbox are personal.", in: form)
        XCTAssert(inherited.waitForExistence(timeout: 5))
        field.click()
        app.menuItems["Personal"].click()
        let explicit = organizationSource("Set by you; moves do not change it.", in: form)
        XCTAssert(explicit.waitForExistence(timeout: 10), "the line does not say the user set the organization")
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(inherited.waitForExistence(timeout: 10), "Cmd+Z did not undo the choice")
        XCTAssert(explicit.waitForNonExistence(timeout: 5))
        taskline.quit()
    }

    @MainActor
    private func organizationSource(_ caption: String, in form: XCUIElement) -> XCUIElement {
        form.staticTexts.matching(NSPredicate(format: "label == %@ OR value == %@", caption, caption)).firstMatch
    }

    /// The capture field keeps the focus when the popover opens; the search
    /// lists matches of every list; the list choice survives a restart.
    @MainActor
    func testTheMenuSearchesAndKeepsItsList() throws {
        let taskline = try TestApp("menu-search", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        let focused = XCTNSPredicateExpectation(
            predicate: NSPredicate(format: "hasKeyboardFocus == true"), object: taskline.menuCapture)
        XCTAssertEqual(XCTWaiter().wait(for: [focused], timeout: 5), .completed, "the capture field lost the focus")

        let search = app.textFields["menu.search"]
        XCTAssert(search.waitForExistence(timeout: 5), "the popover has no search field")
        search.click()
        search.typeText("dentist")
        XCTAssert(
            taskline.rows("Book the dentist").firstMatch.waitForExistence(timeout: 10), "the search found nothing")
        XCTAssertFalse(
            taskline.rows("Pay the electricity bill").firstMatch.exists, "the search kept a task it does not match")

        let choice = app.popUpButtons["menu.listChoice"]
        choice.click()
        app.menuItems["Waiting"].click()
        taskline.closeMenu()
        taskline.quit()

        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        XCTAssert(taskline.waitForValue(app.popUpButtons["menu.listChoice"], "Waiting"), "the list choice was not kept")
        XCTAssertEqual(app.textFields["menu.search"].value as? String ?? "", "", "the search was kept")
        taskline.closeMenu()
        taskline.quit()
    }
}
