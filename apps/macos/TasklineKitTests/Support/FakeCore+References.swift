import Foundation
import Synchronization

@testable import TasklineKit

/// The links and contacts of the tasks in the fake core, and the contacts
/// of its workspace.
struct FakeReferences {
    var editBeforeLink = false
    var links: [String: [IPC.TaskLink]] = [:]
    var contacts: [String: [IPC.TaskContact]] = [:]
    var workspace: [IPC.ContactSummary] = []
}

// The commands on a task's links and contacts, contacts.create and
// contacts.list, in the fake core.
extension FakeCore {
    /// Lists the reference methods among those a new session's hello names.
    func offerReferences() {
        offers(
            .contactsCreate, .contactsList, .tasksAddLink, .tasksUpdateLink, .tasksRemoveLink, .tasksAddContact,
            .tasksRemoveContact)
    }

    var links: [String: [IPC.TaskLink]] { state.withLock { $0.references.links } }
    var relations: [String: [IPC.TaskContact]] { state.withLock { $0.references.contacts } }
    var workspaceContacts: [IPC.ContactSummary] { state.withLock { $0.references.workspace } }

    /// Adds a contact to the workspace, as another client does.
    @discardableResult
    func externalContact(_ name: String) -> String {
        state.withLock { state in
            let id = UUID().uuidString.lowercased()
            state.references.workspace.append(IPC.ContactSummary(id: id, revision: 1, displayName: name))
            state.seq += 1
            state.changes.append(IPC.Change(seq: state.seq, kind: "contact", id: id, revision: 1, op: .changed))
            return id
        }
    }

    private static func editBeforeLink(_ state: inout State, task: inout IPC.TaskSummary) {
        guard state.references.editBeforeLink else { return }
        state.references.editBeforeLink = false
        task.title = "Edited elsewhere"
        commit(&state, &task)
    }

    static func referenceMethod(
        _ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State
    ) throws -> Data? {
        switch method {
        case IPC.Method.contactsList.rawValue:
            state.calls.append(Call(method: method))
            let sorted = state.references.workspace.sorted { $0.displayName.lowercased() < $1.displayName.lowercased() }
            return try JSONEncoder.ipc.encode(IPC.ListContactsResult(contacts: sorted))
        case IPC.Method.contactsCreate.rawValue:
            return try createContact(try decoder.decode(IPC.CreateContactParams.self, from: params), &state)
        case IPC.Method.tasksAddLink.rawValue:
            let params = try decoder.decode(IPC.AddTaskLinkParams.self, from: params)
            return try mutate(&state, method, params.idempotencyKey) { state in
                var task = try relatedTask(state, method, params.taskID, params.expectedRevision)
                editBeforeLink(&state, task: &task)
                var links = state.references.links[task.id] ?? []
                guard !links.contains(where: { $0.kind == params.kind && $0.target == params.target }) else {
                    throw refusal(method, "validation_failed")
                }
                let now = Timestamp(Date())
                let link = IPC.TaskLink(
                    id: params.id ?? UUID().uuidString.lowercased(), kind: params.kind, target: params.target,
                    label: params.label, sourceOriginID: params.sourceOriginID, targetDeleted: nil, createdAt: now,
                    updatedAt: now)
                links.insert(link, at: min(params.position ?? links.count, links.count))
                state.references.links[task.id] = links
                commit(&state, &task)
                return task
            }
        case IPC.Method.tasksUpdateLink.rawValue:
            let params = try decoder.decode(IPC.UpdateTaskLinkParams.self, from: params)
            return try mutate(&state, method, params.idempotencyKey) { state in
                var task = try relatedTask(state, method, params.taskID, params.expectedRevision)
                guard let index = state.references.links[task.id]?.firstIndex(where: { $0.id == params.id }) else {
                    throw refusal(method, "validation_failed")
                }
                switch params.label {
                case .set(let label): state.references.links[task.id]?[index].label = label
                case .null: state.references.links[task.id]?[index].label = nil
                case .absent: break
                }
                commit(&state, &task)
                return task
            }
        case IPC.Method.tasksAddContact.rawValue:
            let params = try decoder.decode(IPC.AddTaskContactParams.self, from: params)
            return try mutate(&state, method, params.idempotencyKey) { state in
                var task = try relatedTask(state, method, params.taskID, params.expectedRevision)
                guard let contact = state.references.workspace.first(where: { $0.id == params.contactID }) else {
                    throw refusal(method, "validation_failed")
                }
                var contacts = state.references.contacts[task.id] ?? []
                let relation = IPC.TaskContact(
                    id: params.id ?? UUID().uuidString.lowercased(), contactID: contact.id,
                    displayName: contact.displayName, role: params.role)
                contacts.insert(relation, at: min(params.position ?? contacts.count, contacts.count))
                state.references.contacts[task.id] = contacts
                commit(&state, &task)
                return task
            }
        case IPC.Method.tasksRemoveLink.rawValue, IPC.Method.tasksRemoveContact.rawValue:
            let params = try decoder.decode(IPC.RemoveTaskRelationParams.self, from: params)
            return try mutate(&state, method, params.idempotencyKey) { state in
                var task = try relatedTask(state, method, params.taskID, params.expectedRevision)
                if method == IPC.Method.tasksRemoveLink.rawValue {
                    guard state.references.links[task.id]?.contains(where: { $0.id == params.id }) == true else {
                        throw refusal(method, "validation_failed")
                    }
                    state.references.links[task.id]?.removeAll { $0.id == params.id }
                } else {
                    guard state.references.contacts[task.id]?.contains(where: { $0.id == params.id }) == true else {
                        throw refusal(method, "validation_failed")
                    }
                    state.references.contacts[task.id]?.removeAll { $0.id == params.id }
                }
                commit(&state, &task)
                return task
            }
        default:
            return nil
        }
    }

    /// The task a command on its links or contacts names: at the expected
    /// revision when the command names one, as it is otherwise.
    private static func relatedTask(
        _ state: State, _ method: String, _ id: String, _ expected: Int64?
    ) throws -> IPC.TaskSummary {
        if let expected { return try task(state, method, id, expected) }
        guard let task = state.tasks[id], task.deletedAt == nil else { throw refusal(method, "not_found") }
        return task
    }

    private static func createContact(_ params: IPC.CreateContactParams, _ state: inout State) throws -> Data {
        let method = IPC.Method.contactsCreate.rawValue
        state.calls.append(Call(method: method, key: params.idempotencyKey))
        if let earlier = state.replies[params.idempotencyKey] {
            var replay = earlier.result
            replay.replayed = true
            return try JSONEncoder.ipc.encode(replay)
        }
        let now = Timestamp(Date())
        let contact = IPC.Contact(
            id: params.id ?? UUID().uuidString.lowercased(), workspaceID: Self.workspace, revision: 1,
            displayName: params.displayName, organizationName: nil, note: nil, methods: [], createdAt: now,
            createdBy: "owner", updatedAt: now, updatedBy: "owner")
        state.references.workspace.append(
            IPC.ContactSummary(id: contact.id, revision: 1, displayName: contact.displayName))
        state.seq += 1
        state.changes.append(IPC.Change(seq: state.seq, kind: "contact", id: contact.id, revision: 1, op: .changed))
        let result = IPC.MutationResult(
            outcome: .applied, replayed: nil, command: method, commitSeq: state.seq,
            affected: [IPC.Affected(kind: "contact", id: contact.id, revision: 1)], contact: contact)
        state.replies[params.idempotencyKey] = (method, result)
        return try JSONEncoder.ipc.encode(result)
    }
}
