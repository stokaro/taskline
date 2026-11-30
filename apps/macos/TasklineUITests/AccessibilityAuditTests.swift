import XCTest

/// Apple's automated accessibility audits of each surface (docs/ux.md §6).
/// They find common defects such as missing labels, low contrast, clipped
/// text and small hit regions; they do not prove the app accessible
/// (docs/quality-and-testing.md §5.2). Every finding fails the test except
/// the few, each matched narrowly, that KnownFindings shows not to be the
/// app's.
final class AccessibilityAuditTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = true
    }

    @MainActor
    private func audit(_ app: XCUIApplication, _ surface: String) throws {
        let known = KnownFindings(app)
        try app.performAccessibilityAudit { issue in
            let element =
                issue.element.map { element in
                    let text = (element.value as? String).map { " value \"\($0)\"" } ?? ""
                    let names = "\"\(element.identifier)\" \"\(element.label)\"\(text)"
                    return "\(element.elementType) \(names) frame=\(element.frame)"
                } ?? "no element"
            let finding = "accessibility audit, \(surface): \(issue.compactDescription) at \(element)"
            switch known.verdict(on: issue) {
            case .appKit:
                print("\(finding): skipped (AppKit)")
                return true
            case .covered:
                print("\(finding): skipped, a popover covers it")
                return true
            case .measured(let measurement):
                print("\(finding): skipped, measured from its pixels: \(measurement.description)")
                return true
            case .fails(let measurement?):
                print("\(finding); measured from its pixels: \(measurement.description)")
                return false
            case .fails(nil):
                print(finding)
                return false
            }
        }
    }

    /// The findings that are not the app's: two that come from what AppKit
    /// draws, contrast that the audit misreads, and contrast of text that a
    /// popover covers.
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
    ///
    /// The contrast audit misreads small text whose frame starts between
    /// two points (Xcode 27.2, macOS 27). In a probe window, "Opens Quick
    /// Capture from any app." in the caption style, #5C5C5C on white
    /// (6.7:1), passed with its frame on a whole point and failed with it
    /// .25, .5 and .75 points lower; in the primary label color (about
    /// 15:1) it failed the same way. A text of a whole-point width passed
    /// at every offset. In the subheadline style, three of seven strings
    /// failed at .75 points. For a static text of one or two such lines
    /// whose frame starts between two points, the test therefore measures
    /// the contrast from the element's own screenshot at 2x
    /// (RenderedContrast, checked by RenderedContrastTests) and fails it
    /// below 4.5:1; any other contrast finding fails as before. This goes
    /// once Xcode measures such text correctly (docs/quality-and-testing.md
    /// §5.1).
    ///
    /// On a display at 1x, such as a CI runner's, the audit misreads text
    /// of any size: it failed "Renew the lease" in a selected row, whose
    /// own pixels show #242424 on #DCDCDC (11:1), and "Due", black on
    /// #F0F0F0. There the test measures every static text's contrast
    /// finding from its screenshot at 1x. Most of a stroke is antialiased
    /// at 1x, a mix of the text and background colors. Between grays the
    /// measured ratio is then at most the real one, and a pass holds; when
    /// the text or the background is colored, a mix can read higher, so
    /// such text needs 5.5:1 (RenderedContrast.chromaticMinimum).
    ///
    /// A popover can cover text of the window below, as the time zone list
    /// covers the inspector on a 1024x768 screen. The audit then reads the
    /// popover's pixels within that text's frame. A text that cannot be hit,
    /// lies within a popover and is not one of its texts is skipped; the
    /// surface without the popover audits it.
    @MainActor
    private final class KnownFindings {
        enum Verdict {
            case appKit
            case covered
            case measured(RenderedContrast.Measurement)
            case fails(RenderedContrast.Measurement?)
        }

        /// The line heights of one and two lines of the caption (10 pt)
        /// and subheadline (11 pt) styles.
        static let smallTextHeights: Set<CGFloat> = [13, 14, 26, 28]

        private let app: XCUIApplication
        private let editing: Bool
        /// The title and toolbar frame of each window that has a toolbar.
        private let titles: [(String, CGRect)]
        /// The frame of each popover and the frames of its texts, from one
        /// snapshot each rather than a query per text. They are taken at the
        /// first text that cannot be hit, after the audit read the frames it
        /// reports: taken before it, a popover still in its open animation,
        /// or a list in it that scrolled since, would hold its texts at other
        /// frames, and none of them would be recognized as the popover's.
        private lazy var popovers: [(frame: CGRect, texts: [CGRect])] = app.popovers.allElementsBoundByIndex
            .compactMap { popover in
                // A popover without a snapshot covers nothing: its findings fail.
                guard let snapshot = try? popover.snapshot() else { return nil }
                return (snapshot.frame, Self.textFrames(in: snapshot))
            }
        private var fieldEditorSkipped = false

        init(_ app: XCUIApplication) {
            self.app = app
            editing = app.textFields.matching(NSPredicate(format: "hasKeyboardFocus == true")).firstMatch.exists
            titles = app.windows.allElementsBoundByIndex.compactMap { window in
                let toolbar = window.toolbars.firstMatch
                return toolbar.exists ? (window.title, toolbar.frame) : nil
            }
        }

        private static func textFrames(in snapshot: any XCUIElementSnapshot) -> [CGRect] {
            snapshot.children.flatMap { child in
                (child.elementType == .staticText ? [child.frame] : []) + textFrames(in: child)
            }
        }

        func verdict(on issue: XCUIAccessibilityAuditIssue) -> Verdict {
            switch issue.auditType {
            case .parentChild:
                guard editing, issue.element == nil, !fieldEditorSkipped else { return .fails(nil) }
                fieldEditorSkipped = true
                return .appKit
            case .contrast:
                guard let element = issue.element, element.elementType == .staticText else { return .fails(nil) }
                let frame = element.frame
                if element.identifier.isEmpty, let text = element.value as? String,
                    titles.contains(where: { title, toolbar in title == text && toolbar.contains(frame) })
                {
                    return .appKit
                }
                if covered(element, frame) {
                    return .covered
                }
                let shot = element.screenshot().image.cgImage(forProposedRect: nil, context: nil, hints: nil)
                guard let shot, frame.width >= 1 else { return .fails(nil) }
                // The screenshot has the pixels of the display the text is on.
                let scale = (Double(shot.width) / frame.width).rounded()
                let misread =
                    scale == 1
                    || scale == 2 && Self.smallTextHeights.contains(frame.height)
                        && frame.minY != frame.minY.rounded(.down)
                guard misread, abs(Double(shot.width) - scale * frame.width) <= 2,
                    let measurement = RenderedContrast.measure(shot)
                else { return .fails(nil) }
                let minimum = RenderedContrast.minimum(for: measurement, scale: scale)
                return measurement.ratio >= minimum ? .measured(measurement) : .fails(measurement)
            default:
                return .fails(nil)
            }
        }

        /// Whether a popover covers the text at frame: the text cannot be
        /// hit, lies within the popover and is none of the popover's texts.
        /// A text of the popover is recognized by its frame alone, so a
        /// covered text never passes for one by having the same words.
        private func covered(_ element: XCUIElement, _ frame: CGRect) -> Bool {
            guard !element.isHittable, !popovers.isEmpty else { return false }
            return popovers.contains { popover in
                popover.frame.contains(frame) && !popover.texts.contains(frame)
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
        let form = app.descendants(matching: .any)["settings.form"].firstMatch
        let keys = app.buttons["settings.inferenceKeys"]
        taskline.reveal(keys, in: form)
        keys.click()
        let empty = app.staticTexts["inference.empty"]
        XCTAssert(empty.waitForExistence(timeout: 10), "AI key settings did not work without configured providers")
        try audit(app, "AI key settings")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(empty.waitForNonExistence(timeout: 5))
        let channels = app.buttons["settings.notificationChannels"]
        taskline.reveal(channels, in: form)
        channels.click()
        let channelEmpty = app.staticTexts["channels.empty"]
        XCTAssert(channelEmpty.waitForExistence(timeout: 10), "channel settings did not work without a Telegram bot")
        try audit(app, "notification channel settings")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(channelEmpty.waitForNonExistence(timeout: 5))
        let organizations = app.buttons["settings.organizations"]
        taskline.reveal(organizations, in: form)
        organizations.click()
        let organizationsEmpty = app.staticTexts["organizations.empty"]
        XCTAssert(organizationsEmpty.waitForExistence(timeout: 10), "organization settings are unavailable")
        app.buttons["organizations.add"].click()
        let organizationName = app.textFields["organizations.name"]
        XCTAssert(organizationName.waitForExistence(timeout: 10))
        organizationName.click()
        organizationName.typeText("Northwind Studio")
        app.buttons["organizations.save"].click()
        let personal = app.checkBoxes["organizations.personalSources"]
        XCTAssert(personal.waitForExistence(timeout: 10), "organization settings did not load the new organization")
        XCTAssertEqual(String(describing: personal.value ?? ""), "0", "sharing starts disabled")
        try audit(app, "organization settings")
        personal.click()
        let enabled = NSPredicate(format: "value == %@ OR value == %@", "1", NSNumber(value: 1))
        let status = XCTNSPredicateExpectation(predicate: enabled, object: personal)
        XCTAssertEqual(XCTWaiter.wait(for: [status], timeout: 10), .completed, "the policy change was not observed")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(personal.waitForNonExistence(timeout: 5))
        app.buttons["settings.sourceCoverage"].click()
        let sources = app.staticTexts["sources.empty"]
        XCTAssert(sources.waitForExistence(timeout: 10), "source coverage was unavailable in a local-only workspace")
        try audit(app, "source coverage settings")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(sources.waitForNonExistence(timeout: 5))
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

    /// The popover with a current context, which it shows first.
    @MainActor
    func testTheMenuPopoverWithACurrentContext() throws {
        let taskline = try TestApp("audit-menu-context", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.capture(["Renew the passport"])
        taskline.resume("Renew the passport")
        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        XCTAssert(app.descendants(matching: .any)["menu.currentContext"].waitForExistence(timeout: 10))
        try audit(app, "menu popover with a current context")
        taskline.closeMenu()
        taskline.quit()
    }

    /// Open Quickly with its list, a task's context card, and the card's
    /// park field.
    @MainActor
    func testOpenQuicklyAndTheContextCard() throws {
        let taskline = try TestApp("audit-open-quickly", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.capture(["Renew the passport", "Call the landlord"])
        taskline.resume("Renew the passport")
        app.typeKey("w", modifierFlags: .command)
        XCTAssert(taskline.windowCapture.waitForNonExistence(timeout: 10))
        taskline.openQuickly()
        XCTAssert(app.buttons["openQuickly.row"].waitForExistence(timeout: 10), "Open Quickly lists nothing")
        try audit(app, "Open Quickly")
        app.typeKey("1", modifierFlags: .command)
        taskline.expectCard("Renew the passport")
        try audit(app, "context card")
        app.typeKey("l", modifierFlags: .command)
        XCTAssert(app.descendants(matching: .any)["park.field"].waitForExistence(timeout: 10), "no park field")
        try audit(app, "park field")
        app.typeKey(.escape, modifierFlags: [])
        app.typeKey(.escape, modifierFlags: [])
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.openQuicklyField.waitForNonExistence(timeout: 10), "Escape did not close Open Quickly")
        taskline.quit()
    }

    /// The sheet that names a group, with the reason a name is refused,
    /// and the main window with a group and a subgroup in the sidebar and
    /// the inspector's Group.
    @MainActor
    func testTheGroups() throws {
        let taskline = try TestApp("audit-groups", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeText("Send the report")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(taskline.rows("Send the report").firstMatch.waitForExistence(timeout: 30), "the task was not saved")
        let newGroup = app.descendants(matching: .any)["sidebar.newGroup"]
        let name = app.textFields["group.name"]
        for title in ["Work", "Home"] {
            newGroup.click()
            XCTAssert(name.waitForExistence(timeout: 10), "New Group did not ask for a name")
            app.typeText(title + "\r")
            XCTAssert(name.waitForNonExistence(timeout: 10))
        }
        let home = taskline.groupRow("Home")
        XCTAssert(home.waitForExistence(timeout: 10), "the sidebar does not show the group")
        home.rightClick()
        app.menuItems["New Subgroup…"].click()
        XCTAssert(name.waitForExistence(timeout: 10))
        app.typeText("Errands\r")
        XCTAssert(name.waitForNonExistence(timeout: 10))

        newGroup.click()
        XCTAssert(name.waitForExistence(timeout: 10))
        app.typeText("work\r")
        XCTAssert(app.staticTexts["group.problem"].waitForExistence(timeout: 5), "a duplicate name gives no reason")
        try audit(app, "group sheet")
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(name.waitForNonExistence(timeout: 10))

        taskline.showAllTasks()
        taskline.rows("Send the report").firstMatch.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(app.popUpButtons["inspector.group"].waitForExistence(timeout: 10), "the inspector has no Group")
        try audit(app, "main window with groups")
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

    /// Completed with a task and its Reopen button, the menu popover with
    /// its list choice and search field, and the inspector's organization
    /// with the line that says where it comes from.
    @MainActor
    func testTheShelvesAndTheOrganization() throws {
        let taskline = try TestApp("audit-shelves", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let plants = taskline.rows("Water the plants").firstMatch
        XCTAssert(plants.waitForExistence(timeout: 30), "the store did not load")
        plants.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(app.popUpButtons["inspector.organization"].waitForExistence(timeout: 10), "no organization")
        try audit(app, "inspector with the organization")
        app.typeKey(.return, modifierFlags: .command)
        XCTAssert(plants.waitForNonExistence(timeout: 15), "the task was not completed")
        app.descendants(matching: .any)["sidebar.completed"].click()
        XCTAssert(app.buttons["shelf.bringBack"].firstMatch.waitForExistence(timeout: 10), "Completed is empty")
        try audit(app, "Completed")
        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        XCTAssert(app.textFields["menu.search"].waitForExistence(timeout: 5))
        try audit(app, "menu popover with search")
        taskline.closeMenu()
        taskline.quit()
    }

    /// Snoozed, and the inspector's links and contacts with the form that
    /// adds a link.
    @MainActor
    func testSnoozedAndTheReferences() throws {
        let taskline = try TestApp("audit-references", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let plants = taskline.rows("Water the plants").firstMatch
        XCTAssert(plants.waitForExistence(timeout: 30), "the store did not load")
        plants.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let addLink = app.buttons["inspector.addLink"]
        XCTAssert(addLink.waitForExistence(timeout: 10), "the inspector cannot add a link")
        addLink.click()
        let address = app.textFields["reference.address"]
        XCTAssert(address.waitForExistence(timeout: 5), "the form has no address field")
        try audit(app, "the form that adds a link")
        address.click()
        address.typeText("https://example.com\r")
        XCTAssert(
            app.descendants(matching: .any)["inspector.link"].waitForExistence(timeout: 10), "the link did not show")
        try audit(app, "inspector with a link")
        app.menuBars.menuBarItems["Task"].click()
        app.menuBars.menuItems["Snooze 1 Hour"].click()
        app.descendants(matching: .any)["sidebar.snoozed"].click()
        XCTAssert(app.buttons["shelf.bringBack"].firstMatch.waitForExistence(timeout: 10), "Snoozed is empty")
        try audit(app, "Snoozed")
        taskline.quit()
    }
}
