import Foundation

extension IPC {
    /// The kind of entity a context card shows.
    public enum ContextKind: String, Codable, CaseIterable, Sendable {
        case task, group
    }

    /// How the principal reached the core when it ran a command that a card
    /// lists; the core's own jobs are not activity.
    public enum ClientKind: String, Codable, CaseIterable, Sendable {
        case local
        case mcpClient = "mcp_client"
        /// A command that arrived through a notification channel.
        case channel
    }

    /// Saves the resume note of a task or a group at the revision the client
    /// last saw. Exactly one of taskID and groupID names the target. The
    /// note is always sent: the empty string clears it, and the core refuses
    /// a request without one.
    public struct ParkContextParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String?
        public var groupID: String?
        public var expectedRevision: Int64
        public var resumeNote: String

        public init(
            workspaceID: String, idempotencyKey: String, taskID: String? = nil, groupID: String? = nil,
            expectedRevision: Int64, resumeNote: String
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.taskID = taskID
            self.groupID = groupID
            self.expectedRevision = expectedRevision
            self.resumeNote = resumeNote
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case groupID = "group_id"
            case expectedRevision = "expected_revision"
            case resumeNote = "resume_note"
        }
    }

    /// Makes a task or a group the principal's current context. Exactly one
    /// of taskID and groupID names the target.
    public struct ResumeContextParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String?
        public var groupID: String?

        public init(workspaceID: String, idempotencyKey: String, taskID: String? = nil, groupID: String? = nil) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.taskID = taskID
            self.groupID = groupID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case groupID = "group_id"
        }
    }

    /// Asks for the card of a task or a group, or of the current context
    /// when it names neither.
    public struct GetContextParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var taskID: String?
        public var groupID: String?

        public init(workspaceID: String, taskID: String? = nil, groupID: String? = nil) {
            self.workspaceID = workspaceID
            self.taskID = taskID
            self.groupID = groupID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case taskID = "task_id"
            case groupID = "group_id"
        }
    }

    /// The card; absent when the params name no target and there is no
    /// current context.
    public struct GetContextResult: Codable, Hashable, Sendable {
        public var card: ContextCard?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case card
        }
    }

    public struct ContextGap: Codable, Hashable, Sendable {
        public var provider: String?
        public var resource: String?
        public var reason: String
        public var checkedAt: Timestamp?
        public enum CodingKeys: String, CodingKey, CaseIterable {
            case provider, resource, reason
            case checkedAt = "checked_at"
        }
    }

    public struct ContextSnapshot: Codable, Hashable, Sendable {
        public var gaps: [ContextGap]?
        public var version: Int
        public var knowledge: [ContextItemView]
        public var uncertain: [ContextItemView]
        public var actions: [ContextObligation]
        public var waiting: [ContextObligation]
        public var conflicts: [ContextConflict]?
        public var moreItems: Bool
        public var moreTasks: Bool
        public var moreConflicts: Bool?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case version, knowledge, uncertain, actions, waiting, conflicts, gaps
            case moreItems = "more_items"
            case moreTasks = "more_tasks"
            case moreConflicts = "more_conflicts"
        }
    }

    public struct ContextConflict: Codable, Hashable, Sendable, Identifiable {
        public var taskID: String
        public var taskRevision: Int64
        public var title: String
        public var field: String
        public var accepted: ContextEvidenceRef
        public var observed: ContextEvidenceRef
        public var verifiedAt: Timestamp
        public var sourceURL: String?
        public var taskDueDate: String?
        public var taskDueAt: Timestamp?
        public var sourceDueDate: String?
        public var sourceDueAt: Timestamp?
        public var taskAssignees: [String]?
        public var moreAssignees: Bool?
        public var sourceAssignee: String?
        public var id: String { taskID + "/" + observed.evidenceID + "/" + field }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case taskID = "task_id"
            case taskRevision = "task_revision"
            case title, field, accepted, observed
            case verifiedAt = "verified_at"
            case sourceURL = "source_url"
            case taskDueDate = "task_due_date"
            case taskDueAt = "task_due_at"
            case sourceDueDate = "source_due_date"
            case sourceDueAt = "source_due_at"
            case taskAssignees = "task_assignees"
            case moreAssignees = "more_assignees"
            case sourceAssignee = "source_assignee"
        }
    }

    public struct ContextObligation: Codable, Hashable, Sendable, Identifiable {
        public var taskID: String
        public var revision: Int64
        public var title: String
        public var status: TaskStatus
        public var reviewAt: Timestamp?
        public var id: String { taskID }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case taskID = "task_id"
            case revision, title, status
            case reviewAt = "review_at"
        }
    }

    /// What the context card of a task or a group shows.
    public struct ContextCard: Codable, Hashable, Sendable, Identifiable {
        public var kind: ContextKind
        public var id: String
        /// The title of a task.
        public var title: String?
        /// The name of a group.
        public var name: String?
        /// The status of a task.
        public var status: TaskStatus?
        /// The group of a task; absent for Inbox.
        public var groupID: String?
        /// The root group of a subgroup.
        public var parentID: String?
        /// The revision context.park expects.
        public var revision: Int64
        public var resumeNote: String?
        public var resumeUpdatedAt: Timestamp?
        public var archivedAt: Timestamp?
        public var deletedAt: Timestamp?
        public var current: Bool
        public var resumedAt: Timestamp?
        /// Up to 5 tasks in the order of Next.
        public var nextTasks: [TaskSummary]
        /// Up to 10 of the latest commands, the latest first.
        public var recent: [ContextActivity]
        /// The first 3 links of a task by their sort order; absent when the
        /// task has none, and for a group. tasks.get returns them all.
        public var links: [TaskLink]?
        /// The people of a task, every contact related to it, in their
        /// order; absent when the task has none, and for a group.
        public var contacts: [TaskContact]?
        public var snapshot: ContextSnapshot?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, id, title, name, status
            case groupID = "group_id"
            case parentID = "parent_id"
            case revision
            case resumeNote = "resume_note"
            case resumeUpdatedAt = "resume_updated_at"
            case archivedAt = "archived_at"
            case deletedAt = "deleted_at"
            case current
            case resumedAt = "resumed_at"
            case nextTasks = "next_tasks"
            case recent, links, contacts, snapshot
        }
    }

    /// Asks for the tasks and the groups the principal resumed last
    /// (context.recent).
    public struct RecentContextsParams: Codable, Hashable, Sendable {
        public var workspaceID: String

        public init(workspaceID: String) {
            self.workspaceID = workspaceID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
        }
    }

    /// Up to 5 tasks and groups the principal resumed, the latest resume
    /// first, each once; a deleted one is left out.
    public struct RecentContextsResult: Codable, Hashable, Sendable {
        public var contexts: [RecentContext]

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case contexts
        }
    }

    /// A task or a group the principal resumed, named as a card names it.
    public struct RecentContext: Codable, Hashable, Sendable, Identifiable {
        public var kind: ContextKind
        public var id: String
        /// The title of a task.
        public var title: String?
        /// The name of a group.
        public var name: String?
        /// The status of a task.
        public var status: TaskStatus?
        public var archivedAt: Timestamp?
        /// When the principal last resumed it.
        public var resumedAt: Timestamp
        /// True while it is still the current context.
        public var current: Bool

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, id, title, name, status
            case archivedAt = "archived_at"
            case resumedAt = "resumed_at"
            case current
        }
    }

    /// One command in the recent activity of a card.
    public struct ContextActivity: Codable, Hashable, Sendable {
        public var at: Timestamp
        public var command: String
        public var clientKind: ClientKind
        /// Absent when a local program gave no name.
        public var clientName: String?
        /// The command's own entity at the revision it left.
        public var target: Affected

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case at, command
            case clientKind = "client_kind"
            case clientName = "client_name"
            case target
        }
    }
}
