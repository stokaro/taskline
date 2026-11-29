import Foundation

extension IPC {
    /// What a contact method's value is.
    public enum ContactMethodKind: String, Codable, CaseIterable, Sendable {
        case email, phone, url
    }

    /// The part a contact plays in a task.
    public enum ContactRole: String, Codable, CaseIterable, Sendable {
        case assignee, requester, collaborator, external
    }

    /// What a link's target is.
    public enum LinkKind: String, Codable, CaseIterable, Sendable {
        /// An HTTP or HTTPS URL, which the core never fetches.
        case externalURL = "external_url"
        /// A pointer to a source object, with the source origin it came
        /// from.
        case sourceReference = "source_reference"
        /// The ID of another task. It grants no access to that task.
        case taskReference = "task_reference"
    }

    /// One way to reach a contact.
    public struct ContactMethod: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var kind: ContactMethodKind
        public var value: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, kind, value
        }
    }

    /// A contact as contacts.get and results carry it (docs/data-model.md
    /// §6): a small description of a person, not an account. Relating it to
    /// a task sends the person nothing.
    public struct Contact: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var workspaceID: String
        public var revision: Int64
        public var displayName: String
        /// Free text: it names no organization of the workspace and has no
        /// effect on where a task's content may go.
        public var organizationName: String?
        public var note: String?
        /// At most 10.
        public var methods: [ContactMethod]
        public var createdAt: Timestamp
        public var createdBy: String
        public var updatedAt: Timestamp
        public var updatedBy: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id
            case workspaceID = "workspace_id"
            case revision
            case displayName = "display_name"
            case organizationName = "organization_name"
            case note, methods
            case createdAt = "created_at"
            case createdBy = "created_by"
            case updatedAt = "updated_at"
            case updatedBy = "updated_by"
        }
    }

    /// A contact as contacts.list carries it; the rest is a contacts.get
    /// away.
    public struct ContactSummary: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var revision: Int64
        public var displayName: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, revision
            case displayName = "display_name"
        }
    }

    /// The answer of contacts.list: every contact of the workspace by
    /// display name, at most 500.
    public struct ListContactsResult: Codable, Hashable, Sendable {
        public var contacts: [ContactSummary]

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case contacts
        }
    }

    /// A contact of a task as tasks.get carries it.
    public struct TaskContact: Codable, Hashable, Sendable, Identifiable {
        /// The relation's ID, which tasks.remove_contact takes.
        public var id: String
        public var contactID: String
        /// The contact's display name as it is now.
        public var displayName: String
        public var role: ContactRole

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id
            case contactID = "contact_id"
            case displayName = "display_name"
            case role
        }
    }

    /// A link of a task as tasks.get carries it.
    public struct TaskLink: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var kind: LinkKind
        public var target: String
        /// Shown instead of the target when present.
        public var label: String?
        /// Set exactly for a source reference.
        public var sourceOriginID: String?
        /// True on a task reference whose target task is deleted, in
        /// Recently Deleted or purged; the reference then reads as a
        /// deleted task. Absent otherwise.
        public var targetDeleted: Bool?
        public var createdAt: Timestamp
        public var updatedAt: Timestamp

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, kind, target, label
            case sourceOriginID = "source_origin_id"
            case targetDeleted = "target_deleted"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
        }
    }
}
