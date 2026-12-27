import CoreGraphics
import Foundation
import Observation
import Synchronization
import Testing

@testable import TasklineKit

@Suite("Task search")
struct TaskSearchTests {
    @Test(
        "Case, width and diacritics do not count, and ё is е",
        arguments: [
            ("насчет", "Позвонить Ёлкину насчёт счёта"),
            ("ЕЛКИНУ", "Позвонить Ёлкину насчёт счёта"),
            ("dvorak", "Zavolat Dvořákovi"),
            ("ＡＢ", "ab"),
            ("passport renew", "Renew the passport"),
            ("Мой", "мой отчёт"),
            // The same characters, composed on one side only.
            ("мой", "Мои\u{306} отчёт"),
            ("\u{1112}\u{1161}\u{11AB}", "한국어 수업"),
            ("한국", "\u{1112}\u{1161}\u{11AB}\u{1100}\u{116E}\u{11A8}어 수업"),
            // At the start and at the end, and the whole text.
            ("renew", "Renew the passport"),
            ("port", "Renew the passport"),
            ("a", "A"),
        ])
    func matches(query: String, text: String) {
        #expect(TaskSearch(query).matches(folded: TaskSearch.fold(text)))
    }

    /// In Russian "й" and "и" make different words, such as "мой" and "мои".
    @Test("й stays apart from и", arguments: [("мои", "Мой отчёт"), ("и", "й"), ("й", "и")])
    func shortIStays(query: String, text: String) {
        #expect(!TaskSearch(query).matches(folded: TaskSearch.fold(text)))
    }

    @Test("A word that is not there does not match", arguments: [("passports", "passport"), ("a", ""), ("ab", "a b")])
    func noMatch(query: String, text: String) {
        #expect(!TaskSearch(query).matches(folded: TaskSearch.fold(text)))
    }

    @Test("Every word must match, in any order")
    func everyWord() {
        let text = TaskSearch.fold("Renew the passport")
        #expect(TaskSearch("passport the").matches(folded: text))
        #expect(!TaskSearch("passport visa").matches(folded: text))
    }

    @Test("A query of spaces is empty")
    func emptyQuery() {
        #expect(TaskSearch("  \t ").isEmpty)
        #expect(!TaskSearch(" a ").isEmpty)
    }
}

@MainActor
@Suite("Task store search, intents and window state")
struct TaskStoreSearchTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
    }

    func started() async -> TaskStore {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.start()
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    @Test func searchesTitlesAndSummaries() async {
        core.external(title: "Renew the passport")
        let summarized = core.external(title: "Call the office")
        core.external(summarized) { $0.excerpt = "Ask about the Ёлкин invoice" }
        core.external(title: "Water the plants")
        let store = await started()
        #expect(store.rows(.all, matching: TaskSearch("passport")).map(\.title) == ["Renew the passport"])
        #expect(store.rows(.all, matching: TaskSearch("елкин")).map(\.id) == [summarized])
        #expect(store.rows(.all, matching: TaskSearch("")).count == 3)
        #expect(store.rows(.all, matching: TaskSearch("nothing")).isEmpty)
    }

    @Test func searchSeesARenamedTask() async {
        let id = core.external(title: "Renew the passport")
        let store = await started()
        // A visible surface makes the store follow the change feed.
        store.setVisible(.window, true)
        #expect(store.rows(.all, matching: TaskSearch("passport")).count == 1)
        core.external(id) { $0.title = "Renew the visa" }
        await eventually("the rename arrives") { store.task(id)?.title == "Renew the visa" }
        #expect(store.rows(.all, matching: TaskSearch("passport")).isEmpty)
        #expect(store.rows(.all, matching: TaskSearch("visa")).map(\.id) == [id])
        store.setVisible(.window, false)
        await store.prepareForQuit()
    }

    /// The rows a search goes through are kept between searches, so a view
    /// that read the kept ones must still learn of a change.
    @Test func aKeptSearchTellsItsReadersOfAChange() async {
        let id = core.external(title: "Renew the passport")
        let store = await started()
        store.setVisible(.window, true)
        let search = TaskSearch("passport")
        for title in ["Renew the visa", "Post the passport", "Water the plants"] {
            let before = store.rows(.all, matching: search)
            let told = Mutex(false)
            let kept = withObservationTracking {
                store.rows(.all, matching: search)
            } onChange: {
                told.withLock { $0 = true }
            }
            #expect(kept == before)
            #expect(!told.withLock { $0 })
            core.external(id) { $0.title = title }
            await eventually("the title \(title) arrives") { store.task(id)?.title == title }
            #expect(told.withLock { $0 }, "nothing told the reader of \(title)")
            #expect(store.rows(.all, matching: search).map(\.title) == [title].filter { $0.contains("passport") })
        }
        store.setVisible(.window, false)
        await store.prepareForQuit()
    }

    /// A completed task keeps its row in a search as in the list, and the
    /// row shows the completion at once.
    @Test func aSearchShowsACompletion() async {
        let id = core.external(title: "Renew the passport")
        let store = await started()
        let search = TaskSearch("passport")
        #expect(store.rows(.all, matching: search).map(\.state) == [.saved])
        store.complete(id)
        #expect(store.rows(.all, matching: search) == store.rows(.all))
        #expect(store.rows(.all, matching: search).map(\.state) == [.completing])
        await eventually { store.rows(.all, matching: search).map(\.state) == [.completed] }
        await store.prepareForQuit()
    }

    /// An App Intent adds a task through the outbox, with a key of its own,
    /// so it is created exactly once.
    @Test func addQueuesATaskWithItsOwnKey() async throws {
        let store = await started()
        let outcome = store.add(title: " Buy stamps ", details: "Two books", origin: TaskStore.intentOrigin)
        guard case .queued(let id) = outcome else {
            Issue.record("the task was not queued")
            return
        }
        await eventually { core.tasks[id] != nil && store.pendingCount == 0 }
        #expect(core.tasks[id]?.title == "Buy stamps")
        #expect(core.calls(.tasksCreate).count == 1)
        #expect(store.add(title: "  ", origin: TaskStore.intentOrigin) == .empty)
        #expect(store.add(title: "a\tb", origin: TaskStore.intentOrigin) == .invalidCharacter)
        await store.prepareForQuit()
    }

    /// Complete Task offers the open tasks, Next first, and finds them by
    /// the words the main window's search matches.
    @Test func intentsPickOpenTasks() async {
        core.external(title: "Water the plants")
        let pinned = core.external(title: "Renew the passport", pinned: true)
        core.external(title: "Call the office")
        let store = await started()
        #expect(await store.waitUntilLoaded(timeout: .seconds(1)))
        let suggested = store.intentCandidates().map(\.title)
        #expect(suggested.first == "Renew the passport")
        #expect(Set(suggested) == ["Water the plants", "Renew the passport", "Call the office"])
        #expect(store.intentCandidates(matching: "PASSPORT").map(\.id) == [pinned])
        #expect(store.intentCandidates(limit: 2).count == 2)
        // A task being completed is no longer offered.
        #expect(store.complete(pinned))
        #expect(!store.intentCandidates().map(\.id).contains(pinned))
        await store.prepareForQuit()
    }

    @Test func waitingForTheListEndsWithoutACore() async {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        #expect(await !store.waitUntilLoaded(timeout: .milliseconds(100)))
    }

    @Test func windowStateSurvivesARestart() async {
        let store = await started()
        store.windowState = WindowState(filter: .all, selection: "t-1")
        await store.prepareForQuit()
        #expect(stateStore.load().window == WindowState(filter: .all, selection: "t-1"))
    }

    @Test func theDefaultWindowStateIsNotWritten() throws {
        let encoder = JSONEncoder()
        let json = try #require(String(bytes: encoder.encode(AppState()), encoding: .utf8))
        #expect(!json.contains("window"))
        var state = AppState()
        state.window.selection = "t-1"
        let decoded = try JSONDecoder().decode(AppState.self, from: encoder.encode(state))
        #expect(decoded.window.selection == "t-1")
    }

    @Test func aStateFileWithoutWindowStateReadsTheDefault() throws {
        let data = Data(#"{"version":1,"welcomeShown":true,"drafts":{},"outbox":[]}"#.utf8)
        let state = try JSONDecoder().decode(AppState.self, from: data)
        #expect(state.window == WindowState())
        #expect(state.welcomeShown)
    }
}

/// A test build may open the main window at another size; the release app
/// and the Debug build ignore the variable.
@Test func onlyATestBuildSizesTheWindow() {
    let size = [WindowSize.variable: "1000x620"]
    let test = "com.stokaro.taskline.test.ui"
    #expect(WindowSize.main(environment: size, bundleID: test) == CGSize(width: 1000, height: 620))
    for id in [CorePaths.releaseBundleID, CorePaths.developmentBundleID, nil] {
        #expect(WindowSize.main(environment: size, bundleID: id) == WindowSize.standard)
    }
    for value in ["", "1000", "1000x", "x620", "0x620", "-5x620", "1000x620x1", "wide"] {
        #expect(WindowSize.main(environment: [WindowSize.variable: value], bundleID: test) == WindowSize.standard)
    }
    #expect(WindowSize.main(environment: [:], bundleID: test) == WindowSize.standard)
}

/// A test build may pin the clock that marks deadlines as passed; the
/// release app and the Debug build ignore the variable.
@Test func onlyATestBuildPinsTheClock() throws {
    let pin = [DisplayClock.pinnedVariable: "2026-12-10T09:30:00Z"]
    let test = "com.stokaro.taskline.test.ui"
    let pinned = try #require(DisplayClock.pinned(environment: pin, bundleID: test))
    #expect(pinned == Date(timeIntervalSince1970: 1_796_895_000))
    for id in [CorePaths.releaseBundleID, CorePaths.developmentBundleID, nil] {
        #expect(DisplayClock.pinned(environment: pin, bundleID: id) == nil)
    }
    #expect(DisplayClock.pinned(environment: [DisplayClock.pinnedVariable: "soon"], bundleID: test) == nil)
    #expect(DisplayClock.pinned(environment: [:], bundleID: test) == nil)
}
