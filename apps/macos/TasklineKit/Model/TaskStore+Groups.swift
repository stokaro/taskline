import Foundation

// The groups of the sidebar (docs/data-model.md §5): loading them, following
// their changes, and creating and renaming them through the outbox.
extension TaskStore {
    /// The groups the sidebar shows, in its order: each root group by its
    /// sort key, followed by its subgroups by theirs. Archived groups and
    /// the subgroups of archived root groups are left out. A group created
    /// here shows at once, last among its siblings, and a new name shows
    /// before the core acknowledges it.
    public var groupRows: [GroupRow] {
        var names: [String: String] = [:]
        var created: [IPC.CreateGroupParams] = []
        let known = Set(groups.map(\.id))
        for entry in state.outbox {
            guard case .group(let mutation) = entry.kind else { continue }
            switch mutation {
            case .create(let params):
                if let id = params.id, !known.contains(id) { created.append(params) }
            case .update(let params):
                if case .set(let name) = params.name { names[params.id] = name }
            }
        }
        let live = groups.filter { $0.deletedAt == nil }
        let archivedRoots = Set(live.filter { $0.parentID == nil && $0.archivedAt != nil }.map(\.id))
        var rows = Self.sidebarOrder(live).compactMap { group -> GroupRow? in
            guard group.archivedAt == nil, !archivedRoots.contains(group.parentID ?? "") else { return nil }
            return GroupRow(id: group.id, name: names[group.id] ?? group.name, parentID: group.parentID)
        }
        for params in created {
            guard let id = params.id else { continue }
            let row = GroupRow(id: id, name: names[id] ?? params.name, parentID: params.parentID, isSaving: true)
            guard let parent = params.parentID else {
                rows.append(row)
                continue
            }
            guard let index = rows.firstIndex(where: { $0.id == parent }) else { continue }
            let end = rows[(index + 1)...].firstIndex { $0.parentID != parent } ?? rows.endIndex
            rows.insert(row, at: end)
        }
        return rows
    }

    /// The group with id as the sidebar shows it.
    public func groupRow(_ id: String) -> GroupRow? { groupRows.first { $0.id == id } }

    /// The name of any group the core has, an archived one included.
    public func groupName(_ id: String) -> String? {
        groupRow(id)?.name ?? groups.first { $0.id == id }?.name
    }

    /// Groups in sidebar order: each root group by its sort key, followed by
    /// its subgroups by theirs. Keys compare by their UTF-8 bytes, then by
    /// ID (docs/data-model.md §5).
    nonisolated static func sidebarOrder(_ groups: [IPC.Group]) -> [IPC.Group] {
        let precedes = { (lhs: IPC.Group, rhs: IPC.Group) -> Bool in
            if lhs.sortKey != rhs.sortKey { return lhs.sortKey.utf8.lexicographicallyPrecedes(rhs.sortKey.utf8) }
            return lhs.id < rhs.id
        }
        let children = Dictionary(grouping: groups.filter { $0.parentID != nil }) { $0.parentID ?? "" }
        return groups.filter { $0.parentID == nil }.sorted(by: precedes).flatMap { root in
            [root] + (children[root.id] ?? []).sorted(by: precedes)
        }
    }

    /// Why name cannot be the name of a group under parent, nil for a root
    /// group: the title rule, and no other group with the same parent, the
    /// archived ones included, may have the same name key (nameKey).
    /// The group being renamed, if any, is left out of the comparison.
    public func groupNameProblem(_ name: String, under parent: String?, renaming: String? = nil) -> GroupNameProblem? {
        switch TitleCheck(name) {
        case .empty: return .empty
        case .tooLong(let count): return .tooLong(count: count)
        case .invalidCharacter: return .invalidCharacter
        case .valid(let trimmed):
            let key = Self.nameKey(trimmed)
            let shown = groupRows
            let names = Dictionary(shown.map { ($0.id, $0.name) }) { first, _ in first }
            let siblings = groups.filter { $0.deletedAt == nil && $0.parentID == parent && $0.id != renaming }
                .map { names[$0.id] ?? $0.name }
            let pending = shown.filter { $0.isSaving && $0.parentID == parent && $0.id != renaming }.map(\.name)
            return (siblings + pending).contains { Self.nameKey($0) == key } ? .duplicate : nil
        }
    }

    /// The key the core compares names by: each code point replaced by its
    /// simple lowercase mapping, without normalization. Swift has only the
    /// full mapping, which differs from the simple one by more than one
    /// code point, and then begins with it (U+0130 maps to "i" and a dot).
    nonisolated static func nameKey(_ name: String) -> String {
        var key = String.UnicodeScalarView()
        for scalar in name.unicodeScalars {
            key.append(scalar.properties.lowercaseMapping.unicodeScalars.first ?? scalar)
        }
        return String(key)
    }

    /// Queues a new group under parent, a root group, or a new root group
    /// without one. It shows in the sidebar at once.
    @discardableResult
    public func createGroup(
        named name: String, under parent: String? = nil, organizationID: String? = nil
    ) -> GroupNameResult {
        guard canCapture else { return .unavailable }
        if let parent {
            guard let row = groupRow(parent), row.isRoot else { return .unavailable }
        }
        if let problem = groupNameProblem(name, under: parent) { return .invalid(problem) }
        guard case .valid(let trimmed) = TitleCheck(name) else { return .invalid(.empty) }
        let key = Self.newKey()
        let id = Self.newKey()
        let params = IPC.CreateGroupParams(
            workspaceID: "", idempotencyKey: key, id: id, name: trimmed, parentID: parent,
            organizationID: organizationID)
        enqueue(PendingMutation(id: key, kind: .group(.create(params)), queuedAt: now()))
        return .queued(groupID: id)
    }

    /// Queues a group's name and optional organization change at the
    /// revision shown. The same command can change either or both.
    @discardableResult
    public func renameGroup(
        _ id: String, to name: String, organizationID: IPC.Patch<String> = .absent
    ) -> GroupNameResult {
        guard let group = groups.first(where: { $0.id == id }), let row = groupRow(id) else { return .unavailable }
        if let problem = groupNameProblem(name, under: group.parentID, renaming: id) { return .invalid(problem) }
        guard case .valid(let trimmed) = TitleCheck(name) else { return .invalid(.empty) }
        let namePatch: IPC.Patch<String> = trimmed == row.name ? .absent : .set(trimmed)
        guard namePatch != .absent || organizationID != .absent else { return .unchanged }
        let key = Self.newKey()
        let params = IPC.UpdateGroupParams(
            workspaceID: "", idempotencyKey: key, id: id, expectedRevision: group.revision,
            name: namePatch, organizationID: organizationID)
        enqueue(PendingMutation(id: key, kind: .group(.update(params)), queuedAt: now()))
        return .queued(groupID: id)
    }

    /// Loads every group, archived ones included, so a new name can be
    /// checked against all of its siblings. A core that refuses the
    /// request, as one without groups would, leaves no groups.
    func loadGroups(_ session: any CoreCalling) async throws {
        let workspace = try workspace(session)
        do {
            let result = try await session.call(
                .groupsList, IPC.ListGroupsParams(workspaceID: workspace, includeArchived: true),
                as: IPC.ListGroupsResult.self, timeout: IPC.defaultTimeout)
            groups = result.groups
        } catch let error as CallError where !error.isRetryable {
            groups = []
        }
    }

    /// Records a group as a command returned it. An older revision than the
    /// one shown is ignored.
    func upsertGroup(_ group: IPC.Group) {
        guard let index = groups.firstIndex(where: { $0.id == group.id }) else {
            groups.append(group)
            return
        }
        guard groups[index].revision <= group.revision else { return }
        groups[index] = group
    }

    /// Handles a group change the core refused: the sidebar shows the groups
    /// as they are, and a notice says what was not applied.
    func refusedGroup(_ mutation: GroupMutation, _ refusal: Refusal, session: any CoreCalling) async {
        try? await loadGroups(session)
        let name: String
        switch mutation {
        case .create(let params): name = params.name
        case .update(let params): name = groups.first { $0.id == params.id }?.name ?? ""
        }
        let kind: Notice.Kind =
            switch refusal.code {
            case .revisionConflict?: .changedElsewhere(title: name)
            case .notFound?: .gone(title: name)
            default: .refused(title: name, message: refusal.message)
            }
        notices.append(Notice(id: UUID(), kind: kind))
    }
}
