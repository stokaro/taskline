import Foundation
import Synchronization

@testable import TasklineKit

// The lists of tasks that left the working lists, and the commands that
// bring them back and assign organizations, in the fake core.
extension FakeCore {
    /// Whether tasks.list with params lists task: by its scope, working
    /// when absent, and its statuses, every status when absent.
    static func lists(_ task: IPC.TaskSummary, _ params: IPC.ListTasksParams) -> Bool {
        let inScope =
            switch params.scope ?? .working {
            case .working: task.archivedAt == nil && task.deletedAt == nil
            case .archived: task.archivedAt != nil && task.deletedAt == nil
            case .deleted: task.deletedAt != nil
            }
        return inScope && (params.statuses.map { $0.contains(task.status) } ?? true)
    }

    static func listedTasks(_ state: State, _ params: IPC.ListTasksParams) -> [IPC.TaskSummary] {
        let listed = state.order.compactMap { state.tasks[$0] }.filter { Self.lists($0, params) }
        guard params.snoozedOnly == true else { return listed }
        let now = state.reminders.clock
        return listed.compactMap { original in
            var task = original
            task.snoozedUntil = state.reminders.byTask[task.id, default: []]
                .compactMap { $0.occurrence }
                .filter { $0.state == .snoozed && $0.alertAt.date > now }
                .map(\.alertAt).min()
            return task.snoozedUntil == nil ? nil : task
        }
    }

    /// Lists methods among those a new session's hello names.
    func offers(_ methods: IPC.Method...) {
        state.withLock { state in
            for method in methods where !state.hello.methods.contains(method.rawValue) {
                state.hello.methods.append(method.rawValue)
            }
        }
    }

    /// Adds an organization, as another client does.
    @discardableResult
    func externalOrganization(_ name: String) -> String {
        state.withLock { state in
            let now = Timestamp(Date())
            let id = UUID().uuidString.lowercased()
            state.organizations.append(
                IPC.Organization(
                    id: id, workspaceID: Self.workspace, revision: 1, name: name, personalSourcesAllowed: false,
                    createdAt: now, createdBy: "owner", updatedAt: now, updatedBy: "owner"))
            state.seq += 1
            state.changes.append(IPC.Change(seq: state.seq, kind: "organization", id: id, revision: 1, op: .changed))
            return id
        }
    }

    /// Assigns an organization to a task, as an MCP client does.
    func externalAssignment(_ id: String, to organization: String, by client: String) {
        state.withLock { state in
            guard var task = state.tasks[id] else { return }
            task.organizationAssignment = .explicit
            task.organizationID = organization
            task.effectiveOrganizationID = organization
            state.assignedBy[id] = IPC.OrganizationAssignedBy(
                actorKind: .client, clientName: client, at: Timestamp(Date()))
            Self.commit(&state, &task)
        }
    }

    /// The answer of tasks.get: the task with its author of an explicit
    /// organization.
    static func detail(_ task: IPC.TaskSummary, _ state: State) -> IPC.TaskDetail {
        IPC.TaskDetail(
            task: full(task, state), contacts: state.references.contacts[task.id] ?? [],
            links: state.references.links[task.id] ?? [],
            organizationAssignedBy: task.organizationAssignment == .explicit ? state.assignedBy[task.id] : nil)
    }

    static func shelfMethod(
        _ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State
    ) throws
        -> Data?
    {
        switch method {
        case IPC.Method.tasksUnarchive.rawValue, IPC.Method.tasksRestore.rawValue, IPC.Method.tasksArchive.rawValue,
            IPC.Method.tasksDelete.rawValue:
            let params = try decoder.decode(IPC.ChangeTaskParams.self, from: params)
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, params.id, params.expectedRevision)
                let now = Timestamp(Date())
                switch method {
                case IPC.Method.tasksArchive.rawValue: task.archivedAt = now
                case IPC.Method.tasksDelete.rawValue: task.deletedAt = now
                case IPC.Method.tasksUnarchive.rawValue: task.archivedAt = nil
                default: task.deletedAt = nil
                }
                Self.commit(&state, &task)
                return task
            }
        case IPC.Method.tasksAssignOrganization.rawValue:
            let params = try decoder.decode(IPC.AssignTaskOrganizationParams.self, from: params)
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, params.id, params.expectedRevision)
                task.organizationAssignment = params.organizationAssignment
                task.organizationID = params.organizationAssignment == .explicit ? params.organizationID : nil
                task.effectiveOrganizationID =
                    params.organizationAssignment == .explicit
                    ? params.organizationID
                    : task.groupID.flatMap { state.groups[$0]?.effectiveOrganizationID }
                state.assignedBy[task.id] =
                    params.organizationAssignment == .explicit
                    ? IPC.OrganizationAssignedBy(actorKind: .user, at: Timestamp(Date())) : nil
                Self.commit(&state, &task)
                return task
            }
        case IPC.Method.organizationsList.rawValue:
            state.calls.append(Call(method: method))
            let sorted = state.organizations.sorted { $0.name < $1.name }
            return try JSONEncoder.ipc.encode(IPC.ListOrganizationsResult(organizations: sorted))
        default:
            return nil
        }
    }
}
