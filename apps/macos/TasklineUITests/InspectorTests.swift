import XCTest

/// The inspector (docs/ux.md §3): Option+Cmd+I shows it, every field of
/// the selected task can be changed in it, Undo and Redo follow, and the
/// changes reach the core.
final class InspectorTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// Changes every field, undoes and redoes one, and finds the changes
    /// again after a restart, when the fields come from the core.
    @MainActor
    func testTheInspectorEditsEveryField() throws {
        let taskline = try TestApp("inspector", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))

        app.typeKey("n", modifierFlags: .command)
        app.typeText("Plan the trip")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Plan the trip").firstMatch.waitForExistence(timeout: 30), "the task was not saved")

        app.typeKey("i", modifierFlags: [.option, .command])
        let title = app.textFields["inspector.title"]
        XCTAssert(title.waitForExistence(timeout: 10), "Option+Cmd+I did not show the inspector")
        XCTAssertEqual(title.value as? String, "Plan the trip")

        title.click()
        app.typeKey("a", modifierFlags: .command)
        app.typeText("Plan the trip to Prague\r")
        XCTAssert(
            taskline.rows("Plan the trip to Prague").firstMatch.waitForExistence(timeout: 10),
            "the row does not show the new title")

        let summary = app.textFields["inspector.excerpt"]
        summary.click()
        app.typeText("Train or car\r")

        let details = app.textViews["inspector.details"]
        XCTAssert(details.waitForExistence(timeout: 10), "the details did not load")
        let form = app.descendants(matching: .any)["inspector"].firstMatch
        taskline.reveal(details, in: form)
        details.click()
        app.typeText("Ask Anna about the dates")
        // Leaving the editor saves it.
        taskline.reveal(title, in: form)
        title.click()

        choose("High", in: app.popUpButtons["inspector.urgency"], app: app)
        let pinned = app.descendants(matching: .any)["inspector.pinned"]
        pinned.click()
        let status = app.popUpButtons["inspector.status"]
        choose("Waiting", in: status, app: app)
        XCTAssert(taskline.waitForValue(status, "Waiting"))

        app.typeKey("z", modifierFlags: .command)
        XCTAssert(taskline.waitForValue(status, "Open"), "Cmd+Z did not undo the status")
        app.typeKey("z", modifierFlags: [.shift, .command])
        XCTAssert(taskline.waitForValue(status, "Waiting"), "Shift+Cmd+Z did not redo the status")

        taskline.quit()
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let row = taskline.rows("Plan the trip to Prague").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30), "the new title did not survive a restart")
        row.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(title.waitForExistence(timeout: 10))
        XCTAssertEqual(title.value as? String, "Plan the trip to Prague")
        XCTAssertEqual(summary.value as? String, "Train or car")
        XCTAssert(taskline.waitForValue(details, "Ask Anna about the dates"), "the details did not reach the core")
        XCTAssertEqual(app.popUpButtons["inspector.urgency"].value as? String, "High")
        XCTAssertEqual(pinned.value as? Int, 1, "pinning did not reach the core")
        XCTAssertEqual(status.value as? String, "Waiting")
        taskline.quit()
    }

    @MainActor
    func testSetsAndClearsAReviewWithoutAddingADeadline() throws {
        let taskline = try TestApp("review", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))

        app.typeKey("n", modifierFlags: .command)
        app.typeText("Review the proposal")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Review the proposal").firstMatch.waitForExistence(timeout: 30))
        app.typeKey("i", modifierFlags: [.option, .command])
        let form = app.descendants(matching: .any)["inspector"].firstMatch
        let edit = app.buttons["review.edit"]
        let deadline = app.popUpButtons["inspector.deadline.kind"]
        XCTAssert(deadline.waitForExistence(timeout: 10))
        let originalDeadline = deadline.value as? String
        XCTAssertNotNil(originalDeadline)

        taskline.reveal(edit, in: form)
        edit.click()
        let save = app.buttons["review.save"]
        XCTAssert(save.waitForExistence(timeout: 10))
        save.click()
        let resolve = app.buttons["review.resolve"]
        XCTAssert(resolve.waitForExistence(timeout: 10), "the saved review is not in the inspector")
        XCTAssertEqual(deadline.value as? String, originalDeadline, "review time changed the deadline")

        taskline.reveal(resolve, in: form)
        resolve.click()
        XCTAssert(resolve.waitForNonExistence(timeout: 10), "the reviewed condition is still open")
        XCTAssertEqual(app.popUpButtons["inspector.status"].value as? String, "Open")
        XCTAssertEqual(deadline.value as? String, originalDeadline)
    }

    /// The inspector without the mouse: Option+Cmd+I shows it, Tab moves
    /// through its text fields, Return saves, Escape puts the saved text
    /// back, and Option+Cmd+I hides it again.
    @MainActor
    func testTheInspectorFromTheKeyboard() throws {
        let taskline = try TestApp("inspector-keys", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("n", modifierFlags: .command)
        app.typeText("Plan the trip")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Plan the trip").firstMatch.waitForExistence(timeout: 30), "the task was not saved")

        app.typeKey("i", modifierFlags: [.option, .command])
        let title = app.textFields["inspector.title"]
        XCTAssert(title.waitForExistence(timeout: 10), "Option+Cmd+I did not show the inspector")
        let toggle = app.descendants(matching: .any)["toolbar.inspector"]
        XCTAssertEqual(toggle.value as? String, "Shown", "the toolbar button does not say the inspector shows")
        XCTAssert(tab(to: title, in: app), "Tab does not reach the title")
        app.typeKey("a", modifierFlags: .command)
        app.typeText("Plan the trip to Prague\r")
        XCTAssert(
            taskline.rows("Plan the trip to Prague").firstMatch.waitForExistence(timeout: 10),
            "Return did not save the title")

        let summary = app.textFields["inspector.excerpt"]
        XCTAssert(tab(to: summary, in: app), "Tab does not reach the summary")
        app.typeText("Train or car\r")
        app.typeKey("a", modifierFlags: .command)
        app.typeText("By bus")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.waitForValue(summary, "Train or car"), "Escape did not put the saved text back")

        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(title.waitForNonExistence(timeout: 10), "Option+Cmd+I did not hide the inspector")
        XCTAssertEqual(toggle.value as? String, "Hidden", "the toolbar button does not say the inspector is hidden")
        taskline.quit()
    }

    /// Return saves the title and leaves the focus in the field. Cmd+Z then
    /// undoes the change, and a second Cmd+Z does not type the old text
    /// back into the field, where leaving it would save it.
    @MainActor
    func testUndoAfterReturnUndoesTheChange() throws {
        let taskline = try TestApp("inspector-undo", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("n", modifierFlags: .command)
        app.typeText("Call the bank")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Call the bank").firstMatch.waitForExistence(timeout: 30), "the task was not saved")

        app.typeKey("i", modifierFlags: [.option, .command])
        let title = app.textFields["inspector.title"]
        XCTAssert(title.waitForExistence(timeout: 10), "Option+Cmd+I did not show the inspector")
        title.click()
        app.typeKey("a", modifierFlags: .command)
        app.typeText("Call the bank about the card\r")
        XCTAssert(
            taskline.rows("Call the bank about the card").firstMatch.waitForExistence(timeout: 10),
            "Return did not save the title")

        app.typeKey("z", modifierFlags: .command)
        XCTAssert(
            taskline.rows("Call the bank").firstMatch.waitForExistence(timeout: 10), "Cmd+Z did not undo the change")
        XCTAssert(taskline.waitForValue(title, "Call the bank"))
        app.typeKey("z", modifierFlags: .command)
        app.typeKey(.tab, modifierFlags: [])
        XCTAssertFalse(
            taskline.rows("Call the bank about the card").firstMatch.waitForExistence(timeout: 3),
            "the second Cmd+Z brought the typing back")
        XCTAssert(taskline.rows("Call the bank").firstMatch.exists)
        XCTAssertEqual(title.value as? String, "Call the bank")
        taskline.quit()
    }

    /// A deadline from the inspector: a date of today says so, a date and
    /// time chosen again stays as it is, Undo and Redo follow, a zone picked
    /// with Return in the search shows how the instant moved, and the
    /// deadline comes back from the core after a restart.
    @MainActor
    func testTheDeadlineEditor() throws {
        let taskline = try TestApp("inspector-deadline", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("n", modifierFlags: .command)
        app.typeText("Renew the lease")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Renew the lease").firstMatch.waitForExistence(timeout: 30), "the task was not saved")

        app.typeKey("i", modifierFlags: [.option, .command])
        let kind = app.popUpButtons["inspector.deadline.kind"]
        XCTAssert(kind.waitForExistence(timeout: 10), "the inspector shows no deadline")
        XCTAssertEqual(kind.value as? String, "None")
        let field = app.datePickers["inspector.deadline.date"]
        XCTAssertFalse(field.exists, "a task without a deadline shows a date field")

        choose("Date", in: kind, app: app)
        XCTAssert(field.waitForExistence(timeout: 10), "a date deadline shows no date field")
        XCTAssert(app.staticTexts["Due today"].waitForExistence(timeout: 10), "a deadline of today does not say so")

        choose("Date and Time", in: kind, app: app)
        XCTAssert(taskline.waitForValue(kind, "Date and Time"))
        // Choosing the shown kind again changes nothing, so one Cmd+Z goes
        // back to the date.
        choose("Date and Time", in: kind, app: app)
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(taskline.waitForValue(kind, "Date"), "choosing the shown kind again changed the deadline")
        app.typeKey("z", modifierFlags: [.shift, .command])
        XCTAssert(taskline.waitForValue(kind, "Date and Time"), "Shift+Cmd+Z did not redo the deadline")

        let zone = app.buttons["inspector.deadline.zone"]
        // Redo can scroll the time zone row above the visible form.
        let form = app.descendants(matching: .any)["inspector"].firstMatch
        taskline.reveal(zone, in: form)
        zone.click()
        let search = app.textFields["inspector.deadline.zoneSearch"]
        XCTAssert(search.waitForExistence(timeout: 5), "the time zone list did not open")
        search.click()
        app.typeText("Chatham")
        let chatham = app.buttons["Pacific/Chatham"].firstMatch
        XCTAssert(chatham.waitForExistence(timeout: 5), "the search did not find Pacific/Chatham")
        // Return picks the first match.
        app.typeKey(.return, modifierFlags: [])
        XCTAssert(
            app.staticTexts["inspector.deadline.shift"].waitForExistence(timeout: 10),
            "the zone change does not show how the instant moved")
        XCTAssertEqual(zone.label, "Time Zone")
        XCTAssertEqual(zone.value as? String, "Pacific/Chatham")

        taskline.quit()
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let row = taskline.rows("Renew the lease").firstMatch
        XCTAssert(row.waitForExistence(timeout: 30), "the task did not survive a restart")
        row.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(kind.waitForExistence(timeout: 10))
        XCTAssertEqual(kind.value as? String, "Date and Time", "the deadline did not reach the core")
        XCTAssertEqual(zone.value as? String, "Pacific/Chatham", "the time zone did not reach the core")

        choose("None", in: kind, app: app)
        XCTAssert(field.waitForNonExistence(timeout: 10), "removing the deadline left the date field")
        taskline.quit()
    }

    /// Presses Tab until the element has the keyboard focus.
    @MainActor
    private func tab(to element: XCUIElement, in app: XCUIApplication, limit: Int = 8) -> Bool {
        for _ in 0..<limit {
            if (element.value(forKey: "hasKeyboardFocus") as? Bool) == true { return true }
            app.typeKey(.tab, modifierFlags: [])
        }
        return (element.value(forKey: "hasKeyboardFocus") as? Bool) == true
    }

    /// Picks an item of a pop-up button by its title.
    @MainActor
    private func choose(_ item: String, in popUp: XCUIElement, app: XCUIApplication) {
        XCTAssert(popUp.waitForExistence(timeout: 10), "no pop-up button \(popUp.identifier)")
        popUp.click()
        let menuItem = app.menuItems[item]
        XCTAssert(menuItem.waitForExistence(timeout: 5), "the pop-up button has no item \(item)")
        menuItem.click()
    }
}
