import XCTest

/// Apple's automated accessibility audits of each surface (docs/ux.md §6).
/// They find common defects such as missing labels, low contrast, clipped
/// text and small hit regions; they do not prove the app accessible
/// (docs/quality-and-testing.md §5.2), and no issue is waived here.
final class AccessibilityAuditTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = true
    }

    @MainActor
    private func audit(_ app: XCUIApplication, _ surface: String) throws {
        let skips = AppKitFindings(app)
        try app.performAccessibilityAudit { issue in
            let element = issue.element.map { "\($0.elementType) \"\($0.identifier)\" \"\($0.label)\"" } ?? "no element"
            if skips.takes(issue) {
                print("accessibility audit, \(surface): skipped \(issue.compactDescription) at \(element) (AppKit)")
                return true
            }
            print("accessibility audit, \(surface): \(issue.compactDescription) at \(element)")
            return false
        }
    }

    /// The two findings that come from what AppKit draws, not the app.
    ///
    /// While a text field has the keyboard focus, AppKit's field editor
    /// edits it, and the audit finds an element that is not among its
    /// parent's children, without naming it. A plain SwiftUI text field in
    /// a test window gives it once the field has the focus and not before,
    /// and each surface here gives it exactly while one of its fields has
    /// the focus. There is one field editor, so only one such finding is
    /// skipped; a second fails the test.
    ///
    /// The title of a window with a toolbar is AppKit's text, which spans
    /// the toolbar from the sidebar button to the inspector button. With
    /// the inspector shown, that frame lies over two backgrounds, and the
    /// audit compares the two backgrounds with each other instead of the
    /// text with either; the title itself is the system's color on them.
    @MainActor
    private final class AppKitFindings {
        private let editing: Bool
        /// The title and toolbar frame of each window that has a toolbar.
        private let titles: [(String, CGRect)]
        private var fieldEditorSkipped = false

        init(_ app: XCUIApplication) {
            editing = app.textFields.matching(NSPredicate(format: "hasKeyboardFocus == true")).firstMatch.exists
            titles = app.windows.allElementsBoundByIndex.compactMap { window in
                let toolbar = window.toolbars.firstMatch
                return toolbar.exists ? (window.title, toolbar.frame) : nil
            }
        }

        func takes(_ issue: XCUIAccessibilityAuditIssue) -> Bool {
            switch issue.auditType {
            case .parentChild:
                guard editing, issue.element == nil, !fieldEditorSkipped else { return false }
                fieldEditorSkipped = true
                return true
            case .contrast:
                guard let element = issue.element, element.elementType == .staticText, element.identifier.isEmpty,
                    let text = element.value as? String
                else { return false }
                return titles.contains { title, toolbar in title == text && toolbar.contains(element.frame) }
            default:
                return false
            }
        }
    }

    @MainActor
    func testTheWelcomeWindow() throws {
        let taskline = try TestApp("audit-welcome")
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.app.launch()
        XCTAssert(taskline.getStarted.waitForExistence(timeout: 15))
        try audit(taskline.app, "welcome window")
        taskline.quit()
    }

    /// Settings, opened with Cmd+, after the main window closed.
    @MainActor
    func testTheSettingsWindow() throws {
        let taskline = try TestApp("audit-settings", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        app.typeKey(",", modifierFlags: .command)
        let dockIcon = app.descendants(matching: .any)["settings.dockIcon"]
        XCTAssert(dockIcon.waitForExistence(timeout: 10), "Cmd+, did not open Settings")
        try audit(app, "settings window")
        app.typeKey("w", modifierFlags: .command)
        taskline.quit()
    }

    /// The quick capture panel, opened with File > Quick Capture after the
    /// main window closed.
    @MainActor
    func testTheQuickCapturePanel() throws {
        let taskline = try TestApp("audit-panel", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        app.menuBars.menuBarItems["File"].click()
        app.menuItems["Quick Capture"].click()
        XCTAssert(app.textFields["capture.panel"].waitForExistence(timeout: 10), "the panel did not open")
        try audit(app, "quick capture panel")
        app.typeKey(.escape, modifierFlags: [])
        taskline.quit()
    }

    @MainActor
    func testTheMainWindowWithTasks() throws {
        let taskline = try TestApp("audit-window", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        for title in ["Call the bank", "Read the lease"] {
            app.typeText(title + "\r")
            XCTAssert(app.staticTexts["capture.saved"].waitForExistence(timeout: 30))
        }
        taskline.showAllTasks()
        XCTAssert(taskline.titles("Read the lease").firstMatch.waitForExistence(timeout: 10))
        try audit(app, "main window")
        taskline.quit()
    }

    @MainActor
    func testTheInspector() throws {
        let taskline = try TestApp("audit-inspector", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeText("Call the bank")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Call the bank").firstMatch.waitForExistence(timeout: 30), "the task was not saved")
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(app.textViews["inspector.details"].waitForExistence(timeout: 10), "the inspector did not open")
        try audit(app, "inspector")
        taskline.quit()
    }

    /// The states that change how a row or a field is drawn: an overdue
    /// deadline, the urgent and high urgency markers, a completed row, and
    /// the errors of the capture field and of an inspector field. The lane
    /// seeds the tasks; the app keeps the row completed here for the length
    /// of the audit. The inspector shows a plain task, so the selected row,
    /// whose background is not the window's, holds no colored text.
    @MainActor
    func testTheTaskStates() throws {
        let taskline = try TestApp("audit-states", welcomeShown: true, seed: .states, keepsCompletedRows: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        // Return in the empty field says why nothing was saved.
        app.typeKey(.return, modifierFlags: [])
        XCTAssert(app.staticTexts["capture.problem"].waitForExistence(timeout: 10), "the capture field shows no error")

        taskline.showAllTasks()
        let done = taskline.rows("Water the plants").firstMatch
        XCTAssert(done.waitForExistence(timeout: 30), "the seeded tasks did not load")
        let complete = done.buttons["task.complete"]
        complete.click()
        XCTAssert(taskline.waitForValue(complete, "Completed"), "the row does not show the completion")

        taskline.rows("Book the dentist").firstMatch.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let title = app.textFields["inspector.title"]
        XCTAssert(title.waitForExistence(timeout: 10), "Option+Cmd+I did not show the inspector")
        title.click()
        app.typeKey("a", modifierFlags: .command)
        app.typeKey(.delete, modifierFlags: [])
        app.typeKey(.return, modifierFlags: [])
        XCTAssert(app.staticTexts["inspector.problem"].waitForExistence(timeout: 10), "the empty title shows no error")

        let elements = app.descendants(matching: .any)
        // The deadline is a text, and SwiftUI reports a text's accessibility
        // label as its value (TestApp.titles).
        XCTAssert(
            elements.matching(NSPredicate(format: "label BEGINSWITH %@ OR value BEGINSWITH %@", "Overdue", "Overdue"))
                .firstMatch.exists,
            "no row shows an overdue deadline")
        for marker in ["Urgent", "High priority"] {
            XCTAssert(
                elements.matching(NSPredicate(format: "label == %@", marker)).firstMatch.exists,
                "no row shows the marker \(marker)")
        }
        XCTAssert(app.staticTexts["capture.problem"].exists, "the capture field's error went away")
        try audit(app, "task states")
        XCTAssertEqual(complete.value as? String, "Completed", "the completed row left the list during the audit")
        taskline.quit()
    }

    @MainActor
    func testTheMenuPopover() throws {
        let taskline = try TestApp("audit-menu", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        try audit(app, "menu popover")
        taskline.closeMenu()
        taskline.quit()
    }

    /// The deadline section with a date and time, and its time zone list.
    @MainActor
    func testTheDeadlineEditor() throws {
        let taskline = try TestApp("audit-deadline", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeText("Renew the lease")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Renew the lease").firstMatch.waitForExistence(timeout: 30), "the task was not saved")
        app.typeKey("i", modifierFlags: [.option, .command])
        let kind = app.popUpButtons["inspector.deadline.kind"]
        XCTAssert(kind.waitForExistence(timeout: 10), "the inspector did not open")
        kind.click()
        app.menuItems["Date and Time"].click()
        XCTAssert(app.datePickers["inspector.deadline.date"].waitForExistence(timeout: 10), "no date field")
        try audit(app, "deadline editor")
        app.buttons["inspector.deadline.zone"].click()
        let search = app.textFields["inspector.deadline.zoneSearch"]
        XCTAssert(search.waitForExistence(timeout: 5), "the time zone list did not open")
        try audit(app, "time zone list")
        app.typeKey(.escape, modifierFlags: [])
        taskline.quit()
    }
}
