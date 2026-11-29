import XCTest

/// Find any task over a store of 10,000 tasks, against the budget of
/// docs/ux.md §8: first results under 200 ms. The test types words into
/// the main window's search field one key at a time. The app logs each
/// search with a word, from the key to its results laid out, as a `search`
/// line (Taskline/Metrics.swift); the UI lane computes the percentiles of
/// the 30 and more after a cold search and three warm-up runs, and fails
/// the run when the 95th is over budget.
final class SearchPerformanceTests: XCTestCase {
    /// Words of the seeded titles (scripts/seed-store.py): 38 searches.
    private static let words = ["passport", "landlord", "dentist", "renew", "offsite", "ink"]

    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testSearchingTenThousandTasks() throws {
        let taskline = try TestApp("perf-search", welcomeShown: true, seed: .tasks(10000))
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        // The first page of the list holds the first task, which is pinned
        // and comes first; the other pages follow within seconds.
        let first = taskline.rows("Call the dentist #1").firstMatch
        XCTAssert(first.waitForExistence(timeout: 60), "the list did not load")
        RunLoop.current.run(until: Date.now.addingTimeInterval(10))
        app.typeKey("f", modifierFlags: .command)
        let search = app.searchFields.firstMatch
        XCTAssert(search.waitForExistence(timeout: 10), "the window has no search field")
        for word in Self.words {
            for character in word {
                app.typeKey(String(character), modifierFlags: [])
            }
            XCTAssertEqual(search.value as? String, word)
            XCTAssertFalse(app.descendants(matching: .any)["search.empty"].exists, "\(word) found no task")
            // Clearing the field searches nothing, so it is not measured.
            app.typeKey("a", modifierFlags: .command)
            app.typeKey(.delete, modifierFlags: [])
        }
        taskline.quit()
    }
}
