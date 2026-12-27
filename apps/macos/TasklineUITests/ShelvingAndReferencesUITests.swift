import XCTest

/// Archive and Move to Recently Deleted with Undo, the Snoozed list, and
/// the inspector's links and contacts (docs/ux.md §1 and §3).
final class ShelvingAndReferencesUITests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    private func launch(_ name: String) throws -> TestApp {
        let taskline = try TestApp(name, welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        return taskline
    }

    @MainActor
    private func chooseTaskCommand(_ title: String, in app: XCUIApplication) {
        app.menuBars.menuBarItems["Task"].click()
        let item = app.menuBars.menuItems[title]
        XCTAssert(item.waitForExistence(timeout: 5), "the Task menu has no \(title)")
        XCTAssert(item.isEnabled, "Task > \(title) is disabled")
        item.click()
    }

    @MainActor
    private func element(_ identifier: String, in app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any).matching(identifier: identifier).firstMatch
    }

    /// Task > Archive takes the task out of the lists and Cmd+Z brings it
    /// back; Delete in the list moves it to Recently Deleted, where Restore
    /// brings it back.
    @MainActor
    func testArchiveAndDeleteApplyAtOnceWithUndo() throws {
        let taskline = try launch("archive")
        let app = taskline.app
        let bill = taskline.rows("Pay the electricity bill").firstMatch
        XCTAssert(bill.waitForExistence(timeout: 30), "the store did not load")
        bill.click()
        chooseTaskCommand("Archive", in: app)
        XCTAssert(bill.waitForNonExistence(timeout: 10), "Task > Archive left the task in the list")
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(bill.waitForExistence(timeout: 10), "Cmd+Z did not unarchive the task")

        bill.click()
        let capture = taskline.windowCapture
        capture.click()
        app.typeText("x")
        app.typeKey(.delete, modifierFlags: [])
        XCTAssert(taskline.waitForValue(capture, ""), "Delete did not edit the capture field")
        XCTAssert(bill.exists, "Delete moved the selected task while a text field was focused")

        bill.click()
        app.typeKey(.delete, modifierFlags: [])
        XCTAssert(bill.waitForNonExistence(timeout: 10), "Delete left the task in the list")
        element("sidebar.deleted", in: app).click()
        XCTAssert(bill.waitForExistence(timeout: 10), "Recently Deleted does not list the task")
        let restore = bill.buttons["shelf.bringBack"]
        XCTAssert(restore.exists, "the row has no Restore")
        restore.click()
        XCTAssert(bill.waitForNonExistence(timeout: 10), "Restore left the task in Recently Deleted")
        taskline.showAllTasks()
        XCTAssert(bill.waitForExistence(timeout: 10), "the restored task is not in All Tasks")
        taskline.quit()
    }

    /// A snoozed task is listed in Snoozed until its snooze ends.
    @MainActor
    func testSnoozedListsASnoozedTask() throws {
        let taskline = try launch("snoozed")
        let app = taskline.app
        let plants = taskline.rows("Water the plants").firstMatch
        XCTAssert(plants.waitForExistence(timeout: 30), "the store did not load")
        plants.click()
        chooseTaskCommand("Snooze 1 Hour", in: app)
        element("sidebar.snoozed", in: app).click()
        XCTAssert(plants.waitForExistence(timeout: 10), "Snoozed does not list the snoozed task")
        let end = plants.buttons["shelf.bringBack"]
        XCTAssert(end.exists, "the row has no End Snooze")
        end.click()
        XCTAssert(plants.waitForNonExistence(timeout: 10), "End Snooze left the task in Snoozed")
        XCTAssert(element("list.empty", in: app).waitForExistence(timeout: 10), "Snoozed is not empty")
        taskline.quit()
    }

    /// A link is added in the inspector and removed with Cmd+Z; a contact
    /// is added by name and removed.
    @MainActor
    func testLinksAndContactsAreEditedInTheInspector() throws {
        let taskline = try launch("references")
        let app = taskline.app
        let dentist = taskline.rows("Book the dentist").firstMatch
        XCTAssert(dentist.waitForExistence(timeout: 30), "the store did not load")
        dentist.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let addLink = app.buttons["inspector.addLink"]
        XCTAssert(addLink.waitForExistence(timeout: 10), "the inspector cannot add a link")

        addLink.click()
        let address = app.textFields["reference.address"]
        XCTAssert(address.waitForExistence(timeout: 5), "the form has no address field")
        address.click()
        address.typeText("ftp://example.com")
        app.buttons["reference.save"].click()
        XCTAssert(element("reference.problem", in: app).waitForExistence(timeout: 5), "a bad address was not explained")
        address.typeKey("a", modifierFlags: .command)
        address.typeText("https://example.com/booking\r")
        let link = element("inspector.link", in: app)
        XCTAssert(link.waitForExistence(timeout: 10), "the link did not show")
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(link.waitForNonExistence(timeout: 10), "Cmd+Z did not remove the link")

        addLink.click()
        let chooseTask = app.buttons["reference.chooseTask"]
        XCTAssert(chooseTask.waitForExistence(timeout: 5), "the form cannot link another task")
        chooseTask.click()
        XCTAssert(taskline.openQuicklyField.waitForExistence(timeout: 10), "the task picker did not open")
        app.typeText("Water the plants")
        let target = app.buttons.matching(identifier: "openQuickly.row").firstMatch
        XCTAssert(target.waitForExistence(timeout: 10), "the task picker did not find the target")
        target.click()
        let reference = app.buttons["inspector.link.openTask"]
        XCTAssert(reference.waitForExistence(timeout: 10), "the new task link did not appear")
        reference.click()
        taskline.expectCard("Water the plants")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.openQuicklyField.waitForNonExistence(timeout: 10))

        // The panel had the keyboard; the click on the row gives it back to
        // the window, whose next click then reaches the button.
        dentist.click()
        let addContact = app.buttons["inspector.addContact"]
        taskline.reveal(addContact, in: element("inspector", in: app))
        addContact.click()
        let name = app.textFields["reference.name"]
        XCTAssert(name.waitForExistence(timeout: 5), "the form has no name field")
        name.click()
        name.typeText("Ada Lovelace\r")
        let contact = element("inspector.contact", in: app)
        XCTAssert(contact.waitForExistence(timeout: 10), "the contact did not show")
        editContact(in: app)
        contact.buttons["inspector.contact.remove"].click()
        XCTAssert(contact.waitForNonExistence(timeout: 10), "the contact was not removed")
        taskline.quit()
    }

    @MainActor
    private func editContact(in app: XCUIApplication) {
        let edit = app.buttons["inspector.contact.edit"]
        XCTAssert(edit.waitForExistence(timeout: 5))
        edit.click()
        let organization = app.textFields["contact.organization"]
        XCTAssert(organization.waitForExistence(timeout: 5))
        organization.click()
        organization.typeText("Example Studio")
        app.buttons["contact.addMethod"].click()
        let value = app.textFields["contact.method.value"].firstMatch
        XCTAssert(value.waitForExistence(timeout: 5))
        value.click()
        value.typeText("ada@example.com")
        app.buttons["contact.save"].click()
        XCTAssert(organization.waitForNonExistence(timeout: 10))

        edit.click()
        XCTAssert(organization.waitForExistence(timeout: 5))
        XCTAssertEqual(organization.value as? String, "Example Studio")
        XCTAssertEqual(value.value as? String, "ada@example.com")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(organization.waitForNonExistence(timeout: 5))
    }
}
