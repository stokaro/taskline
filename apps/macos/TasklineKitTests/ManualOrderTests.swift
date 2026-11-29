import Foundation
import Testing

@testable import TasklineKit

/// A drag in Inbox or a group, and Move Up and Move Down, as tasks.move
/// places (docs/data-model.md §5): the task to go after, or first. Rows
/// still being created or completed a moment ago neither move nor serve
/// as a place.
@Suite("Manual order")
struct ManualOrderTests {
    private static func row(_ id: String, _ state: TaskStore.Row.State = .saved) -> TaskStore.Row {
        TaskStore.Row(id: id, title: id, pinned: false, urgency: .normal, state: state)
    }

    private let rows = ["a", "b", "c"].map { Self.row($0) }

    private func moves(_ offsets: [Int], to destination: Int, in rows: [TaskStore.Row]? = nil) -> [ManualOrder.Move] {
        ManualOrder.moves(IndexSet(offsets), to: destination, in: rows ?? self.rows)
    }

    private func move(_ id: String, after: IPC.Patch<String>) -> ManualOrder.Move {
        ManualOrder.Move(id: id, after: after)
    }

    /// The destination counts in the order before the move, as onMove
    /// gives it; the number of rows puts the task last.
    @Test func aDragNamesThePlaceBeforeTheRowItLandsOn() {
        #expect(moves([2], to: 0) == [move("c", after: .null)])
        #expect(moves([2], to: 1) == [move("c", after: .set("a"))])
        #expect(moves([0], to: 2) == [move("a", after: .set("b"))])
        #expect(moves([0], to: 3) == [move("a", after: .set("c"))])
        #expect(moves([0, 1], to: 3) == [move("a", after: .set("c")), move("b", after: .set("a"))])
        #expect(moves([5], to: 0).isEmpty)
    }

    /// A drop where the task already is still names its place; the store
    /// finds no change in it (GroupTests).
    @Test func aDropInPlaceNamesThePlaceItHas() {
        #expect(moves([1], to: 1) == [move("b", after: .set("a"))])
        #expect(moves([1], to: 2) == [move("b", after: .set("a"))])
    }

    @Test func rowsThatAreNotSavedStayWhereTheyAre() {
        let rows = [Self.row("a"), Self.row("b"), Self.row("new", .saving)]
        #expect(moves([0], to: 3, in: rows) == [move("a", after: .set("b"))])
        #expect(moves([2], to: 0, in: rows).isEmpty)
        let completing = [Self.row("done", .completed), Self.row("a"), Self.row("b")]
        #expect(moves([2], to: 0, in: completing) == [move("b", after: .null)])
        #expect(moves([2], to: 1, in: completing) == [move("b", after: .null)])
    }

    @Test func aStepUpOrDownNamesTheNeighbor() {
        #expect(ManualOrder.step("b", by: -1, in: rows) == .null)
        #expect(ManualOrder.step("c", by: -1, in: rows) == .set("a"))
        #expect(ManualOrder.step("a", by: 1, in: rows) == .set("b"))
        #expect(ManualOrder.step("b", by: 1, in: rows) == .set("c"))
        #expect(ManualOrder.step("a", by: -1, in: rows) == nil)
        #expect(ManualOrder.step("c", by: 1, in: rows) == nil)
        #expect(ManualOrder.step("x", by: 1, in: rows) == nil)
        #expect(ManualOrder.step("a", by: 0, in: rows) == nil)
        let saving = [Self.row("a"), Self.row("new", .saving)]
        #expect(ManualOrder.step("a", by: 1, in: saving) == nil)
        #expect(ManualOrder.step("new", by: -1, in: saving) == nil)
    }
}

/// A drag in a list reaches the core as tasks.move with after_id, and Undo
/// puts the task back.
@MainActor
@Suite("Manual order in the store")
struct ManualOrderStoreTests {
    let core = FakeCore()

    @Test func aDraggedTaskMovesAndUndoes() async throws {
        let one = core.external(title: "One")
        let two = core.external(title: "Two")
        let three = core.external(title: "Three")
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil)
        store.pollInterval = .milliseconds(20)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }

        let drag = ManualOrder.moves(IndexSet([2]), to: 0, in: store.rows(.inbox))
        #expect(drag == [ManualOrder.Move(id: three, after: .null)])
        let step = try #require(store.edit(three, .group(nil, after: .null)).undo)
        #expect(store.rows(.inbox).map(\.id) == [three, one, two])
        await eventually { store.pendingCount == 0 }
        #expect(core.calls(.tasksMove).count == 1)
        #expect(core.tasks[three]?.groupID == nil)

        _ = store.undo(step, of: three)
        #expect(store.rows(.inbox).map(\.id) == [one, two, three])
        await eventually { store.pendingCount == 0 }
        #expect(store.rows(.inbox).map(\.id) == [one, two, three])
        #expect(core.calls(.tasksMove).count == 2)

        let down = try #require(ManualOrder.step(one, by: 1, in: store.rows(.inbox)))
        #expect(down == .set(two))
        _ = store.edit(one, .group(nil, after: down))
        #expect(store.rows(.inbox).map(\.id) == [two, one, three])
        await store.prepareForQuit()
    }
}
