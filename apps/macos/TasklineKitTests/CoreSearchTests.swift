import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// Find any task with the core's full-text search (tasks.search,
/// docs/api-and-mcp.md): the app's own matches of titles and summaries show
/// at once, and the tasks whose details match join them once the core
/// answers. Without the method, the app's matches stay.
@MainActor
@Suite("Core search")
struct CoreSearchTests {
    let core = FakeCore()

    private func started() async -> TaskStore {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil)
        store.pollInterval = .milliseconds(20)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    private func titles(_ store: TaskStore, _ query: String) -> [String] {
        store.rows(.all, matching: TaskSearch(query)).map(\.title)
    }

    /// Three tasks: one with the word in its title, one with it only in
    /// its details, and one without it.
    private struct Seeded {
        let bank: String
        let passport: String
        let plants: String
    }

    private func seed() -> Seeded {
        let bank = core.external(title: "Call the bank")
        let passport = core.external(title: "Renew the passport")
        let plants = core.external(title: "Water the plants")
        core.state.withLock { $0.details[passport] = "Bring the letter from the bank" }
        return Seeded(bank: bank, passport: passport, plants: plants)
    }

    @Test func detailsMatchesJoinTheAppsOwn() async throws {
        core.offersSearch()
        _ = seed()
        let store = await started()

        #expect(titles(store, "bank") == ["Call the bank"])
        store.searchCore("bank")
        await eventually("the core's matches did not arrive") { titles(store, "bank").count == 2 }
        // In the order of All, not the core's ranking.
        let found: Set = ["Call the bank", "Renew the passport"]
        #expect(titles(store, "bank") == store.rows(.all).map(\.title).filter(found.contains))
        let params = try #require(core.searched.last)
        #expect(params.query == "bank")
        #expect(params.statuses == IPC.TaskStatus.active)
        #expect(params.limit == TaskStore.coreSearchLimit)
        #expect(params.workspaceID == FakeCore.workspace)

        // The same words ask nothing new; other words drop the old matches.
        store.searchCore("Bank ")
        try await Task.sleep(for: .milliseconds(300))
        #expect(core.searched.count == 1)
        store.searchCore("plants")
        #expect(titles(store, "bank") == ["Call the bank"])
        await eventually { core.searched.count == 2 }
        #expect(titles(store, "plants") == ["Water the plants"])
        store.searchCore("")
        #expect(titles(store, "plants") == ["Water the plants"])
        await store.prepareForQuit()
    }

    /// A core without the method is not asked; the app's matches stay.
    @Test func withoutTheMethodTheAppsMatchesStay() async throws {
        _ = seed()
        let store = await started()
        store.searchCore("bank")
        try await Task.sleep(for: .milliseconds(400))
        #expect(core.searched.isEmpty)
        #expect(titles(store, "bank") == ["Call the bank"])
        await store.prepareForQuit()
    }

    /// A task that changes while the search shows asks the core again, so
    /// details added elsewhere join the results.
    @Test func aChangedTaskAsksAgain() async throws {
        core.offersSearch()
        let tasks = seed()
        let store = await started()
        store.searchCore("bank")
        await eventually { titles(store, "bank").count == 2 }

        core.state.withLock { $0.details[tasks.plants] = "Ask the bank about the watering can" }
        core.external(tasks.plants) { $0.excerpt = "Balcony" }
        await eventually("the changed task did not join") { titles(store, "bank").count == 3 }
        #expect(core.searched.count >= 2)
        await store.prepareForQuit()
    }

    /// A search typed before the core is reached asks once the list loads.
    @Test func aSearchTypedEarlyAsksOnceLoaded() async throws {
        core.offersSearch()
        _ = seed()
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil)
        store.searchCore("bank")
        store.start()
        store.setVisible(.window, true)
        await eventually("the core's matches did not arrive") { titles(store, "bank").count == 2 }
        await store.prepareForQuit()
    }

    /// The core refuses control characters and more than 200 characters;
    /// the app sends white space for the one and cuts the other at a word.
    @Test func theQueryKeepsTheCoresLimits() {
        #expect(TaskStore.coreQuery("bank\u{7}letter") == "bank letter")
        #expect(TaskStore.coreQuery("  bank \n letter ") == "bank letter")
        #expect(TaskStore.coreQuery(" \t ") == nil)
        let word = String(repeating: "a", count: 99)
        let long = TaskStore.coreQuery([word, word, word].joined(separator: " "))
        #expect(long == word + " " + word)
        #expect(TaskStore.coreQuery(String(repeating: "b", count: 201)) == nil)
    }

    /// The window and the menu keep their own matches: a search in one
    /// does not drop or replace the other's.
    @Test func theWindowAndTheMenuSearchApart() async throws {
        core.offersSearch()
        _ = seed()
        let store = await started()
        store.searchCore("bank")
        store.searchCore("letter", for: .menu)
        await eventually("the matches did not arrive") {
            titles(store, "bank").count == 2
                && store.rows(.all, matching: TaskSearch("letter"), from: .menu).count == 1
        }
        #expect(store.rows(.all, matching: TaskSearch("letter"), from: .menu).map(\.title) == ["Renew the passport"])
        #expect(titles(store, "letter").isEmpty)
        #expect(store.rows(.all, matching: TaskSearch("bank"), from: .menu).map(\.title) == ["Call the bank"])
        store.searchCore("", for: .menu)
        #expect(titles(store, "bank").count == 2)
        await store.prepareForQuit()
    }
}
