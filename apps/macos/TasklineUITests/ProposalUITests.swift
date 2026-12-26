import XCTest

/// Inbox offers the proposals of connected sources for review, and an
/// accepted one becomes a task there (docs/product.md, "Capture work from a
/// source").
final class ProposalUITests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testAProposalIsReviewedInInbox() throws {
        let taskline = try TestApp("proposal", welcomeShown: true, seed: .proposal)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.descendants(matching: .any)["sidebar.inbox"].click()
        XCTAssert(taskline.rows("Water the plants").firstMatch.waitForExistence(timeout: 30), "the store did not load")
        let title = "Fix the broken login link"
        XCTAssertFalse(taskline.rows(title).firstMatch.exists, "a proposal is no task before it is accepted")

        let review = app.buttons["inbox.reviewProposals"]
        XCTAssert(review.waitForExistence(timeout: 30), "Inbox does not offer the proposal")
        review.click()
        let accept = app.buttons["Add to Inbox"]
        XCTAssert(accept.waitForExistence(timeout: 10), "the review did not open")
        XCTAssert(taskline.titles(title).firstMatch.exists, "the review does not name the evidence")
        accept.click()
        XCTAssert(accept.waitForNonExistence(timeout: 10), "the accepted proposal is still pending")
        app.buttons["Done"].click()
        XCTAssert(taskline.rows(title).firstMatch.waitForExistence(timeout: 10), "the proposal did not become a task")
        XCTAssert(review.waitForNonExistence(timeout: 10), "Inbox offers a review of nothing")
        taskline.quit()
    }
}
