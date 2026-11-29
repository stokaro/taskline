import XCTest

/// Find any task over a store of 10,000 tasks, against the budget of
/// docs/ux.md §8: first results under 200 ms. The test types words into
/// the main window's search field one key at a time. The app, started with
/// TASKLINE_MEASURE_SEARCH, logs each search with a word, from the key to
/// its results laid out, as a `search` line with the number of tasks found
/// (Taskline/Metrics.swift); the UI lane computes the percentiles of the 30
/// and more after a cold search and three warm-up runs, and fails the run
/// when the 95th is over budget or a search found nothing. The test asks
/// XCTest about no element once the list is loading: a query over
/// thousands of rows times out.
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
        app.launchEnvironment["TASKLINE_MEASURE_SEARCH"] = "1"
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        // The first page of the list arrives at once and the other pages
        // within seconds; the searches start once all are there.
        RunLoop.current.run(until: Date.now.addingTimeInterval(20))
        app.typeKey("f", modifierFlags: .command)
        for word in Self.words {
            for character in word {
                app.typeKey(String(character), modifierFlags: [])
            }
            // Clearing the field searches nothing, so it is not measured.
            app.typeKey("a", modifierFlags: .command)
            app.typeKey(.delete, modifierFlags: [])
        }
        taskline.quit()
    }
}
