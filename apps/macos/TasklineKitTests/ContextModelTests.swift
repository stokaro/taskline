import Foundation
import Testing

@testable import TasklineKit

/// The pure parts of Open Quickly, the context card, the park field and the
/// menu bar text (docs/ux.md §2, §3, §4).
@MainActor
@Suite("Context view models")
struct ContextModelTests {
    static func recent(_ count: Int, kind: IPC.ContextKind = .task) -> [RecentContext] {
        (0..<count).map {
            RecentContext(
                ref: ContextRef(kind: kind, id: "r\($0)"), title: "Recent \($0)", status: kind == .task ? .open : nil,
                archived: false, resumedAt: nil)
        }
    }

    static func group(_ id: String, _ name: String, parent: String? = nil) -> GroupRow {
        GroupRow(id: id, name: name, parentID: parent)
    }

    static func row(_ id: String, _ title: String, state: TaskStore.Row.State = .saved) -> TaskStore.Row {
        TaskStore.Row(id: id, title: title, pinned: false, urgency: .normal, state: state)
    }

    static let commands = [
        OpenQuicklyCommand(id: "newTask", title: "New Task", keywords: "add"),
        OpenQuicklyCommand(id: "settings", title: "Settings…", keywords: "preferences"),
    ]

    static func items(
        _ query: String, recent: [RecentContext] = recent(3), current: ContextRef? = nil,
        groups: [GroupRow] = [group("g1", "Paperwork"), group("g2", "Taxes", parent: "g1")],
        rows: [TaskStore.Row] = [row("t1", "Renew the passport"), row("t2", "Call the landlord")]
    ) -> [OpenQuicklyItem] {
        let sources = OpenQuickly.Sources(
            recent: recent, current: current, groups: groups,
            tasks: { search in rows.filter { search.matches(folded: TaskSearch.fold($0.title)) } }, commands: commands)
        return OpenQuickly.items(query: query, in: sources)
    }

    @Test func anEmptyQueryListsRecentContextsFirstThenGroupsAndCommands() {
        let items = Self.items("", recent: Self.recent(7), current: ContextRef.task("r1"))
        #expect(items.map(\.id).prefix(5) == ["task:r0", "task:r1", "task:r2", "task:r3", "task:r4"])
        #expect(items.map(\.id).dropFirst(5) == ["group:g1", "group:g2", "command:newTask", "command:settings"])
        guard case .context(let second) = items[1], case .context(let subgroup) = items[6] else {
            Issue.record("expected contexts")
            return
        }
        #expect(second.recent == 1 && second.isCurrent)
        #expect(subgroup.parent == "Paperwork")
    }

    @Test func wordsFilterEveryPartAndAddTasks() {
        #expect(Self.items("pass").map(\.id) == ["task:t1"])
        #expect(Self.items("PAPER").map(\.id) == ["group:g1"])
        #expect(Self.items("prefer").map(\.id) == ["command:settings"])
        #expect(Self.items("recent 2").map(\.id) == ["task:r2"])
        #expect(Self.items("nothing like it").isEmpty)
    }

    @Test func aRecentTaskIsListedOnceAndSavingTasksNotAtAll() {
        let recent = [RecentContext(ref: .task("t1"), title: "Renew the passport", status: .open, archived: false)]
        let rows = [Self.row("t1", "Renew the passport"), Self.row("t3", "Renew the lease", state: .saving)]
        let items = Self.items("renew", recent: recent, rows: rows)
        #expect(items.map(\.id) == ["task:t1"])
    }

    @Test func tasksStopAtTheLimit() {
        let rows = (0..<80).map { Self.row("t\($0)", "Errand \($0)") }
        let items = Self.items("errand", recent: [], groups: [], rows: rows)
        #expect(items.count == OpenQuickly.taskLimit)
    }

    @Test func theSelectionMovesWithinTheListAndFollowsItsRow() {
        let model = OpenQuicklyModel()
        model.show(Self.items(""), queryChanged: true)
        model.move(-1)
        #expect(model.selection == 0)
        model.move(2)
        #expect(model.selectedItem?.id == "task:r2")
        model.move(100)
        #expect(model.selection == model.items.count - 1)
        model.select("group:g1")
        // New rows for the same query keep the selected row.
        model.show(Self.items("", recent: Self.recent(1)), queryChanged: false)
        #expect(model.selectedItem?.id == "group:g1")
        model.show(Self.items("", recent: Self.recent(1)), queryChanged: true)
        #expect(model.selection == 0)
    }

    @Test func returnOpensACardOrRunsACommandAndCommandRResumesOnlyAContext() {
        let model = OpenQuicklyModel()
        model.show(Self.items(""), queryChanged: true)
        #expect(model.activate() == .showCard(.task("r0")))
        #expect(model.resumeSelection() == .resume(.task("r0")))
        model.select("command:newTask")
        #expect(model.activate() == .run("newTask"))
        #expect(model.resumeSelection() == nil)
        model.show([], queryChanged: true)
        #expect(model.activate() == nil)
    }

    @Test func commandDigitsOpenTheFiveRecentContexts() {
        let model = OpenQuicklyModel()
        let recent = Self.recent(7)
        #expect(model.recent(0, in: recent) == .showCard(.task("r0")))
        #expect(model.recent(4, in: recent) == .showCard(.task("r4")))
        #expect(model.recent(5, in: recent) == nil)
        #expect(model.recent(2, in: Self.recent(2)) == nil)
    }

    static func card(_ name: String) throws -> IPC.ContextCard {
        let url = try TestBundle.url("fixtures").appending(path: "GetContextResult/\(name).json")
        return try #require(try JSONDecoder().decode(IPC.GetContextResult.self, from: Data(contentsOf: url)).card)
    }

    @Test func aTaskCardShowsItsNoteNextTasksAndActivity() throws {
        let content = ContextCardContent(try Self.card("current-task"))
        #expect(content.ref == .task("3c2b1a09-8f7e-4d6c-9b5a-4e3d2c1b0a9f"))
        #expect(content.title == "Renew the passport")
        #expect(content.note.hasPrefix("Stopped at the photo booth."))
        #expect(content.state == .active && content.isCurrent && content.canStart)
        #expect(content.revision == 2)
        #expect(content.nextTasks.map(\.title) == ["Water the plants"])
        #expect(content.activity.map(\.action) == [.resumed, .parked, .created])
        #expect(content.activity[0].viaMCP && content.activity[0].client == "codex-personal")
        #expect(content.activity.allSatisfy { $0.isOwn })
        // A link without a label shows its target; only a web link opens.
        #expect(content.links.map(\.title) == ["Appointment form", "mail:42"])
        #expect(content.links.map(\.url) == [URL(string: "https://example.com/passport"), nil])
        #expect(content.people.map(\.name) == ["Ada Lovelace"])
        #expect(content.people.first?.role == .requester)
    }

    @Test func anArchivedGroupSaysSoAndHasNoTaskParts() throws {
        let content = ContextCardContent(try Self.card("archived-group"))
        #expect(content.title == "Paperwork")
        #expect(content.state == .archived && !content.isCurrent && !content.canStart)
        #expect(content.links.isEmpty && content.people.isEmpty && content.note.isEmpty)
    }

    @Test func recentContextsKeepTheirKindTitleAndArchive() throws {
        let url = try TestBundle.url("fixtures").appending(path: "RecentContextsResult/task-and-group.json")
        let result = try JSONDecoder().decode(IPC.RecentContextsResult.self, from: Data(contentsOf: url))
        let recent = result.contexts.map(RecentContext.init)
        #expect(
            recent.map(\.ref) == [
                .task("3c2b1a09-8f7e-4d6c-9b5a-4e3d2c1b0a9f"), .group("4a3b2c1d-0e9f-4a8b-b7c6-d5e4f3a2b1c0"),
            ])
        #expect(recent.map(\.title) == ["Renew the passport", "Paperwork"])
        #expect(recent.map(\.archived) == [false, true])
        #expect(recent[0].status == .open && recent[1].status == nil)
    }

    @Test func activityNamesTheCommandsByTheirVerb() {
        let cases: [(String, ContextCardContent.Action)] = [
            ("tasks.create", .created), ("tasks.update", .edited), ("groups.rename", .edited),
            ("tasks.complete", .completed), ("tasks.reopen", .reopened), ("tasks.cancel", .canceled),
            ("tasks.set_status", .statusChanged), ("groups.archive", .archived), ("tasks.delete", .deleted),
            ("tasks.move", .moved), ("context.park", .parked), ("context.resume", .resumed),
            ("tasks.add_link", .linksChanged), ("tasks.remove_contact", .peopleChanged),
            ("evidence.attach", .other("evidence.attach")),
        ]
        for (command, action) in cases {
            #expect(ContextCardContent.Action(command: command) == action, "\(command)")
        }
    }

    @Test func menuBarTextFitsTheMaximumWidth() {
        let width: (String) -> Double = { Double($0.count) * 7 }
        #expect(MenuBarText.truncated("Taxes", width: width) == "Taxes")
        #expect(MenuBarText.truncated("Two\nlines", width: width) == "Two lines")
        let long = MenuBarText.truncated(String(repeating: "Renew the passport ", count: 4), width: width)
        #expect(long.hasSuffix("…"))
        #expect(width(long) <= MenuBarText.maxWidth)
        #expect(width(long) > MenuBarText.maxWidth - 3 * 7)
    }
}

/// The park field's rules about conflicts, with a park the test answers.
@MainActor
@Suite("Park field")
struct ParkEditorTests {
    /// Answers each park with the next outcome and records what was sent.
    @MainActor
    final class Core {
        var outcomes: [ParkOutcome]
        var sent: [(note: String, revision: Int64)] = []

        init(_ outcomes: [ParkOutcome]) { self.outcomes = outcomes }

        var park: ParkEditor.Park {
            { [self] _, note, revision in
                sent.append((note, revision))
                return outcomes.removeFirst()
            }
        }
    }

    @Test func returnSavesAtTheRevisionItStartedFrom() async {
        let core = Core([.saved(revision: 6)])
        let editor = ParkEditor(ref: .task("t"), note: "Old", revision: 5)
        editor.draft = "New"
        await editor.save(with: core.park)
        #expect(core.sent.map(\.revision) == [5])
        #expect(editor.phase == .saved && editor.revision == 6 && editor.base == "New")
    }

    @Test func aConflictOnAnotherFieldSavesAgainAtTheNewRevision() async {
        let core = Core([.conflict(stored: "Old", revision: 7), .saved(revision: 8)])
        let editor = ParkEditor(ref: .task("t"), note: "Old", revision: 5)
        editor.draft = "New"
        await editor.save(with: core.park)
        #expect(core.sent.map(\.revision) == [5, 7])
        #expect(editor.phase == .saved)
    }

    @Test func aNoteThatChangedElsewhereShowsBothVersions() async {
        let core = Core([.conflict(stored: "Theirs", revision: 7), .saved(revision: 8)])
        let editor = ParkEditor(ref: .task("t"), note: "Old", revision: 5)
        editor.draft = "Mine"
        await editor.save(with: core.park)
        #expect(editor.phase == .conflict(stored: "Theirs"))
        #expect(editor.draft == "Mine")
        await editor.saveMine(with: core.park)
        #expect(core.sent.map(\.note) == ["Mine", "Mine"])
        #expect(core.sent.map(\.revision) == [5, 7])
        #expect(editor.phase == .saved)
    }

    @Test func keepingTheStoredNoteSendsNothing() async {
        let core = Core([.conflict(stored: "Theirs", revision: 7)])
        let editor = ParkEditor(ref: .task("t"), note: "Old", revision: 5)
        editor.draft = "Mine"
        await editor.save(with: core.park)
        editor.keepStored()
        #expect(editor.draft == "Theirs" && editor.phase == .saved)
        #expect(core.sent.count == 1)
    }

    @Test func aConflictWithTheSameNoteIsSaved() async {
        let core = Core([.conflict(stored: "Mine", revision: 7)])
        let editor = ParkEditor(ref: .task("t"), note: "Old", revision: 5)
        editor.draft = "Mine"
        await editor.save(with: core.park)
        #expect(editor.phase == .saved && editor.revision == 7)
    }

    @Test func aNoteTheCoreWouldRefuseIsNotSent() async {
        let core = Core([])
        let editor = ParkEditor(ref: .task("t"), note: "", revision: 1)
        editor.draft = String(repeating: "a", count: TaskStore.resumeNoteLimit + 1)
        #expect(editor.problem == .tooLong(count: TaskStore.resumeNoteLimit + 1, limit: TaskStore.resumeNoteLimit))
        await editor.save(with: core.park)
        editor.draft = "Bell\u{7}"
        #expect(editor.problem == .invalidCharacter)
        await editor.save(with: core.park)
        #expect(core.sent.isEmpty && editor.phase == .editing)
        editor.draft = "Line one\nLine two\ttabbed"
        #expect(editor.problem == nil)
    }

    @Test func aFailureKeepsTheDraftUntilTheUserTypesAgain() async {
        let core = Core([.failed(.unavailable)])
        let editor = ParkEditor(ref: .task("t"), note: "", revision: 1)
        editor.draft = "Next: call back"
        await editor.save(with: core.park)
        #expect(editor.phase == .failed(.unavailable) && editor.draft == "Next: call back")
        editor.edited()
        #expect(editor.phase == .editing)
    }
}
