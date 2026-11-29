import Foundation

extension IPC {
    /// The feature in hello's features of a core whose changes.list
    /// continues inside a commit larger than a page. An older core refuses
    /// after_index as an unknown member, so the app sends it only to a
    /// core that lists this feature.
    public static let featureFeedIndex = "feed_index"

    /// What a change record reports. Like ErrorCode it takes any value, so
    /// that an operation a newer core adds decodes instead of failing the
    /// whole page, which would stall the feed on every poll.
    public struct ChangeOp: RawRepresentable, Codable, Hashable, Sendable {
        public var rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        /// A commit changed the entity and its revision.
        public static let changed = Self(rawValue: "changed")
        /// A commit changed what the entity shows at the same revision.
        public static let derived = Self(rawValue: "derived")

        /// The operations this app knows.
        public static let known: [Self] = [.changed, .derived]
    }

    /// Asks for the commits of a workspace after a position.
    public struct ListChangesParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var epoch: String?
        public var afterSeq: Int64?
        /// The nextIndex of the last page applied. The app sends it, 0
        /// included, to a core that lists featureFeedIndex, so the core may
        /// split a commit larger than a page.
        public var afterIndex: Int?
        public var limit: Int?

        public init(
            workspaceID: String, epoch: String? = nil, afterSeq: Int64? = nil, afterIndex: Int? = nil, limit: Int? = nil
        ) {
            self.workspaceID = workspaceID
            self.epoch = epoch
            self.afterSeq = afterSeq
            self.afterIndex = afterIndex
            self.limit = limit
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case epoch
            case afterSeq = "after_seq"
            case afterIndex = "after_index"
            case limit
        }
    }

    /// An entity a commit changed and the revision it left.
    public struct Change: Codable, Hashable, Sendable {
        public var seq: Int64
        public var kind: String
        public var id: String
        public var revision: Int64
        public var op: ChangeOp

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case seq, kind, id, revision, op
        }
    }

    /// One page of the change feed. nextSeq is the last commit it holds
    /// entirely; nextIndex counts the records of the commit after it that
    /// the client has read, when the page ends inside that commit. It is
    /// absent otherwise, and from an older helper.
    public struct ListChangesResult: Codable, Hashable, Sendable {
        public var epoch: String
        public var changes: [Change]
        public var nextSeq: Int64
        public var nextIndex: Int?
        public var more: Bool
        public var reset: Bool

        public init(
            epoch: String, changes: [Change], nextSeq: Int64, nextIndex: Int? = nil, more: Bool, reset: Bool
        ) {
            self.epoch = epoch
            self.changes = changes
            self.nextSeq = nextSeq
            self.nextIndex = nextIndex
            self.more = more
            self.reset = reset
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case epoch, changes
            case nextSeq = "next_seq"
            case nextIndex = "next_index"
            case more, reset
        }
    }
}
