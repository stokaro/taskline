import XCTest

/// Open Quickly and the context card over a store of 10,000 tasks, against
/// the budgets of docs/ux.md §8: first results under 200 ms, as Find any
/// task budgets them, and the card of a recent context under 150 ms. The
/// app, started with TASKLINE_MEASURE_SEARCH, logs each search with a word
/// as an `open-quickly` line, from the key to its rows laid out, with the
/// number of rows, and each card as a `context-card` line, from the key
/// that asked for it to the card laid out with what the core returned
/// (Taskline/Metrics.swift). The UI lane computes the percentiles after a
/// cold run and three warm-up runs and fails when a 95th is over budget.
/// As in SearchPerformanceTests, the test asks XCTest about no element once
/// the list is loading: a query over thousands of rows times out.
final class ContextPerformanceTests: XCTestCase {
    /// Words of the seeded titles (scripts/seed-store.py): 38 searches.
    private static let words = ["passport", "landlord", "dentist", "renew", "offsite", "ink"]
    /// The cards opened: 36 measured after the cold one and three warm-up
    /// runs.
    private static let cards = 40

    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testOpenQuicklyAndTheContextCardOverTenThousandTasks() throws {
        let taskline = try TestApp("perf-context", welcomeShown: true, seed: .tasks(10000))
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launchEnvironment["TASKLINE_MEASURE_SEARCH"] = "1"
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        // All pages of the list arrive within seconds; the searches start
        // once they are there.
        RunLoop.current.run(until: Date.now.addingTimeInterval(20))
        // Before each key XCTest looks through the whole app for the element
        // with the focus. Over the window's list of 10,000 rows that took it
        // 12 s a key and the test 48 minutes. The panel searches the store,
        // which keeps every task without the window.
        app.typeKey("w", modifierFlags: .command)
        XCTAssert(taskline.windowCapture.waitForNonExistence(timeout: 60), "Cmd+W did not close the window")
        app.typeKey("o", modifierFlags: [.shift, .command])
        pause(1)
        for word in Self.words {
            for character in word {
                app.typeKey(String(character), modifierFlags: [])
            }
            // Clearing the field searches nothing, so it is not measured.
            app.typeKey("a", modifierFlags: .command)
            app.typeKey(.delete, modifierFlags: [])
        }
        // Five recent contexts: the first task each of five words finds,
        // resumed with Cmd+R, which closes the panel.
        for word in Self.words.prefix(5) {
            app.typeText(word)
            pause(0.5)
            app.typeKey("r", modifierFlags: .command)
            pause(1)
            app.typeKey("o", modifierFlags: [.shift, .command])
            pause(0.5)
        }
        app.typeKey(.escape, modifierFlags: [])
        // The card of each recent context in turn, one key after the
        // shortcut; Escape goes back to the list and closes the panel.
        for index in 0..<Self.cards {
            app.typeKey("o", modifierFlags: [.shift, .command])
            pause(0.3)
            app.typeKey("\(index % 5 + 1)", modifierFlags: .command)
            pause(0.4)
            app.typeKey(.escape, modifierFlags: [])
            app.typeKey(.escape, modifierFlags: [])
            pause(0.2)
        }
        taskline.quit()
    }

    private func pause(_ seconds: TimeInterval) {
        RunLoop.current.run(until: Date.now.addingTimeInterval(seconds))
    }
}
