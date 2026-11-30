import Foundation

/// A task's organization as the inspector sets it (docs/data-model.md §4):
/// the group's, which a move changes; personal for the task itself; or one
/// organization for the task itself.
public enum OrganizationChoice: Codable, Hashable, Sendable {
    case inherited
    case personal
    case organization(String)

    /// The task's choice as the inspector shows it.
    public static func of(_ task: IPC.TaskSummary) -> Self { Self(task) }

    init(_ task: IPC.TaskSummary) {
        if task.organizationAssignment == .explicit {
            self = task.organizationID.map(Self.organization) ?? .personal
        } else {
            self = .inherited
        }
    }

    init(_ params: IPC.AssignTaskOrganizationParams) {
        if params.organizationAssignment == .explicit {
            self = params.organizationID.map(Self.organization) ?? .personal
        } else {
            self = .inherited
        }
    }
}

/// Who set a task's organization on the task itself, as tasks.get says it
/// (organization_assigned_by): the user, here or through the CLI, or an
/// MCP client by its registered name.
public enum OrganizationAuthor: Hashable, Sendable {
    case user
    case client(String)
}

/// Where a task's organization comes from, as the inspector says it.
public enum OrganizationSource: Hashable, Sendable {
    /// From the task's group, or personal in Inbox (groupID nil).
    case group(String?)
    /// Set for the task. The author is nil until the task is read, and
    /// from a core that does not say.
    case task(by: OrganizationAuthor?)
}

// The organizations of the workspace and a task's assignment. An assignment
// by hand applies at once, with no confirmation, and Undo puts the earlier
// one back; one by a CLI or MCP client arrives through the change feed as
// any other change and needs no approval here (docs/security-and-policy.md
// rule 6).
extension TaskStore {
    /// The organizations of the workspace, by name.
    public var organizationRows: [IPC.Organization] { organizations }

    /// The effective organization of a group, nil for personal.
    public func groupOrganization(_ id: String) -> String? {
        groups.first { $0.id == id }?.effectiveOrganizationID
    }

    /// The group's own setting before inheritance from its parent.
    public func assignedGroupOrganization(_ id: String) -> String? {
        groups.first { $0.id == id }?.organizationID
    }

    public func organizationName(_ id: String) -> String? {
        organizations.first { $0.id == id }?.name
    }

    public var captureGroup: String? { state.drafts[Surface.panel.rawValue]?.groupID }

    public var captureOrganization: OrganizationChoice {
        state.drafts[Surface.panel.rawValue]?.organization ?? .inherited
    }

    public var captureCollectionGuide: Bool {
        collectionGuide(.panel, state.drafts[Surface.panel.rawValue], nil) ?? false
    }

    func collectionGuide(_ surface: Surface, _ draft: Draft?, _ group: String?) -> Bool? {
        guard surface == .panel else { return nil }
        let enabled = draft?.collectionGuide ?? state.collectionGuideGroups.contains(group ?? draft?.groupID ?? "")
        return enabled ? true : nil
    }

    public func setCaptureCollectionGuide(_ enabled: Bool) {
        var draft = state.drafts[Surface.panel.rawValue] ?? Draft()
        let destination = draft.groupID ?? ""
        var defaults = Set(state.collectionGuideGroups)
        if enabled {
            defaults.insert(destination)
        } else {
            defaults.remove(destination)
        }
        state.collectionGuideGroups = defaults.sorted()
        draft.collectionGuide = enabled
        state.drafts[Surface.panel.rawValue] = draft
        saveDraftsSoon()
    }

    public func setCaptureGroup(_ id: String?) {
        var draft = state.drafts[Surface.panel.rawValue] ?? Draft()
        guard draft.groupID != id else { return }
        draft.groupID = id
        draft.collectionGuide = nil
        state.drafts[Surface.panel.rawValue] = draft
        saveDraftsSoon()
    }

    public func setCaptureOrganization(_ organization: OrganizationChoice) {
        var draft = state.drafts[Surface.panel.rawValue] ?? Draft()
        draft.organization = organization == .inherited ? nil : organization
        state.drafts[Surface.panel.rawValue] = draft
        saveDraftsSoon()
    }

    /// The organization a task belongs to now, nil for personal, and where
    /// that comes from.
    public func organization(of id: String) -> (organizationID: String?, source: OrganizationSource)? {
        guard let task = tasks[id] else { return nil }
        let source: OrganizationSource =
            task.organizationAssignment == .explicit ? .task(by: organizationAuthor(of: task)) : .group(task.groupID)
        return (task.effectiveOrganizationID, source)
    }

    /// The author of the task's explicit organization: the user while an
    /// assignment made here waits in the outbox, and otherwise the author
    /// the last read of the task named, as long as the task still has the
    /// organization it had then. An assignment since, by anyone, is read
    /// again with the change feed's next page.
    private func organizationAuthor(of task: IPC.TaskSummary) -> OrganizationAuthor? {
        let queued = state.outbox.contains { entry in
            if case .assign(let params) = entry.kind { return params.id == task.id }
            return false
        }
        if queued { return .user }
        guard let read = references[task.id], read.organization == OrganizationChoice(task),
            let author = read.organizationAssignedBy
        else { return nil }
        switch author.actorKind {
        case .user: return .user
        case .client: return author.clientName.map(OrganizationAuthor.client)
        default: return nil
        }
    }

    /// Loads the organizations, when the core lists them.
    func loadOrganizations(_ session: any CoreCalling) async throws {
        guard session.hello.methods.contains(IPC.Method.organizationsList.rawValue) else { return }
        let result = try await session.call(
            .organizationsList, IPC.ListOrganizationsParams(workspaceID: try workspace(session)),
            as: IPC.ListOrganizationsResult.self, timeout: IPC.defaultTimeout)
        organizations = result.organizations
    }

    public func refreshOrganizationSettings() async throws {
        let session = try await settingsSession()
        try await loadOrganizations(session)
    }

    public func saveOrganizationName(
        _ name: String, replacing organization: IPC.Organization?, key: String
    ) async throws {
        let session = try await settingsSession()
        let method: IPC.Method = organization == nil ? .organizationsCreate : .organizationsRename
        let params = OrganizationNameChange(
            workspaceID: try workspace(session), idempotencyKey: key,
            id: organization?.id, expectedRevision: organization?.revision, name: name)
        _ = try await session.call(method, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        try await loadOrganizations(session)
    }

    public func setPersonalSourcesAllowed(_ allow: Bool, for organization: IPC.Organization) async throws {
        let session = try await settingsSession()
        let params = IPC.UpdateOrganizationParams(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(), id: organization.id,
            expectedRevision: organization.revision, personalSourcesAllowed: .set(allow))
        _ = try await session.call(
            .organizationsUpdate, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        try await loadOrganizations(session)
    }

    func queueAssignment(
        of id: String, to choice: OrganizationChoice, at revision: Int64, origin: String?
    ) -> EditResult {
        guard canEdit(id), var task = tasks[id] else { return .unavailable }
        let before = OrganizationChoice(task)
        guard before != choice else { return .unchanged }
        let key = Self.newKey()
        let params: IPC.AssignTaskOrganizationParams =
            switch choice {
            case .inherited:
                IPC.AssignTaskOrganizationParams(
                    workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision,
                    organizationAssignment: .inherited)
            case .personal:
                IPC.AssignTaskOrganizationParams(
                    workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision,
                    organizationAssignment: .explicit)
            case .organization(let organization):
                IPC.AssignTaskOrganizationParams(
                    workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision,
                    organizationAssignment: .explicit, organizationID: organization)
            }
        applyAssignment(params, to: &task)
        tasks[id] = task
        enqueue(PendingMutation(id: key, kind: .assign(params), queuedAt: now(), origin: origin))
        return .queued(UndoStep(edit: .organization(before), key: key))
    }

    /// Shows a queued assignment: an inherited task takes its group's
    /// effective organization, as in the core.
    func applyAssignment(_ params: IPC.AssignTaskOrganizationParams, to task: inout IPC.TaskSummary) {
        task.organizationAssignment = params.organizationAssignment
        switch params.organizationAssignment {
        case .explicit:
            task.organizationID = params.organizationID
            task.effectiveOrganizationID = params.organizationID
        case .inherited:
            task.organizationID = nil
            task.effectiveOrganizationID = task.groupID.flatMap { id in
                groups.first { $0.id == id }?.effectiveOrganizationID
            }
        }
    }
}

private struct OrganizationNameChange: Encodable, Sendable {
    let workspaceID: String
    let idempotencyKey: String
    let id: String?
    let expectedRevision: Int64?
    let name: String

    enum CodingKeys: String, CodingKey {
        case workspaceID = "workspace_id"
        case idempotencyKey = "idempotency_key"
        case id, name
        case expectedRevision = "expected_revision"
    }
}
