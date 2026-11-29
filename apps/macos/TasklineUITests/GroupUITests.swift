import XCTest

/// Groups in the sidebar and the inspector (docs/product.md, "Main window";
/// docs/ux.md §2 and §3): File > New Group and a root group's New Subgroup
/// name a group, the inspector's Group and the row's Move to Group move a
/// task, Undo and Redo follow, and all of it survives a restart.
final class GroupUITests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// The sidebar row of a group; a subgroup's VoiceOver name continues
    /// with its root group's.
    @MainActor
    private func group(_ name: String, in app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any).matching(identifier: "sidebar.group")
            .matching(NSPredicate(format: "label == %@ OR label BEGINSWITH %@", name, name + ","))
            .firstMatch
    }

    /// Types name into the group sheet and saves it with Return.
    @MainActor
    private func name(_ name: String, in app: XCUIApplication) {
        let field = app.textFields["group.name"]
        XCTAssert(field.waitForExistence(timeout: 10), "no sheet asks for the group's name")
        app.typeKey("a", modifierFlags: .command)
        app.typeText(name + "\r")
        XCTAssert(field.waitForNonExistence(timeout: 10), "Return did not save the name")
    }

    @MainActor
    func testGroupsHoldTasksAndSurviveARestart() throws {
        let taskline = try TestApp("groups", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("n", modifierFlags: .command)
        app.typeText("Send the report")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Send the report").firstMatch.waitForExistence(timeout: 30), "the task was not saved")

        app.menuBars.menuBarItems["File"].click()
        app.menuItems["New Group…"].click()
        name("Work", in: app)
        let work = group("Work", in: app)
        XCTAssert(work.waitForExistence(timeout: 10), "the sidebar does not show the new group")

        work.rightClick()
        let newSubgroup = app.menuItems["New Subgroup…"]
        XCTAssert(newSubgroup.waitForExistence(timeout: 5), "a root group has no New Subgroup")
        newSubgroup.click()
        name("Reports", in: app)
        let reports = group("Reports", in: app)
        XCTAssert(reports.waitForExistence(timeout: 10), "the sidebar does not show the subgroup")
        XCTAssertEqual(reports.label, "Reports, in Work", "VoiceOver does not hear the subgroup's root group")

        // The inspector moves the task into the subgroup.
        taskline.showAllTasks()
        let row = taskline.rows("Send the report").firstMatch
        XCTAssert(row.waitForExistence(timeout: 10))
        row.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let field = app.popUpButtons["inspector.group"]
        XCTAssert(field.waitForExistence(timeout: 10), "the inspector has no Group")
        XCTAssertEqual(field.value as? String, "Inbox")
        field.click()
        let item = app.menuItems["Reports"]
        XCTAssert(item.waitForExistence(timeout: 5), "the Group pop-up does not list the subgroup")
        item.click()
        XCTAssert(taskline.waitForValue(field, "Reports"), "the inspector does not show the new group")

        reports.click()
        XCTAssert(row.waitForExistence(timeout: 10), "the subgroup does not list the moved task")
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(row.waitForNonExistence(timeout: 10), "Cmd+Z did not move the task back")
        app.typeKey("z", modifierFlags: [.shift, .command])
        XCTAssert(row.waitForExistence(timeout: 10), "Shift+Cmd+Z did not move the task again")

        // The row's context menu moves it to the root group.
        row.rightClick()
        let move = app.menuItems["Move to Group"]
        XCTAssert(move.waitForExistence(timeout: 5), "the row has no Move to Group")
        move.click()
        app.menuItems["Work"].click()
        XCTAssert(row.waitForNonExistence(timeout: 10), "Move to Group did not move the task")
        work.click()
        XCTAssert(row.waitForExistence(timeout: 10), "the root group does not list the moved task")

        app.menuBars.menuBarItems["File"].click()
        app.menuItems["Rename Group…"].click()
        name("Office", in: app)
        let office = group("Office", in: app)
        XCTAssert(office.waitForExistence(timeout: 10), "the sidebar does not show the new name")

        taskline.quit()
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        XCTAssert(office.waitForExistence(timeout: 30), "the group did not survive a restart")
        XCTAssert(group("Reports", in: app).exists, "the subgroup did not survive a restart")
        XCTAssert(row.waitForExistence(timeout: 30), "the window does not show the group it showed, with its task")
        taskline.quit()
    }

    /// A name the core would refuse stays in the sheet with the reason, and
    /// Escape leaves the sheet without a group.
    @MainActor
    func testTheSheetExplainsARefusedName() throws {
        let taskline = try TestApp("group-names", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        let newGroup = app.descendants(matching: .any)["sidebar.newGroup"]
        XCTAssert(newGroup.waitForExistence(timeout: 10), "the sidebar has no New Group")
        newGroup.click()
        name("Home", in: app)
        XCTAssert(group("Home", in: app).waitForExistence(timeout: 10))

        newGroup.click()
        let field = app.textFields["group.name"]
        XCTAssert(field.waitForExistence(timeout: 10))
        app.typeText("HOME\r")
        let problem = app.staticTexts["group.problem"]
        XCTAssert(problem.waitForExistence(timeout: 5), "a duplicate name gives no reason")
        XCTAssert(field.exists, "the sheet closed on a refused name")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(field.waitForNonExistence(timeout: 10), "Escape did not close the sheet")
        XCTAssertFalse(group("HOME", in: app).exists)
        taskline.quit()
    }
}
