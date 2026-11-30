import Foundation
import Testing

@testable import TasklineKit

/// Groups in the sidebar and in the inspector (docs/data-model.md §5,
/// docs/product.md "Main window"): two levels, created and renamed through
/// the outbox, and tasks moved between them and within the manual order of
/// a list, each move undoable.
@MainActor
@Suite("Groups")
struct GroupTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
    }

    private func started() async -> TaskStore {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.completedLinger = .milliseconds(30)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    private func names(_ store: TaskStore) -> [String] { store.groupRows.map(\.name) }

    private func ids(_ store: TaskStore, _ list: TaskList) -> [String] { store.rows(in: list).map(\.id) }

    @Test func groupOrganizationCanChangeWithoutARename() async throws {
        let group = core.externalGroup("Research")
        let store = await started()
        let organization = "6028a4bd-2ba5-4a93-8319-5fa638c3f37a"
        #expect(store.renameGroup(group, to: "Research", organizationID: .set(organization)) == .queued(groupID: group))
        let pending = try #require(store.state.outbox.first)
        guard case .group(.update(let params)) = pending.kind else {
            Issue.record("the queue has no group update")
            return
        }
        #expect(params.name == .absent)
        #expect(params.organizationID == .set(organization))
        #expect(params.expectedRevision > 0)
        await store.prepareForQuit()
    }

    /// Each root group by its key, followed by its subgroups by theirs;
    /// archived groups and the subgroups of archived root groups stay out
    /// of the sidebar but count for names.
    @Test func groupsLoadInSidebarOrder() async throws {
        let work = core.externalGroup("Work")
        let home = core.externalGroup("Home")
        core.externalGroup("Reports", parent: work)
        core.externalGroup("Taxes", parent: work)
        let old = core.externalGroup("Old", archived: true)
        core.externalGroup("Inside old", parent: old)
        core.externalGroup("Shelved", parent: home, archived: true)
        let store = await started()

        #expect(names(store) == ["Work", "Reports", "Taxes", "Home"])
        #expect(store.groupRows.map(\.isRoot) == [true, false, false, true])
        #expect(store.groupRows.allSatisfy { !$0.isSaving })
        #expect(store.groupName(old) == "Old")
        #expect(store.groupRow(old) == nil)
        #expect(store.createGroup(named: "old") == .invalid(.duplicate))
        #expect(store.createGroup(named: "shelved", under: home) == .invalid(.duplicate))
        #expect(core.calls(.groupsList).count == 1)
    }

    /// A group another client makes or renames reaches the sidebar through
    /// the change feed.
    @Test func otherClientsChangesFollow() async throws {
        let work = core.externalGroup("Work")
        let store = await started()
        core.externalGroup(work) { $0.name = "Office" }
        let errands = core.externalGroup("Errands")
        await eventually { names(store) == ["Office", "Errands"] }
        core.externalGroup(errands) { $0.archivedAt = Timestamp(Date()) }
        await eventually { names(store) == ["Office"] }
    }

    /// A new group and a subgroup show at once, marked as saving, and stay
    /// where they are once the core has them.
    @Test func aNewGroupShowsAtOnce() async throws {
        let home = core.externalGroup("Home")
        let store = await started()
        guard case .queued(let work) = store.createGroup(named: "  Work ") else {
            Issue.record("the group was not queued")
            return
        }
        guard case .queued(let reports) = store.createGroup(named: "Reports", under: work) else {
            Issue.record("the subgroup was not queued")
            return
        }
        #expect(store.createGroup(named: "Garden", under: home) != .unavailable)
        #expect(store.createGroup(named: "Deeper", under: reports) == .unavailable, "groups have two levels")
        #expect(names(store).prefix(3) == ["Home", "Garden", "Work"])
        #expect(store.groupRow(work)?.isSaving == true)
        #expect(store.groupRow(reports)?.parentID == work)

        await eventually { store.pendingCount == 0 }
        #expect(names(store) == ["Home", "Garden", "Work", "Reports"])
        #expect(store.groupRows.allSatisfy { !$0.isSaving })
        #expect(core.groups[work]?.name == "Work")
        #expect(core.groups[reports]?.parentID == work)
        #expect(core.calls(.groupsCreate).count == 3)
        #expect(store.notices.isEmpty, "\(store.notices)")
    }

    /// A name the core would refuse is not queued: the title rule, and the
    /// name key of every sibling, archived ones and new ones included.
    @Test func namesFollowTheCoresRules() async throws {
        let work = core.externalGroup("Work")
        let store = await started()
        #expect(store.createGroup(named: " ") == .invalid(.empty))
        #expect(store.createGroup(named: "Wo\trk") == .invalid(.invalidCharacter))
        let long = String(repeating: "g", count: TitleCheck.maxLength + 1)
        #expect(store.createGroup(named: long) == .invalid(.tooLong(count: TitleCheck.maxLength + 1)))
        #expect(store.createGroup(named: "WORK") == .invalid(.duplicate))
        #expect(store.createGroup(named: "Work", under: work) != .invalid(.duplicate), "another parent")
        #expect(store.createGroup(named: "Garden") != .invalid(.duplicate))
        #expect(store.createGroup(named: "garden") == .invalid(.duplicate), "a group still being saved")
        #expect(TaskStore.nameKey("ACME Dvořák") == "acme dvořák")
        #expect(TaskStore.nameKey("\u{130}stanbul") == "istanbul", "the simple mapping of U+0130 is one code point")
        await eventually { store.pendingCount == 0 }
        #expect(store.notices.isEmpty, "\(store.notices)")
    }

    /// A rename shows at once and reaches the core at the revision shown;
    /// the same name is no change.
    @Test func aRenameShowsAtOnce() async throws {
        let work = core.externalGroup("Work")
        let home = core.externalGroup("Home")
        let store = await started()
        #expect(store.renameGroup(work, to: "Work ") == .unchanged)
        #expect(store.renameGroup(work, to: "home") == .invalid(.duplicate))
        #expect(store.renameGroup(work, to: "Office") == .queued(groupID: work))
        #expect(names(store) == ["Office", "Home"])
        #expect(store.renameGroup(home, to: "OFFICE") == .invalid(.duplicate), "a name still being saved")
        await eventually { store.pendingCount == 0 }
        #expect(core.groups[work]?.name == "Office")
        #expect(core.groups[work]?.revision == 2)
        #expect(names(store) == ["Office", "Home"])

        guard case .queued(let new) = store.createGroup(named: "New") else {
            Issue.record("the group was not queued")
            return
        }
        #expect(store.renameGroup(new, to: "Newer") == .unavailable, "the core does not have it yet")
    }

    /// A rename of a group that changed elsewhere is not applied: the
    /// sidebar shows the group as it is and a notice says so. A group the
    /// core refuses to create leaves the sidebar the same way.
    @Test func aRefusedGroupChangeShowsTheGroupsAsTheyAre() async throws {
        let work = core.externalGroup("Work")
        let store = await started()
        core.externalGroup(work, feed: false) { $0.name = "Office" }
        #expect(store.renameGroup(work, to: "Job") == .queued(groupID: work))
        // The entry leaves the outbox before the groups are read again.
        await eventually { store.notices.count == 1 }
        #expect(store.pendingCount == 0)
        #expect(names(store) == ["Office"])
        #expect(store.notices.last?.kind == .changedElsewhere(title: "Office"))
        #expect(core.groups[work]?.name == "Office")

        core.externalGroup("Garden", feed: false)
        guard case .queued(let garden) = store.createGroup(named: "Garden") else {
            Issue.record("the group was not queued")
            return
        }
        await eventually { store.notices.count == 2 }
        #expect(store.pendingCount == 0)
        #expect(store.groupRow(garden) == nil)
        #expect(names(store) == ["Office", "Garden"])
        guard case .refused(let title, _)? = store.notices.last?.kind else {
            Issue.record("no notice of the refusal: \(store.notices)")
            return
        }
        #expect(title == "Garden")
    }

    /// A move to a group shows at once in both lists, reaches the core as
    /// tasks.move, and its undo puts the task back in its place.
    @Test func aMoveShowsAtOnceAndUndoes() async throws {
        let work = core.externalGroup("Work")
        let first = core.external(title: "Call the bank")
        let second = core.external(title: "Book the flight")
        let store = await started()
        #expect(ids(store, .filter(.inbox)) == [first, second])

        let step = try #require(store.edit(first, .group(work)).undo)
        #expect(step.edit == .group(nil, after: .null))
        #expect(store.task(first)?.groupID == work)
        #expect(ids(store, .group(work)) == [first])
        #expect(ids(store, .filter(.inbox)) == [second])
        #expect(store.groupCounts[work] == 1)
        #expect(store.count(in: .filter(.inbox)) == 1)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[first]?.groupID == work)
        #expect(core.calls(.tasksMove).count == 1)
        #expect(core.calls(.tasksUpdate).isEmpty)

        #expect(store.undo(step, of: first).undo?.edit == .group(work, after: .null))
        #expect(ids(store, .filter(.inbox)) == [first, second])
        #expect(ids(store, .group(work)).isEmpty)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[first]?.groupID == nil)
        #expect(ids(store, .filter(.inbox)) == [first, second])
        #expect(store.notices.isEmpty, "\(store.notices)")
    }

    /// Inbox and a group keep their manual order: a move after a task, or
    /// first, shows at once and stays once the core has its key; a move to
    /// where the task is already is no change.
    @Test func theManualOrderChangesWithinAList() async throws {
        let one = core.external(title: "One")
        let two = core.external(title: "Two")
        let three = core.external(title: "Three")
        let store = await started()
        #expect(store.edit(two, .group(nil, after: .set(one))) == .unchanged)
        #expect(store.edit(two, .group(nil, after: .set(two))) == .unchanged)
        #expect(store.edit(one, .group(nil, after: .null)) == .unchanged)
        #expect(store.edit(one, .group(nil)) == .unchanged)

        let step = try #require(store.edit(three, .group(nil, after: .set(one))).undo)
        #expect(step.edit == .group(nil, after: .set(two)))
        #expect(ids(store, .filter(.inbox)) == [one, three, two])
        #expect(store.edit(two, .group(nil, after: .null)).undo?.edit == .group(nil, after: .set(three)))
        #expect(ids(store, .filter(.inbox)) == [two, one, three])
        await eventually { store.pendingCount == 0 }
        #expect(ids(store, .filter(.inbox)) == [two, one, three])
        #expect(core.calls(.tasksMove).count == 2)
        #expect(TaskList.filter(.inbox).isManual)
        #expect(!TaskList.filter(.all).isManual)
    }

    /// A move the core refuses because the task changed elsewhere waits in
    /// the inspector's banner, as any other edit does.
    @Test func aConflictedMoveWaitsForTheUser() async throws {
        let work = core.externalGroup("Work")
        let id = core.external(title: "Renew the passport")
        let store = await started()
        core.external(id) { $0.title = "Renew the passport today" }
        #expect(store.edit(id, .group(work)).undo != nil)
        await eventually { !store.conflicts(of: id).isEmpty }
        #expect(store.conflicts(of: id) == [.group(work)])
        #expect(store.task(id)?.groupID == nil)
        #expect(store.notices.first?.kind == .changedElsewhere(title: "Renew the passport today"))
        #expect(store.reapplyConflicts(of: id).count == 1)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.groupID == work)
    }

    /// The window's capture field adds to the group the window shows, and
    /// the new task shows there at once.
    @Test func captureGoesIntoTheGroupShown() async throws {
        let work = core.externalGroup("Work")
        let store = await started()
        store.setDraft("Send the report", for: .window)
        guard case .queued(let id) = store.capture(from: .window, into: work) else {
            Issue.record("the capture was not queued")
            return
        }
        #expect(ids(store, .group(work)) == [id])
        #expect(ids(store, .filter(.inbox)).isEmpty)
        #expect(store.count(in: .group(work)) == 1)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.groupID == work)
        #expect(ids(store, .group(work)) == [id])
    }

    /// Inbox holds the tasks of no group and Waiting the waiting ones; both
    /// count only working tasks.
    @Test func inboxAndWaitingFilter() async throws {
        let work = core.externalGroup("Work")
        let loose = core.external(title: "Loose")
        let filed = core.external(title: "Filed")
        core.external(filed) { $0.groupID = work }
        let waiting = core.external(title: "Waiting on Anna")
        core.external(waiting) { $0.status = .waiting }
        let done = core.external(title: "Done")
        core.external(done) { $0.status = .completed }
        let store = await started()
        #expect(Set(ids(store, .filter(.inbox))) == [loose, waiting])
        #expect(ids(store, .filter(.waiting)) == [waiting])
        #expect(ids(store, .group(work)) == [filed])
        #expect(store.count(in: .filter(.inbox)) == 2)
        #expect(store.count(in: .filter(.waiting)) == 1)
    }

    /// The window shows the group it showed when the app quit, and a file
    /// of an earlier build, which has no group, reads as before.
    @Test func theWindowKeepsTheGroupShown() async throws {
        let work = core.externalGroup("Work")
        let store = await started()
        store.windowState = WindowState(filter: .all, selection: nil, group: work)
        #expect(store.windowState.list == .group(work))
        await store.prepareForQuit()
        #expect(stateStore.load().window.list == .group(work))
        let earlier = Data(#"{"version":1,"window":{"filter":"all","selection":"t-1"}}"#.utf8)
        let state = try JSONDecoder().decode(AppState.self, from: earlier)
        #expect(state.window == WindowState(filter: .all, selection: "t-1"))
        #expect(state.window.list == .filter(.all))
    }
}

/// The group commands as the app encodes them: a parent or a target that
/// means "none" is sent as null, since the core requires the member, and a
/// placement left out is not sent at all.
@Suite("Group commands")
struct GroupCommandTests {
    private func object(_ value: some Encodable) throws -> [String: JSONValue] {
        guard case .object(let members) = try JSONDecoder().decode(JSONValue.self, from: JSONEncoder.ipc.encode(value))
        else { throw CocoaError(.coderInvalidValue) }
        return members
    }

    @Test func requiredNullsAreSentAndAbsentPlacesAreNot() throws {
        let create = try object(
            IPC.CreateGroupParams(workspaceID: "w", idempotencyKey: "k", id: "g", name: "Work", parentID: nil))
        #expect(create["after_id"] == nil)
        #expect(create["parent_id"] == nil)
        let move = try object(
            IPC.MoveGroupParams(
                workspaceID: "w", idempotencyKey: "k", id: "g", expectedRevision: 2, parentID: nil, afterID: .null))
        #expect(move["parent_id"] == .null)
        #expect(move["after_id"] == .null)
        let delete = try object(
            IPC.DeleteGroupParams(workspaceID: "w", idempotencyKey: "k", id: "g", expectedRevision: 2, moveTasksTo: nil)
        )
        #expect(delete["move_tasks_to"] == .null)
        let list = try object(IPC.ListGroupsParams(workspaceID: "w", includeArchived: true))
        #expect(list == ["workspace_id": .string("w"), "include_archived": .bool(true)])
        let update = try object(
            IPC.UpdateGroupParams(
                workspaceID: "w", idempotencyKey: "k", id: "g", expectedRevision: 1, name: .set("Job")))
        #expect(update["name"] == .string("Job"))
        #expect(update["organization_id"] == nil)
    }
}
