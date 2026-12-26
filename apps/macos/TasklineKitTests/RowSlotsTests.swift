import Testing

@testable import TasklineKit

@MainActor
@Suite("Row slots")
struct RowSlotsTests {
    let slots = RowSlots()

    private func rows(_ tasks: String) -> [TaskStore.Row] {
        tasks.map { TaskStore.Row(id: String($0), title: "Task \($0)", pinned: false, urgency: .normal, state: .saved) }
    }

    /// Shows tasks, each named by one letter, and returns their places.
    @discardableResult
    private func show(_ tasks: String, _ search: String = "", selection: String? = nil) -> [Int] {
        let entries = slots.show(rows(tasks), for: TaskSearch(search), selection: selection)
        #expect(entries.map(\.row.id) == tasks.map(String.init), "the rows are not the ones given")
        #expect(Set(entries.map(\.id)).count == entries.count, "two rows share a place")
        #expect(slots.entries == entries)
        return entries.map(\.id)
    }

    @Test("In one list a row goes with its task")
    func rowsFollowTheirTasks() {
        let before = show("abc")
        #expect(show("abc") == before)
        #expect(show("cab") == [before[2], before[0], before[1]])
        let after = show("cxb")
        #expect([after[0], after[2]] == [before[2], before[1]])
        #expect(!before.contains(after[1]), "a new task took the place of one that left")
    }

    @Test("A search that changes keeps the places")
    func placesStayWhenTheSearchChanges() {
        let list = show("abcd")
        #expect(show("wxyz", "a") == list)
        #expect(show("wxyz", "a") == list, "the same search moved its rows")
        #expect(show("yz", "ab") == Array(list.prefix(2)))
        let more = show("abcd", "")
        #expect(Array(more.prefix(2)) == Array(list.prefix(2)))
        #expect(more.count == 4)
    }

    @Test("Within one search a row goes with its task")
    func aSearchFollowsItsTasks() {
        show("abc")
        let found = show("xyz", "a")
        #expect(show("xz", "a") == [found[0], found[2]])
    }

    @Test("The selected task keeps its row when the search changes")
    func theSelectedTaskKeepsItsRow() {
        let list = show("abcd", selection: "b")
        #expect(slots.slot(of: "b") == list[1])
        let found = show("xyb", "a", selection: "b")
        #expect(found == [list[0], list[2], list[1]])
        #expect(slots.slot(of: "b") == list[1])
        #expect(slots.row(in: list[1])?.id == "b")
    }

    @Test("Nothing takes the place of the selected task that the search does not find")
    func theSelectedPlaceStaysFree() {
        let list = show("abc", selection: "b")
        let found = show("xyz", "a", selection: "b")
        #expect(!found.contains(list[1]))
        #expect(slots.slot(of: "b") == list[1])
        #expect(slots.row(in: list[1]) == nil)
        #expect(show("bxy", "ab", selection: "b")[0] == list[1], "the task came back in another row")
    }

    @Test("A task selected later keeps the row it has")
    func aLaterSelection() {
        let list = show("abc", selection: "a")
        show("abc", selection: "c")
        #expect(slots.slot(of: "c") == list[2])
        #expect(show("cxy", "a", selection: "c") == [list[2], list[0], list[1]])
    }

    @Test("A task selected before its row is there gets the row that comes")
    func aSelectionAheadOfItsRow() {
        show("ab", selection: "c")
        #expect(slots.slot(of: "c") == nil)
        let list = show("abc", selection: "c")
        #expect(slots.slot(of: "c") == list[2])
        #expect(slots.slot(of: nil) == nil)
        #expect(slots.row(in: nil) == nil)
    }

    @Test("The ends of the list are in view while their rows are")
    func ends() {
        #expect(slots.isAtTop)
        #expect(!slots.isAtEnd)
        let list = show("abc")
        #expect(!slots.isAtTop)
        slots.appeared(list[0])
        #expect(slots.isAtTop)
        #expect(!slots.isAtEnd)
        // The rows stay where they are, so they do not appear again.
        show("xy", "a")
        #expect(slots.isAtTop)
        slots.appeared(list[1])
        #expect(slots.isAtEnd)
        slots.disappeared(list[0])
        #expect(!slots.isAtTop)
        // A row that left the list is not in view, whatever it said last.
        show("x", "ab")
        #expect(!slots.isAtEnd)
        show("xy", "a")
        #expect(!slots.isAtEnd)
    }

    /// From a shelf to the results of a search, rows of another kind take
    /// the places, and the new one may appear before the old one leaves.
    @Test("A row that another view replaces stays in view")
    func aReplacedRow() {
        let list = show("a")
        slots.appeared(list[0])
        slots.appeared(list[0])
        slots.disappeared(list[0])
        #expect(slots.isAtTop)
        slots.disappeared(list[0])
        #expect(!slots.isAtTop)
        slots.disappeared(list[0])
        slots.appeared(list[0])
        #expect(slots.isAtTop)
    }
}
