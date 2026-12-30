import Foundation

extension IPC {
    public struct SourceConnection: Codable, Hashable, Sendable {
        public var id: String
        public var revision: Int64
        public var organizationID: String?
        public var provider: String
        public var account: String
        public var resources: [String]
        public var accessProfileID: String
        public var createdAt: Timestamp

        enum CodingKeys: String, CodingKey, CaseIterable {
            case id, revision, provider, account, resources
            case organizationID = "organization_id"
            case accessProfileID = "access_profile_id"
            case createdAt = "created_at"
        }
    }

    public struct Proposal: Codable, Hashable, Sendable {
        public var id: String
        public var revision: Int64
        public var kind: String
        public var state: String
        public var supersededReason: String?
        public var taskID: String?
        public var evidenceID: String
        public var createdAt: Timestamp
        public var updatedAt: Timestamp
        public var decidedAt: Timestamp?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case id, revision, kind, state
            case supersededReason = "superseded_reason"
            case taskID = "task_id"
            case evidenceID = "evidence_id"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
            case decidedAt = "decided_at"
        }
    }

    public struct Schedule: Codable, Hashable, Sendable {
        public var kind: String
        public var everySeconds: Int64?
        public var adaptiveMinSeconds: Int64?
        public var adaptiveMaxSeconds: Int64?
        public var cron: String?
        public var zone: String?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case kind
            case everySeconds = "every_seconds"
            case adaptiveMinSeconds = "adaptive_min_seconds"
            case adaptiveMaxSeconds = "adaptive_max_seconds"
            case cron, zone
        }
    }

    public struct SourceSchedule: Codable, Hashable, Sendable {
        public var connectionID: String
        public var resource: String
        public var revision: Int64
        public var schedule: Schedule
        public var capability: String
        public var jitterSeconds: Int64?
        public var enabled: Bool
        public var nextAt: Timestamp?
        public var reason: String
        public var refreshPending: Bool?
        public var pendingSlot: String?
        public var attempts: Int?
        public var failures: Int?
        public var runID: String?
        public var leaseUntil: Timestamp?
        public var lastSlot: String?
        public var lastAttemptAt: Timestamp?
        public var lastCompleteAt: Timestamp?
        public var createdAt: Timestamp
        public var updatedAt: Timestamp
        public var progress: SourceProgress?
        public var adaptiveIntervalSeconds: Int64?
        public var adaptiveReason: String?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case connectionID = "connection_id"
            case resource, revision, schedule, capability
            case jitterSeconds = "jitter_seconds"
            case enabled
            case nextAt = "next_at"
            case reason
            case refreshPending = "refresh_pending"
            case pendingSlot = "pending_slot"
            case attempts, failures
            case runID = "run_id"
            case leaseUntil = "lease_until"
            case lastSlot = "last_slot"
            case lastAttemptAt = "last_attempt_at"
            case lastCompleteAt = "last_complete_at"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
            case progress
            case adaptiveIntervalSeconds = "adaptive_interval_seconds"
            case adaptiveReason = "adaptive_reason"
        }
    }

    public struct SourceProgress: Codable, Hashable, Sendable {
        public var interpretedAt: Timestamp?
        public var reconciledAt: Timestamp?
        public var oldestDirty: Timestamp?
        public var pendingInterpretation: Int?
        public var pendingReconciliation: Int?
        public var blocked: Int?
        public var deferred: Int?
        public var interpreted: Int?
        public var reconciled: Int?
        public var superseded: Int?

        public var needsProcessing: Bool {
            (pendingInterpretation ?? 0) > 0 || (pendingReconciliation ?? 0) > 0
        }
        public let readThrough: Timestamp?
        public let attemptedFrom: Timestamp?
        public let attemptedUntil: Timestamp
        public let inFlight: Bool
        public let pages: Int
        public let omitted: Int?
        public let truncated: Bool?

        enum CodingKeys: String, CodingKey {
            case interpretedAt = "interpreted_at"
            case reconciledAt = "reconciled_at"
            case oldestDirty = "oldest_dirty"
            case pendingInterpretation = "pending_interpretation"
            case pendingReconciliation = "pending_reconciliation"
            case blocked, deferred, interpreted, reconciled, superseded
            case readThrough = "read_through"
            case attemptedFrom = "attempted_from"
            case attemptedUntil = "attempted_until"
            case inFlight = "in_flight"
            case pages, omitted, truncated
        }
    }

    public struct AttemptBreakdown: Decodable, Sendable {
        public let measured: Int64
        public let measuredTokens: Int64
        public let estimated: Int64
        public let estimatedTokens: Int64
        public let unavailable: Int64
        public let unavailableCharged: Int64
        public let open: Int64
        public let reservedTokens: Int64

        enum CodingKeys: String, CodingKey, CaseIterable {
            case measured, estimated, unavailable, open
            case measuredTokens = "measured_tokens"
            case estimatedTokens = "estimated_tokens"
            case unavailableCharged = "unavailable_charged"
            case reservedTokens = "reserved_tokens"
        }
    }

    public struct ReviewMetrics: Decodable, Sendable {
        public let pending: Int64
        public let accepted: Int64
        public let dismissed: Int64
        public let associations: Int64
        public let separations: Int64
        public let changesSeen: Int64
        public let deferred: Int64
        public let suppressed: Int64
        public let reminderOccurrences: Int64
        public let reviewCommands: Int64
        public let acquisitionAttempts: Int64
        public let acquisitionCharged: Int64
        public let lastAnalysisAt: Timestamp?
        public let taskEdits: Int64?
        public let merges: Int64?
        public let splits: Int64?
        public let snoozes: Int64?
        public let preferenceChanges: Int64?
        public let materialChanges: Int64?
        public let acceptedDigests: Int64?
        public let reanalysisRuns: Int64?
        public let analysisAttempts: Int64
        public let analysisCharged: Int64
        public let unmeasuredAttempts: Int64
        public let openReservations: Int64
        public let acquisitionUsage: AttemptBreakdown?
        public let analysisUsage: AttemptBreakdown?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case pending
            case accepted
            case dismissed
            case associations
            case separations
            case changesSeen = "changes_seen"
            case deferred
            case suppressed
            case reminderOccurrences = "reminder_occurrences"
            case reviewCommands = "review_commands"
            case acquisitionAttempts = "acquisition_attempts"
            case acquisitionCharged = "acquisition_charged"
            case lastAnalysisAt = "last_analysis_at"
            case taskEdits = "task_edits"
            case merges = "merges"
            case splits = "splits"
            case snoozes = "snoozes"
            case preferenceChanges = "preference_changes"
            case materialChanges = "material_changes"
            case acceptedDigests = "accepted_digests"
            case reanalysisRuns = "reanalysis_runs"
            case analysisAttempts = "analysis_attempts"
            case analysisCharged = "analysis_charged"
            case unmeasuredAttempts = "unmeasured_attempts"
            case openReservations = "open_reservations"
            case acquisitionUsage = "acquisition_usage"
            case analysisUsage = "analysis_usage"
        }
    }

    public struct SourceOverview: Decodable, Sendable {
        public let metrics: ReviewMetrics?
        public let connections: [SourceConnection]?
        public let schedules: [SourceSchedule]
    }

    public struct SourceRun: Decodable, Sendable {
        public let state: String
        public let coverage: String?
        public let failure: String?
        public let retryAt: Timestamp?

        enum CodingKeys: String, CodingKey {
            case state, coverage, failure
            case retryAt = "retry_at"
        }
    }

    struct SourceRunsParams: Encodable {
        let workspaceID: String
        let connectionID: String
        let resource: String
        let limit: Int

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case connectionID = "connection_id"
            case resource, limit
        }
    }

    struct SourceRunsResult: Decodable {
        let runs: [SourceRun]
    }
}
