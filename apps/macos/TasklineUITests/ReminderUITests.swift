import XCTest

/// Reminders in the app (docs/notifications.md): the inspector's editor,
/// the Task menu's commands, which are the keyboard path, and what the app
/// shows while notifications are not allowed. The app runs with a fixed
/// notification permission (TASKLINE_NOTIFICATION_PERMISSION), since a
/// runner's own cannot be set; the system's prompt and a real banner are
/// manual checks (docs/quality-and-testing.md §5.1).
final class ReminderUITests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// Launches with the permission, captures a task and shows it in the
    /// inspector.
    @MainActor
    private func launch(_ name: String, permission: String, title: String) throws -> TestApp {
        let taskline = try TestApp(name, welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launchEnvironment["TASKLINE_NOTIFICATION_PERMISSION"] = permission
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("n", modifierFlags: .command)
        app.typeText(title)
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows(title).firstMatch.waitForExistence(timeout: 30), "the task was not saved")
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(app.textFields["inspector.title"].waitForExistence(timeout: 10), "the inspector did not show")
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

    /// Adds a reminder for tomorrow, allows notifications from the banner,
    /// removes the reminder and undoes that, adds one through the picker,
    /// and snoozes the task and ends the snooze.
    @MainActor
    func testTheReminderEditor() throws {
        let taskline = try launch("reminders", permission: "notDetermined", title: "Call the dentist")
        let app = taskline.app
        let reminder = element("inspector.reminder", in: app)
        XCTAssertFalse(reminder.exists, "a new task has no reminder")
        XCTAssertFalse(element("reminders.notAsked", in: app).exists, "nothing asks for permission before a reminder")

        chooseTaskCommand("Remind Tomorrow", in: app)
        XCTAssert(reminder.waitForExistence(timeout: 10), "Task > Remind Tomorrow added no reminder")
        // The reminder is saved first; only then the app offers to ask.
        let allow = element("reminders.permission.allow", in: app)
        XCTAssert(allow.waitForExistence(timeout: 10), "no banner offers to allow notifications")
        allow.click()
        XCTAssert(allow.waitForNonExistence(timeout: 10), "the banner stayed after notifications were allowed")

        element("inspector.reminder.remove", in: app).click()
        XCTAssert(reminder.waitForNonExistence(timeout: 10), "the reminder was not removed")
        app.typeKey("z", modifierFlags: .command)
        XCTAssert(reminder.waitForExistence(timeout: 10), "Cmd+Z did not bring the reminder back")

        // The picker: Return takes its default, tomorrow at 09:00.
        element("inspector.reminder.add", in: app).click()
        let custom = app.menuItems["Custom…"]
        XCTAssert(custom.waitForExistence(timeout: 5), "the Add Reminder menu has no Custom…")
        custom.click()
        let set = element("reminder.picker.set", in: app)
        XCTAssert(set.waitForExistence(timeout: 10), "the picker did not open")
        app.typeKey(.return, modifierFlags: [])
        XCTAssert(set.waitForNonExistence(timeout: 10), "Return did not close the picker")
        let reminders = app.descendants(matching: .any).matching(identifier: "inspector.reminder")
        let two = XCTNSPredicateExpectation(predicate: NSPredicate(format: "count == 2"), object: reminders)
        XCTAssertEqual(XCTWaiter.wait(for: [two], timeout: 10), .completed, "the picker added no second reminder")

        let snoozed = element("inspector.snoozed", in: app)
        chooseTaskCommand("Snooze 1 Hour", in: app)
        XCTAssert(snoozed.waitForExistence(timeout: 10), "Task > Snooze 1 Hour did not snooze the task")
        XCTAssert(taskline.rows("Call the dentist").firstMatch.exists, "a snoozed task stays in its list")
        chooseTaskCommand("End Snooze", in: app)
        XCTAssert(snoozed.waitForNonExistence(timeout: 10), "Task > End Snooze did not end the snooze")

        element("inspector.snooze", in: app).click()
        let oneHour = app.menuItems["1 Hour"]
        XCTAssert(oneHour.waitForExistence(timeout: 5), "the inspector Snooze menu has no 1 Hour item")
        oneHour.click()
        XCTAssert(snoozed.waitForExistence(timeout: 10), "the inspector Snooze menu did not snooze the task")
    }

    /// With notifications denied, the window, the menu popover and Settings
    /// say so and offer the way to System Settings; the reminder is kept.
    @MainActor
    func testDeniedNotificationsAreShown() throws {
        let taskline = try launch("reminders-denied", permission: "denied", title: "Water the plants")
        let app = taskline.app
        chooseTaskCommand("Remind Tomorrow", in: app)
        XCTAssert(element("inspector.reminder", in: app).waitForExistence(timeout: 10), "the reminder was not kept")
        XCTAssert(
            element("reminders.denied", in: app).waitForExistence(timeout: 10), "the window does not say they are off")
        XCTAssert(element("reminders.permission.settings", in: app).exists, "no button leads to System Settings")
        XCTAssertFalse(element("reminders.permission.allow", in: app).exists, "the system would not ask again")

        app.typeKey(",", modifierFlags: .command)
        let status = element("settings.notifications", in: app)
        XCTAssert(status.waitForExistence(timeout: 10), "Settings did not open")
        XCTAssert(taskline.waitForValue(status, "Not allowed") || status.label == "Not allowed")
        XCTAssert(element("settings.notifications.denied", in: app).exists, "Settings does not explain the state")
        XCTAssert(element("settings.notifications.open", in: app).exists, "Settings offers no way to change it")
        let lifecycle = element("settings.notifications.quit", in: app)
        XCTAssert(lifecycle.waitForExistence(timeout: 5))
        let explanation = lifecycle.label + " " + (lifecycle.value as? String ?? "")
        XCTAssert(explanation.contains("After Quit"))
        XCTAssert(explanation.contains("Reopen Taskline"))
        app.typeKey("w", modifierFlags: .command)

        taskline.openMenu()
        let banners = app.descendants(matching: .any).matching(identifier: "reminders.denied")
        let both = XCTNSPredicateExpectation(predicate: NSPredicate(format: "count >= 2"), object: banners)
        XCTAssertEqual(XCTWaiter.wait(for: [both], timeout: 10), .completed, "the menu does not say they are off")
        taskline.closeMenu()
    }
}
