import XCTest

/// Open Quickly, the context card, Park and Resume (docs/ux.md §3, §4).
/// The step counts of docs/ux.md §8 are asserted here; their latency is
/// ContextPerformanceTests'.
final class OpenQuicklyTests: XCTestCase {
    /// Tasks the tests capture, then resume.
    private static let titles = [
        "Renew the passport", "Call the landlord", "Book the dentist", "Plan the offsite", "Buy printer ink",
    ]

    override func setUp() {
        continueAfterFailure = false
    }

    /// Each of the five most recently resumed contexts shows its card one
    /// keystroke after the shortcut, Cmd+1 for the latest to Cmd+5, within
    /// the three of "Switch to a recent context".
    @MainActor
    func testARecentContextsCardIsOneKeystrokeAway() throws {
        let taskline = try TestApp("oq-recent", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.capture(Self.titles)
        for title in Self.titles {
            taskline.resume(title)
        }
        for (index, title) in Self.titles.reversed().enumerated() {
            taskline.openQuickly()
            taskline.app.typeKey("\(index + 1)", modifierFlags: .command)
            taskline.expectCard(title)
            taskline.closeOpenQuicklyCard()
        }
        // With no word the recent contexts come first, the latest on top:
        // Return alone opens its card.
        taskline.openQuickly()
        taskline.app.typeKey(.return, modifierFlags: [])
        taskline.expectCard(Self.titles[4])
        taskline.quit()
    }

    /// Typing filters, the arrows move, and Return opens the selected
    /// task's card; Escape goes back to the list and closes it.
    @MainActor
    func testTypingFindsATaskAndReturnShowsItsCard() throws {
        let taskline = try TestApp("oq-search", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.capture(["Renew the passport", "Renew the lease"])
        taskline.openQuickly()
        app.typeText("renew")
        let rows = app.buttons.matching(identifier: "openQuickly.row")
        XCTAssert(rows.element(boundBy: 1).waitForExistence(timeout: 10), "the search did not list both tasks")
        // The list order is the store's; the card must be the second row's.
        let second = rows.element(boundBy: 1).label
        let expected = try XCTUnwrap(
            ["Renew the passport", "Renew the lease"].first { second.hasPrefix($0) }, "the second row is \(second)")
        app.typeKey(.downArrow, modifierFlags: [])
        app.typeKey(.return, modifierFlags: [])
        taskline.expectCard(expected)
        XCTAssert(app.buttons["context.start"].exists, "an open task's card offers no Start")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(rows.firstMatch.waitForExistence(timeout: 10), "Escape did not go back to the list")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.openQuicklyField.waitForNonExistence(timeout: 10), "Escape did not close the panel")
        taskline.quit()
    }

    /// Return runs a command, here Settings; Cmd+R on a command row does
    /// nothing.
    @MainActor
    func testACommandRunsOnReturnAndCommandRSkipsIt() throws {
        let taskline = try TestApp("oq-command", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.openQuickly()
        app.typeText("settings")
        app.typeKey("r", modifierFlags: .command)
        XCTAssert(taskline.openQuicklyField.exists, "Cmd+R on a command closed the panel")
        XCTAssertFalse(app.descendants(matching: .any)["context.card"].exists, "Cmd+R on a command showed a card")
        app.typeKey(.return, modifierFlags: [])
        let recorder = app.descendants(matching: .any)["settings.quickCaptureShortcut"]
        XCTAssert(recorder.waitForExistence(timeout: 15), "the Settings command did not open Settings")
        XCTAssert(taskline.openQuicklyField.waitForNonExistence(timeout: 10), "running a command left the panel")
        taskline.quit()
    }

    /// Park from the card saves the note on Return; the card, the popover
    /// and the inspector show it, and the task's status does not change.
    @MainActor
    func testParkSavesTheNoteWhereverItShows() throws {
        let taskline = try TestApp("oq-park", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.capture(["Renew the passport"])
        taskline.resume("Renew the passport")
        taskline.openQuickly()
        app.typeKey("1", modifierFlags: .command)
        taskline.expectCard("Renew the passport")
        app.typeKey("l", modifierFlags: .command)
        // The panel must give this field the keyboard without a click.
        let field = app.descendants(matching: .any)["park.field"]
        XCTAssert(field.waitForExistence(timeout: 10), "Cmd+L did not open the park field")
        app.typeText("Paused at the application")
        app.typeKey(.return, modifierFlags: .option)
        app.typeText("Next: book the photo")
        XCTAssertTrue(taskline.waitForValue(field, "Paused at the application\nNext: book the photo"))
        app.typeKey(.return, modifierFlags: [])
        XCTAssert(field.waitForNonExistence(timeout: 10), "Return did not save the note")
        let note = app.descendants(matching: .any).matching(identifier: "context.note")
            .matching(NSPredicate(format: "label CONTAINS %@ OR value CONTAINS %@", "book the photo", "book the photo"))
        XCTAssert(note.firstMatch.waitForExistence(timeout: 10), "the card does not show the note")
        taskline.closeOpenQuicklyCard()

        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        XCTAssert(
            app.descendants(matching: .any)["menu.currentContext"].waitForExistence(timeout: 10),
            "the popover does not show the current context first")
        XCTAssert(note.firstMatch.waitForExistence(timeout: 10), "the popover does not show the note")
        taskline.closeMenu()

        taskline.showWindowWithAllTasks()
        taskline.rows("Renew the passport").firstMatch.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(note.firstMatch.waitForExistence(timeout: 10), "the inspector does not show the note")
        XCTAssertEqual(app.popUpButtons["inspector.status"].value as? String, "Open", "Park changed the status")
        taskline.quit()
    }

    /// The global shortcut opens Open Quickly over another app without
    /// activating Taskline, and Escape closes it.
    @MainActor
    func testTheGlobalShortcutOpensItOverAnotherApp() throws {
        let taskline = try TestApp("oq-global", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useOpenQuicklyShortcut()
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.app.typeKey("w", modifierFlags: .command)
        let front = taskline.bringFinderToFront()

        front.typeKey("k", modifierFlags: [.control, .shift, .command])
        XCTAssert(taskline.openQuicklyField.waitForExistence(timeout: 10), "the shortcut did not open Open Quickly")
        taskline.expect("opening Open Quickly activated Taskline", timeout: 2) { !$0.isActive }
        front.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.openQuicklyField.waitForNonExistence(timeout: 10), "Escape did not close Open Quickly")
        taskline.expect("closing Open Quickly activated Taskline", timeout: 2) { !$0.isActive }
        taskline.quit()
    }

    /// Adding a fact and acknowledging it in Changes leaves the task open.
    /// The local helper retains both the fact and the acknowledgement on relaunch.
    @MainActor
    func testContextFactStaysAfterItsExactChangeIsSeen() throws {
        let taskline = try TestApp("oq-changes", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        let title = "Renew the passport"
        let fact = "Appointments open on Thursdays."
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.capture([title])
        taskline.openQuicklyCard(title)

        let facts = app.buttons["context.facts"]
        XCTAssert(facts.waitForExistence(timeout: 10))
        facts.click()
        let add = app.buttons["context.fact.add"]
        XCTAssert(add.waitForExistence(timeout: 10))
        add.click()
        let input = app.descendants(matching: .any)["context.fact.text"]
        XCTAssert(input.waitForExistence(timeout: 10))
        input.click()
        input.typeText(fact)
        app.buttons["context.fact.save"].click()
        XCTAssert(input.waitForNonExistence(timeout: 10), "the fact was not saved")
        facts.click()

        let changes = app.buttons["context.changes"]
        changes.click()
        let seen = app.buttons["context.change.seen"]
        XCTAssert(seen.waitForExistence(timeout: 10), "the fact did not create an unread change")
        XCTAssert(app.staticTexts[fact].exists, "the unread change is a different fact")
        seen.click()
        let empty = app.staticTexts["No changes in the review queue."]
        XCTAssert(empty.waitForExistence(timeout: 10), "the change stayed unread")
        XCTAssert(app.buttons["context.start"].exists, "acknowledging the fact changed the task status")

        taskline.quit()
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.openQuicklyCard(title)
        changes.click()
        XCTAssert(empty.waitForExistence(timeout: 10), "relaunch replayed the acknowledged change")
        changes.click()
        facts.click()
        XCTAssert(app.staticTexts[fact].waitForExistence(timeout: 10), "relaunch lost the fact")
        taskline.quit()
    }
}

extension TestApp {
    var openQuicklyField: XCUIElement { app.searchFields["openQuickly.field"] }

    /// Sets ⌃⇧⌘K as the Open Quickly shortcut for the run, as
    /// useQuickCaptureShortcut sets ⌃⇧⌘J.
    func useOpenQuicklyShortcut() {
        app.launchArguments += [
            "-KeyboardShortcuts_openQuickly", #""{\"carbonKeyCode\":40,\"carbonModifiers\":4864}""#,
        ]
    }

    /// Saves tasks through the main window's capture field.
    func capture(_ titles: [String]) {
        for title in titles {
            windowCapture.click()
            app.typeText(title)
            app.typeKey(.return, modifierFlags: .command)
            XCTAssert(rows(title).firstMatch.waitForExistence(timeout: 30), "“\(title)” was not saved")
        }
    }

    /// Shift+Cmd+O, with the search field focused.
    func openQuickly() {
        app.typeKey("o", modifierFlags: [.shift, .command])
        XCTAssert(openQuicklyField.waitForExistence(timeout: 10), "Shift+Cmd+O did not open Open Quickly")
        expectOpenQuicklyFocus()
    }

    /// The first Escape returns from a card to the list. Wait for the
    /// search field to take the focus before sending the second Escape.
    func closeOpenQuicklyCard() {
        app.typeKey(.escape, modifierFlags: [])
        let row = app.buttons.matching(identifier: "openQuickly.row").firstMatch
        XCTAssert(row.waitForExistence(timeout: 10), "Escape did not leave the card")
        expectOpenQuicklyFocus()
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(openQuicklyField.waitForNonExistence(timeout: 10), "Escape did not close the panel")
    }

    func expectOpenQuicklyFocus() {
        let focused = XCTNSPredicateExpectation(
            predicate: NSPredicate(format: "hasKeyboardFocus == true"), object: openQuicklyField)
        XCTAssertEqual(XCTWaiter().wait(for: [focused], timeout: 5), .completed, "the search field has no focus")
        XCTAssertFalse(app.windows["SafariPlatformSupportAutoCompleteWindow"].exists, "AutoFill covered the search")
    }

    func openQuicklyCard(_ title: String) {
        openQuickly()
        app.typeText(title)
        let row = app.buttons.matching(identifier: "openQuickly.row")
            .matching(NSPredicate(format: "label BEGINSWITH %@", title)).firstMatch
        XCTAssert(row.waitForExistence(timeout: 10), "Open Quickly did not find “\(title)”")
        row.click()
        expectCard(title)
    }

    /// Resumes the task titled title through Open Quickly: the title, then
    /// Cmd+R, which resumes the selected row and closes the panel.
    func resume(_ title: String) {
        openQuickly()
        app.typeText(title)
        let row = app.buttons.matching(identifier: "openQuickly.row")
            .matching(NSPredicate(format: "label BEGINSWITH %@", title)).firstMatch
        XCTAssert(row.waitForExistence(timeout: 10), "Open Quickly did not find “\(title)”")
        app.typeKey("r", modifierFlags: .command)
        XCTAssert(openQuicklyField.waitForNonExistence(timeout: 10), "Cmd+R did not resume “\(title)”")
    }

    /// Waits for the card of title.
    func expectCard(_ title: String) {
        let card = app.descendants(matching: .any)["context.card"]
        XCTAssert(card.waitForExistence(timeout: 10), "no card for “\(title)”")
        let heading = app.staticTexts["context.title"]
        XCTAssert(heading.waitForExistence(timeout: 10), "the card has no title")
        XCTAssertEqual(heading.label, title, "the card is not the one of “\(title)”")
    }
}
