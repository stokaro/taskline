import Foundation

extension IPC {
    /// A command's effect. After an already_applied outcome, refetch names what to read.
    public struct MutationResult: Codable, Hashable, Sendable {
        public var outcome: Outcome
        public var replayed: Bool?
        public var command: String
        public var commitSeq: Int64
        /// At most 5000 entities, the command's own first.
        public var affected: [Affected]
        /// True when affected names fewer entities than the command changed,
        /// as after deleting a large group; the change feed has them all.
        /// Absent when the list is whole, and from an older helper.
        public var affectedTruncated: Bool?
        /// The command's entity by kind, absent on an already_applied outcome.
        /// A command on a task's contacts or links returns the task.
        public var task: Task?
        public var group: Group?
        public var organization: Organization?
        public var contact: Contact?
        public var channel: Channel?
        public var proposal: Proposal?
        public var flow: FlowSelection?
        public var contextItem: ContextItem?
        public var contextSeen: ContextSeen?
        public var attention: AttentionRule?
        public var assistance: AssistancePolicy?
        public var review: ReviewCondition?
        public var sourceSchedule: SourceSchedule?
        public var sourceConnection: SourceConnection?
        public var refetch: [Ref]?
        /// What made a notification action stale, with outcome stale_action.
        public var staleState: StaleState?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case outcome, replayed, command
            case commitSeq = "commit_seq"
            case affected
            case affectedTruncated = "affected_truncated"
            case task, group, organization, contact, channel, proposal, flow, review, refetch
            case contextItem = "context_item"
            case contextSeen = "context_seen"
            case attention
            case assistance
            case sourceSchedule = "source_schedule"
            case sourceConnection = "source_connection"
            case staleState = "stale_state"
        }
    }
}
