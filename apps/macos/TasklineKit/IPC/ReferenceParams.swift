import Foundation

// The commands that change a task's links and contacts, and the contacts of
// the workspace they name (docs/api-and-mcp.md, "tasks.add_link"). The app
// sends them without expected_revision: each link and relation has its own
// ID, so a change of one never replaces another.
extension IPC {
    public struct AddTaskLinkParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String
        public var expectedRevision: Int64?
        /// Chosen by the app, so the Undo can remove the link.
        public var id: String?
        public var kind: LinkKind
        public var target: String
        public var label: String?
        public var sourceOriginID: String?
        /// The index among the task's links; absent puts the link last.
        public var position: Int?

        public init(
            workspaceID: String, idempotencyKey: String, taskID: String, id: String?, kind: LinkKind, target: String,
            label: String? = nil, position: Int? = nil
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.taskID = taskID
            self.id = id
            self.kind = kind
            self.target = target
            self.label = label
            self.position = position
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case expectedRevision = "expected_revision"
            case id, kind, target, label
            case sourceOriginID = "source_origin_id"
            case position
        }
    }

    /// Changes a link's label, which null removes, or moves it.
    public struct UpdateTaskLinkParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String
        public var expectedRevision: Int64?
        public var id: String
        public var label: Patch<String> = .absent
        public var position: Int?

        public init(
            workspaceID: String, idempotencyKey: String, taskID: String, id: String, label: Patch<String> = .absent
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.taskID = taskID
            self.id = id
            self.label = label
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case expectedRevision = "expected_revision"
            case id, label, position
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            taskID = try container.decode(String.self, forKey: .taskID)
            expectedRevision = try container.decodeIfPresent(Int64.self, forKey: .expectedRevision)
            id = try container.decode(String.self, forKey: .id)
            label = try container.decodePatch(forKey: .label)
            position = try container.decodeIfPresent(Int.self, forKey: .position)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encode(taskID, forKey: .taskID)
            try container.encodeIfPresent(expectedRevision, forKey: .expectedRevision)
            try container.encode(id, forKey: .id)
            try container.encodePatch(label, forKey: .label)
            try container.encodeIfPresent(position, forKey: .position)
        }
    }

    /// Relates a contact of the workspace to a task in a role.
    public struct AddTaskContactParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String
        public var expectedRevision: Int64?
        /// The relation's ID, chosen by the app, so the Undo can remove it.
        public var id: String?
        public var contactID: String
        public var role: ContactRole
        public var position: Int?

        public init(
            workspaceID: String, idempotencyKey: String, taskID: String, id: String?, contactID: String,
            role: ContactRole, position: Int? = nil
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.taskID = taskID
            self.id = id
            self.contactID = contactID
            self.role = role
            self.position = position
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case expectedRevision = "expected_revision"
            case id
            case contactID = "contact_id"
            case role, position
        }
    }

    /// Removes a link, by tasks.remove_link, or a contact relation, by
    /// tasks.remove_contact.
    public struct RemoveTaskRelationParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String
        public var expectedRevision: Int64?
        public var id: String

        public init(workspaceID: String, idempotencyKey: String, taskID: String, id: String) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.taskID = taskID
            self.id = id
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case expectedRevision = "expected_revision"
            case id
        }
    }

    /// One way to reach a contact, as contacts.create takes it.
    public struct ContactMethodSpec: Codable, Hashable, Sendable {
        public var id: String?
        public var kind: ContactMethodKind
        public var value: String

        public init(id: String? = nil, kind: ContactMethodKind, value: String) {
            self.id = id
            self.kind = kind
            self.value = value
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, kind, value
        }
    }

    /// Creates a contact. The app creates one by its name when the user
    /// relates a person the workspace has no contact for.
    public struct CreateContactParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        /// Chosen by the app, so the relation queued after it can name it.
        public var id: String?
        public var displayName: String
        public var organizationName: String?
        public var note: String?
        public var methods: [ContactMethodSpec]?

        public init(workspaceID: String, idempotencyKey: String, id: String?, displayName: String) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.displayName = displayName
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case displayName = "display_name"
            case organizationName = "organization_name"
            case note, methods
        }
    }

    public struct ListContactsParams: Codable, Hashable, Sendable {
        public var workspaceID: String

        public init(workspaceID: String) { self.workspaceID = workspaceID }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
        }
    }

    struct GetContactParams: Encodable, Sendable {
        var workspaceID: String
        var id: String

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case id
        }
    }

    struct UpdateContactParams: Encodable, Hashable, Sendable {
        var workspaceID: String
        var idempotencyKey: String
        var id: String
        var expectedRevision: Int64
        var displayName: Patch<String>
        var organizationName: Patch<String>
        var note: Patch<String>
        var methods: Patch<[ContactMethodSpec]>

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case displayName = "display_name"
            case organizationName = "organization_name"
            case note, methods
        }

        func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encode(id, forKey: .id)
            try container.encode(expectedRevision, forKey: .expectedRevision)
            try container.encodePatch(displayName, forKey: .displayName)
            try container.encodePatch(organizationName, forKey: .organizationName)
            try container.encodePatch(note, forKey: .note)
            try container.encodePatch(methods, forKey: .methods)
        }
    }
}
