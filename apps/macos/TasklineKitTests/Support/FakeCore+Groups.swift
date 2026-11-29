import Foundation
import Synchronization

@testable import TasklineKit

// The fake core's groups (docs/data-model.md §5) and tasks.move: the rules
// the sidebar, the group field and the manual order rely on. Sort keys are
// fixed-width decimals, so their bytes sort as their values do; the core's
// keys differ, and the app never reads them as numbers.
extension FakeCore {
    var groups: [String: IPC.Group] { state.withLock { $0.groups } }

    /// A group made by another client under parent, or a root group.
    /// Without feed, the change feed does not report it, so a client sees
    /// it only when it reads the groups again.
    @discardableResult
    func externalGroup(_ name: String, parent: String? = nil, archived: Bool = false, feed: Bool = true) -> String {
        state.withLock { state in
            var group = Self.newGroup(id: UUID().uuidString.lowercased(), name: name, parent: parent)
            group.sortKey = Self.groupPlace(.absent, under: parent, state, excluding: group.id)
            if archived { group.archivedAt = Timestamp(Date()) }
            Self.commit(&state, &group, feed: feed)
            return group.id
        }
    }

    /// A change of a group by another client, reported by the change feed
    /// unless feed is false.
    func externalGroup(_ id: String, feed: Bool = true, change: (inout IPC.Group) -> Void) {
        state.withLock { state in
            guard var group = state.groups[id] else { return }
            change(&group)
            Self.commit(&state, &group, feed: feed)
        }
    }

    /// Applies a group command or tasks.move and returns the JSON of its
    /// result, or nil when method is not one; groups.list too.
    static func groupMethod(
        _ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State
    ) throws -> Data? {
        switch method {
        case IPC.Method.groupsList.rawValue:
            state.calls.append(Call(method: method))
            let params = try decoder.decode(IPC.ListGroupsParams.self, from: params)
            let live = state.groups.values.filter { $0.deletedAt == nil }
            let archivedRoots = Set(live.filter { $0.parentID == nil && $0.archivedAt != nil }.map(\.id))
            let shown = live.filter { group in
                params.includeArchived == true
                    || (group.archivedAt == nil && !archivedRoots.contains(group.parentID ?? ""))
            }
            return try JSONEncoder.ipc.encode(IPC.ListGroupsResult(groups: TaskStore.sidebarOrder(shown)))
        case IPC.Method.groupsCreate.rawValue:
            let params = try decoder.decode(IPC.CreateGroupParams.self, from: params)
            return try mutateGroup(&state, method, params.idempotencyKey) { state in
                if let parent = params.parentID {
                    guard let root = state.groups[parent], root.deletedAt == nil else {
                        throw refusal(method, "not_found")
                    }
                    guard root.parentID == nil else { throw refusal(method, "validation_failed") }
                }
                try checkName(params.name, under: params.parentID, state, excluding: nil, method)
                var group = newGroup(
                    id: params.id ?? UUID().uuidString.lowercased(), name: params.name, parent: params.parentID)
                group.sortKey = groupPlace(params.afterID, under: params.parentID, state, excluding: group.id)
                commit(&state, &group)
                return group
            }
        case IPC.Method.groupsUpdate.rawValue:
            let params = try decoder.decode(IPC.UpdateGroupParams.self, from: params)
            return try mutateGroup(&state, method, params.idempotencyKey) { state in
                guard var group = state.groups[params.id], group.deletedAt == nil else {
                    throw refusal(method, "not_found")
                }
                guard group.revision == params.expectedRevision else { throw refusal(method, "revision_conflict") }
                if case .set(let name) = params.name {
                    try checkName(name, under: group.parentID, state, excluding: group.id, method)
                    group.name = name
                }
                commit(&state, &group)
                return group
            }
        case IPC.Method.tasksMove.rawValue:
            let params = try decoder.decode(IPC.MoveTaskParams.self, from: params)
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, params.id, params.expectedRevision)
                if let group = params.groupID, state.groups[group].map({ $0.deletedAt == nil }) != true {
                    throw Self.refusal(method, "not_found")
                }
                task.sortKey = try Self.place(params.afterID, in: params.groupID, state, excluding: task.id)
                task.groupID = params.groupID
                commit(&state, &task)
                return task
            }
        default:
            return nil
        }
    }

    /// The sort key of a task placed in the manual order of group, nil for
    /// Inbox: last for absent, first for null, right after a task of the
    /// list for its ID.
    static func place(
        _ after: IPC.Patch<String>, in group: String?, _ state: State, excluding id: String
    ) throws -> String {
        let keys = state.tasks.values
            .filter { $0.id != id && $0.groupID == group && $0.deletedAt == nil }
            .compactMap { task in task.sortKey.map { (id: task.id, key: $0) } }
            .sorted { $0.key.utf8.lexicographicallyPrecedes($1.key.utf8) }
        return try key(after, among: keys) { refusal(IPC.Method.tasksMove.rawValue, "validation_failed") }
    }

    /// The sort key of a group placed among the groups under parent.
    static func groupPlace(
        _ after: IPC.Patch<String>, under parent: String?, _ state: State, excluding id: String
    ) -> String {
        let keys = state.groups.values
            .filter { $0.id != id && $0.parentID == parent && $0.deletedAt == nil }
            .map { (id: $0.id, key: $0.sortKey) }
            .sorted { $0.key.utf8.lexicographicallyPrecedes($1.key.utf8) }
        return (try? key(after, among: keys) { LostReply() }) ?? keyText(1e9)
    }

    private static func key(
        _ after: IPC.Patch<String>, among keys: [(id: String, key: String)], invalid: () -> any Error
    ) throws -> String {
        let values = keys.map { Double($0.key) ?? 1e9 }
        switch after {
        case .absent:
            return keyText((values.last ?? 1e9) + 1000)
        case .null:
            return keyText((values.first ?? 1e9 + 1000) - 1000)
        case .set(let id):
            guard let index = keys.firstIndex(where: { $0.id == id }) else { throw invalid() }
            let next = index + 1 < values.count ? values[index + 1] : values[index] + 2000
            return keyText((values[index] + next) / 2)
        }
    }

    private static func keyText(_ value: Double) -> String { String(format: "%020.6f", value) }

    private static func checkName(
        _ name: String, under parent: String?, _ state: State, excluding id: String?, _ method: String
    ) throws {
        let key = TaskStore.nameKey(name)
        let taken = state.groups.values.contains { group in
            group.id != id && group.deletedAt == nil && group.parentID == parent && TaskStore.nameKey(group.name) == key
        }
        if taken {
            let field = IPC.FieldError(field: "name", reason: "duplicate", message: "the name is taken")
            throw refusal(method, "validation_failed", fields: [field])
        }
    }

    private static func newGroup(id: String, name: String, parent: String?) -> IPC.Group {
        let now = Timestamp(Date())
        return IPC.Group(
            id: id, workspaceID: workspace, revision: 0, name: name, sortKey: "", parentID: parent,
            organizationID: nil, effectiveOrganizationID: nil, createdAt: now, createdBy: "owner", updatedAt: now,
            updatedBy: "owner", archivedAt: nil, deletedAt: nil)
    }

    private static func commit(_ state: inout State, _ group: inout IPC.Group, feed: Bool = true) {
        group.revision += 1
        group.updatedAt = Timestamp(Date())
        state.groups[group.id] = group
        guard feed else { return }
        state.seq += 1
        state.changes.append(
            IPC.Change(seq: state.seq, kind: "group", id: group.id, revision: group.revision, op: .changed))
    }

    /// Runs a group command once per idempotency key, as mutate does a
    /// task command.
    private static func mutateGroup(
        _ state: inout State, _ method: String, _ key: String, _ apply: (inout State) throws -> IPC.Group
    ) throws -> Data {
        state.calls.append(Call(method: method, key: key))
        if let earlier = state.replies[key] {
            guard earlier.method == method else { throw refusal(method, "idempotency_conflict") }
            var replay = earlier.result
            replay.replayed = true
            return try JSONEncoder.ipc.encode(replay)
        }
        let group = try apply(&state)
        let result = IPC.MutationResult(
            outcome: .applied, replayed: nil, command: method, commitSeq: state.seq,
            affected: [IPC.Affected(kind: "group", id: group.id, revision: group.revision)], group: group)
        state.replies[key] = (method, result)
        if state.loseReply.remove(method) != nil { throw LostReply() }
        return try JSONEncoder.ipc.encode(result)
    }
}
