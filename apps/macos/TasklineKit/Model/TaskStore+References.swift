import Foundation

/// What became of a change of a task's links or contacts.
public enum ReferenceResult: Equatable, Sendable {
    /// Queued; the ID names the link or the relation the change added,
    /// changed or removed.
    case queued(id: String)
    /// The core would refuse the text, so nothing was queued.
    case invalid(FieldProblem)
    /// The link, the relation or its task is not loaded.
    case unavailable
    /// The link or the relation already is as asked.
    case unchanged

    /// The ID of the link or relation, when the change was queued.
    public var id: String? {
        if case .queued(let id) = self { id } else { nil }
    }
}

// Adding, changing and removing a task's links and contacts (docs/ux.md
// §1): each change shows at once in the inspector and waits in the outbox
// with its key, and the app picks the ID of each new link and relation so
// the Undo can name it. The commands carry no revision: each link and
// relation has its own ID, so a change of one never replaces another, and
// a change made elsewhere since is never overwritten.
extension TaskStore {
    public static let maxLinkTarget = 2048
    public static let maxLinkLabel = 200
    public static let maxContactName = 200

    /// The contacts of the workspace, by name.
    public var contactRows: [IPC.ContactSummary] { contacts }

    /// Why the core would refuse a web link: it must be an HTTP or HTTPS
    /// URL with a host, at most 2,048 characters, without a credential.
    public static func linkProblem(_ target: String) -> FieldProblem? {
        let text = target.trimmingCharacters(in: .whitespacesAndNewlines)
        if text.isEmpty { return .empty }
        let count = text.unicodeScalars.count
        if count > maxLinkTarget { return .tooLong(count: count, limit: maxLinkTarget) }
        guard let url = URLComponents(string: text), let scheme = url.scheme?.lowercased(),
            scheme == "http" || scheme == "https", url.host?.isEmpty == false, url.user == nil, url.password == nil
        else { return .invalidCharacter }
        return nil
    }

    /// Why the core would refuse a label or a contact's name.
    public static func lineProblem(_ text: String, limit: Int, required: Bool) -> FieldProblem? {
        if required, text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { return .empty }
        let count = text.unicodeScalars.count
        if count > limit { return .tooLong(count: count, limit: limit) }
        if text.unicodeScalars.contains(where: { CharacterSet.controlCharacters.contains($0) }) {
            return .invalidCharacter
        }
        return nil
    }

    /// Adds a web link to the task, last or at position. An empty label
    /// shows the address.
    @discardableResult
    public func addLink(to task: String, target: String, label: String = "", at position: Int? = nil) -> ReferenceResult
    {
        let target = target.trimmingCharacters(in: .whitespacesAndNewlines)
        if let problem = Self.linkProblem(target) { return .invalid(problem) }
        if let problem = Self.lineProblem(label, limit: Self.maxLinkLabel, required: false) {
            return .invalid(problem)
        }
        return queueLink(LinkDraft(kind: .externalURL, target: target, label: label), to: task, at: position)
    }

    /// Links another task in the workspace. The core checks that the
    /// target exists and stores its ID without opening the task.
    @discardableResult
    public func addTaskLink(to task: String, target: String, label: String = "") -> ReferenceResult {
        guard target != task, UUID(uuidString: target) != nil else { return .unavailable }
        if let problem = Self.lineProblem(label, limit: Self.maxLinkLabel, required: false) {
            return .invalid(problem)
        }
        return queueLink(LinkDraft(kind: .taskReference, target: target, label: label), to: task, at: nil)
    }

    /// Adds back a link the user removed, under a new ID, at position.
    @discardableResult
    public func restoreLink(_ link: IPC.TaskLink, to task: String, at position: Int?) -> ReferenceResult {
        queueLink(
            LinkDraft(
                kind: link.kind, target: link.target, label: link.label ?? "", sourceOriginID: link.sourceOriginID),
            to: task, at: position)
    }

    /// What a new link holds before the core gives it its times.
    private struct LinkDraft {
        var kind: IPC.LinkKind
        var target: String
        var label: String
        var sourceOriginID: String?
    }

    private func queueLink(_ draft: LinkDraft, to task: String, at position: Int?) -> ReferenceResult {
        guard let read = references(of: task) else { return .unavailable }
        if read.links.contains(where: { $0.kind == draft.kind && $0.target == draft.target }) { return .unchanged }
        let key = Self.newKey()
        let id = Self.newKey()
        var params = IPC.AddTaskLinkParams(
            workspaceID: "", idempotencyKey: key, taskID: task, id: id, kind: draft.kind, target: draft.target,
            label: draft.label.isEmpty ? nil : draft.label, position: position.map { min($0, read.links.count) })
        params.sourceOriginID = draft.sourceOriginID
        enqueue(PendingMutation(id: key, kind: .reference(.addLink(params)), queuedAt: now()))
        return .queued(id: id)
    }

    /// Changes a link's label; an empty one removes it, so the address
    /// shows.
    @discardableResult
    public func setLabel(_ label: String, ofLink link: String, of task: String) -> ReferenceResult {
        guard let current = references(of: task)?.links.first(where: { $0.id == link }) else { return .unavailable }
        if let problem = Self.lineProblem(label, limit: Self.maxLinkLabel, required: false) {
            return .invalid(problem)
        }
        guard label != (current.label ?? "") else { return .unchanged }
        let key = Self.newKey()
        let params = IPC.UpdateTaskLinkParams(
            workspaceID: "", idempotencyKey: key, taskID: task, id: link, label: label.isEmpty ? .null : .set(label))
        enqueue(PendingMutation(id: key, kind: .reference(.updateLink(params)), queuedAt: now()))
        return .queued(id: link)
    }

    @discardableResult
    public func removeLink(_ link: String, of task: String) -> ReferenceResult {
        guard references(of: task)?.links.contains(where: { $0.id == link }) == true else { return .unavailable }
        let key = Self.newKey()
        let params = IPC.RemoveTaskRelationParams(workspaceID: "", idempotencyKey: key, taskID: task, id: link)
        enqueue(PendingMutation(id: key, kind: .reference(.removeLink(params)), queuedAt: now()))
        return .queued(id: link)
    }

    /// Relates the person named to the task in role: the workspace's
    /// contact of that name, compared without case, or a new contact the
    /// app creates first.
    @discardableResult
    public func addContact(named name: String, role: IPC.ContactRole, to task: String) -> ReferenceResult {
        let name = name.trimmingCharacters(in: .whitespacesAndNewlines)
        if let problem = Self.lineProblem(name, limit: Self.maxContactName, required: true) { return .invalid(problem) }
        guard references(of: task) != nil else { return .unavailable }
        let folded = name.lowercased()
        if let known = contactNames.first(where: { $0.value.lowercased() == folded })?.key {
            return addContact(known, role: role, to: task)
        }
        let key = Self.newKey()
        let contact = Self.newKey()
        let params = IPC.CreateContactParams(workspaceID: "", idempotencyKey: key, id: contact, displayName: name)
        enqueue(PendingMutation(id: key, kind: .reference(.createContact(params, forTask: task)), queuedAt: now()))
        return addContact(contact, role: role, to: task)
    }

    /// Relates a contact of the workspace to the task in role, last or at
    /// position.
    @discardableResult
    public func addContact(
        _ contact: String, role: IPC.ContactRole, to task: String, at position: Int? = nil
    ) -> ReferenceResult {
        guard let read = references(of: task) else { return .unavailable }
        if read.contacts.contains(where: { $0.contactID == contact && $0.role == role }) { return .unchanged }
        let key = Self.newKey()
        let id = Self.newKey()
        let params = IPC.AddTaskContactParams(
            workspaceID: "", idempotencyKey: key, taskID: task, id: id, contactID: contact, role: role,
            position: position.map { min($0, read.contacts.count) })
        enqueue(PendingMutation(id: key, kind: .reference(.addContact(params)), queuedAt: now()))
        return .queued(id: id)
    }

    @discardableResult
    public func removeContact(_ relation: String, of task: String) -> ReferenceResult {
        guard references(of: task)?.contacts.contains(where: { $0.id == relation }) == true else {
            return .unavailable
        }
        let key = Self.newKey()
        let params = IPC.RemoveTaskRelationParams(workspaceID: "", idempotencyKey: key, taskID: task, id: relation)
        enqueue(PendingMutation(id: key, kind: .reference(.removeContact(params)), queuedAt: now()))
        return .queued(id: relation)
    }

    /// Gives a contact of the task another role: the relation is removed
    /// and the contact related again in the new role, in the same place.
    /// The result names the new relation.
    @discardableResult
    public func setRole(_ role: IPC.ContactRole, ofContact relation: String, of task: String) -> ReferenceResult {
        guard let read = references(of: task), let index = read.contacts.firstIndex(where: { $0.id == relation })
        else { return .unavailable }
        let contact = read.contacts[index]
        guard contact.role != role else { return .unchanged }
        guard !read.contacts.contains(where: { $0.contactID == contact.contactID && $0.role == role }) else {
            return .unchanged
        }
        removeContact(relation, of: task)
        return addContact(contact.contactID, role: role, to: task, at: index)
    }

    /// The names of the workspace's contacts by ID, with those the app is
    /// creating.
    private var contactNames: [String: String] {
        var names = Dictionary(contacts.map { ($0.id, $0.displayName) }, uniquingKeysWith: { first, _ in first })
        for entry in state.outbox {
            if case .reference(.createContact(let params, _)) = entry.kind, let id = params.id {
                names[id] = params.displayName
            }
        }
        return names
    }

    /// The task's links and contacts as last read, with the changes that
    /// wait in the outbox, in the order they were made.
    func withPendingReferences(_ read: TaskReferences, of task: String) -> TaskReferences {
        var shown = read
        let names = contactNames
        for i in shown.contacts.indices {
            if let name = names[shown.contacts[i].contactID] { shown.contacts[i].displayName = name }
        }
        for entry in state.outbox where entry.taskID == task {
            guard case .reference(let mutation) = entry.kind else { continue }
            Self.apply(mutation, to: &shown, at: Timestamp(entry.queuedAt), names: names)
        }
        return shown
    }

    static func apply(
        _ mutation: ReferenceMutation, to read: inout TaskReferences, at time: Timestamp, names: [String: String]
    ) {
        switch mutation {
        case .addLink(let params):
            let link = IPC.TaskLink(
                id: params.id ?? params.idempotencyKey, kind: params.kind, target: params.target, label: params.label,
                sourceOriginID: params.sourceOriginID, targetDeleted: nil, createdAt: time, updatedAt: time)
            read.links.removeAll { $0.id == link.id }
            read.links.insert(link, at: min(params.position ?? read.links.count, read.links.count))
        case .updateLink(let params):
            guard let index = read.links.firstIndex(where: { $0.id == params.id }) else { return }
            switch params.label {
            case .set(let label): read.links[index].label = label
            case .null: read.links[index].label = nil
            case .absent: break
            }
        case .removeLink(let params):
            read.links.removeAll { $0.id == params.id }
        case .addContact(let params):
            let contact = IPC.TaskContact(
                id: params.id ?? params.idempotencyKey, contactID: params.contactID,
                displayName: names[params.contactID] ?? "", role: params.role)
            read.contacts.removeAll { $0.id == contact.id }
            read.contacts.insert(contact, at: min(params.position ?? read.contacts.count, read.contacts.count))
        case .removeContact(let params):
            read.contacts.removeAll { $0.id == params.id }
        case .createContact:
            break
        }
    }

    /// Loads the contacts of the workspace, when the core lists them.
    func loadContacts(_ session: any CoreCalling) async throws {
        guard session.hello.methods.contains(IPC.Method.contactsList.rawValue) else { return }
        let result = try await session.call(
            .contactsList, IPC.ListContactsParams(workspaceID: try workspace(session)),
            as: IPC.ListContactsResult.self, timeout: IPC.defaultTimeout)
        contacts = result.contacts
    }

    func send(_ mutation: ReferenceMutation, _ session: any CoreCalling) async throws -> IPC.MutationResult {
        let timeout = IPC.defaultTimeout
        let method = mutation.method
        switch mutation {
        case .addLink(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .updateLink(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .removeLink(let params), .removeContact(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .addContact(let params):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        case .createContact(let params, _):
            return try await session.call(method, params, as: IPC.MutationResult.self, timeout: timeout)
        }
    }

    /// Shows what the core acknowledged until the task is read again, and
    /// reads it: the result carries the task without its links and
    /// contacts. A new contact joins the workspace's list.
    func applied(
        _ mutation: ReferenceMutation, _ result: IPC.MutationResult, session: any CoreCalling, workspace: String
    ) async throws {
        if case .createContact = mutation {
            if let contact = result.contact { updateContactSummary(contact) }
            return
        }
        let task = mutation.taskID
        if var read = references[task] {
            Self.apply(mutation, to: &read, at: Timestamp(now()), names: contactNames)
            references[task] = read
        }
        try await reload(task, session: session, workspace: workspace)
    }

    func updateContactSummary(_ contact: IPC.Contact) {
        guard !contacts.contains(where: { $0.id == contact.id && $0.revision > contact.revision }) else { return }
        contacts.removeAll { $0.id == contact.id }
        contacts.append(
            IPC.ContactSummary(id: contact.id, revision: contact.revision, displayName: contact.displayName))
        contacts.sort { ($0.displayName.lowercased(), $0.id) < ($1.displayName.lowercased(), $1.id) }
    }

    /// A refused creation of a contact drops the relations queued to it,
    /// which the core would refuse too.
    func refusedReference(_ mutation: ReferenceMutation) {
        guard case .createContact(let params, _) = mutation, let contact = params.id else { return }
        state.outbox.removeAll { entry in
            if case .reference(.addContact(let relation)) = entry.kind { return relation.contactID == contact }
            return false
        }
        persist()
    }
}
