import XCTest

/// The proposal fixture has a retained GitHub issue. Its synthetic key
/// has no secret or remaining budget, so these reviews stay local.
final class AssistanceUITests: XCTestCase {
    @MainActor
    private func started(_ name: String) throws -> TestApp {
        continueAfterFailure = false
        let taskline = try TestApp(name, welcomeShown: true, seed: .proposal)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        return taskline
    }

    @MainActor
    private func openNote(_ taskline: TestApp) {
        let app = taskline.app
        app.typeKey("w", modifierFlags: .command)
        taskline.openPanel(from: taskline.bringFinderToFront())
        let remind = app.descendants(matching: .any).matching(NSPredicate(format: "label == %@", "Remind")).firstMatch
        XCTAssert(remind.waitForExistence(timeout: 10))
        remind.click()
        taskline.panelCapture.click()
        let title = "Review the broken login"
        taskline.panelCapture.typeText(title + "\r")
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10))
        taskline.showWindowWithAllTasks()
        let row = taskline.rows(title).firstMatch
        XCTAssert(row.waitForExistence(timeout: 30))
        row.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(app.staticTexts["Information to Collect"].waitForExistence(timeout: 10))
    }

    @MainActor
    func testExcludedSourceDoesNotOfferItsRetainedEvidence() throws {
        let taskline = try started("note-exclusions")
        let app = taskline.app
        app.typeKey(",", modifierFlags: .command)
        let form = app.descendants(matching: .any)["settings.form"].firstMatch
        XCTAssert(form.waitForExistence(timeout: 10))
        let coverage = app.buttons["settings.sourceCoverage"]
        taskline.reveal(coverage, in: form)
        coverage.click()
        let settings = app.buttons["sources.assistance"]
        XCTAssert(settings.waitForExistence(timeout: 10))
        settings.click()
        let source = app.checkBoxes.matching(
            NSPredicate(format: "identifier BEGINSWITH %@", "assistance.option.source/")
        ).firstMatch
        XCTAssert(source.waitForExistence(timeout: 10))
        source.click()
        let disabled = XCTNSPredicateExpectation(
            predicate: NSPredicate(format: "(value == %@ OR value == %@) AND enabled == true", "0", NSNumber(value: 0)),
            object: source)
        XCTAssertEqual(XCTWaiter.wait(for: [disabled], timeout: 10), .completed)
        let back = app.buttons["assistance.back"]
        XCTAssert(back.waitForExistence(timeout: 10))
        back.click()
        XCTAssert(settings.waitForExistence(timeout: 10))
        app.typeKey(.escape, modifierFlags: [])
        XCTAssert(settings.waitForNonExistence(timeout: 10))
        app.typeKey("w", modifierFlags: .command)
        XCTAssert(form.waitForNonExistence(timeout: 10))
        openNote(taskline)
        XCTAssert(app.staticTexts["No Eligible Sources"].waitForExistence(timeout: 10))
        XCTAssertFalse(app.buttons["Attach Evidence"].exists)
        taskline.quit()
    }

    @MainActor
    func testAttachReviewedLink() throws {
        let taskline = try started("note-attach")
        openNote(taskline)
        let app = taskline.app
        let attach = app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH %@", "gather.attach.")).firstMatch
        XCTAssert(attach.waitForExistence(timeout: 10))
        XCTAssert(taskline.titles("Fix the broken login link").firstMatch.exists)
        taskline.reveal(attach, in: app.descendants(matching: .any)["inspector"].firstMatch)
        attach.click()
        XCTAssert(attach.waitForNonExistence(timeout: 10))
        XCTAssert(app.staticTexts["Collected"].waitForExistence(timeout: 10))
        XCTAssertEqual(taskline.rows("Review the broken login").count, 1)
        taskline.quit()
    }

    @MainActor
    func testDismissRetainedProposal() throws {
        let taskline = try started("note-dismiss")
        openNote(taskline)
        let app = taskline.app
        let dismiss = app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH %@", "gather.dismiss."))
            .firstMatch
        XCTAssert(dismiss.waitForExistence(timeout: 10))
        taskline.reveal(dismiss, in: app.descendants(matching: .any)["inspector"].firstMatch)
        dismiss.click()
        XCTAssert(dismiss.waitForNonExistence(timeout: 10))
        XCTAssertEqual(taskline.rows("Review the broken login").count, 1)
        XCTAssertFalse(app.staticTexts["Collected"].exists)
        taskline.quit()
    }
}
