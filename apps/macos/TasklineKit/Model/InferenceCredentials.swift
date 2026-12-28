import Foundation

/// Providers that can be configured for Taskline's own inference calls.
public enum InferenceProvider: String, Codable, CaseIterable, Sendable {
    case anthropic, openai
}

/// Status metadata returned by the helper. Secret values and storage
/// references stay in the helper.
public struct InferenceCredential: Decodable, Identifiable, Sendable {
    public var id: String
    public var revision: Int64
    public var name: String
    public var provider: String
    public var organizationID: String?
    public var state: String
    public var pausedUntil: Timestamp?
    public var health: Health
    public var budget: Budget

    public struct Health: Decodable, Sendable {
        public var state: String
        public var usable: Bool
        public var nextRetryAt: Timestamp?
        public var lastSuccessAt: Timestamp?
        public var lastFailure: String?
        public var failureCount: Int?

        enum CodingKeys: String, CodingKey {
            case state, usable
            case nextRetryAt = "next_retry_at"
            case lastSuccessAt = "last_success_at"
            case lastFailure = "last_failure"
            case failureCount = "failure_count"
        }
    }

    public struct Budget: Decodable, Sendable {
        public var windowSeconds: Int64
        public var windowTokens: Int64
        public var maxInFlight: Int
        public var spent: Int64
        public var reserved: Int64
        public var startedAt: Timestamp?
        public var inFlight: Int?

        public enum Deferral: Equatable, Sendable {
            case busy
            case tokens(reset: Date?)
        }

        // A read may return the last stored window. As in the core, expired
        // charges roll off while open reservations carry across the boundary.
        public func currentSpent(at now: Date) -> Int64 {
            guard let start = startedAt?.date, windowSeconds > 0 else { return spent }
            return now.timeIntervalSince(start) >= Double(windowSeconds) ? 0 : spent
        }

        public func deferral(at now: Date) -> Deferral? {
            if maxInFlight > 0, let inFlight, inFlight >= maxInFlight { return .busy }
            guard windowTokens > 0, max(0, reserved) >= windowTokens - max(0, currentSpent(at: now)) else {
                return nil
            }
            guard let start = startedAt?.date, windowSeconds > 0 else { return .tokens(reset: nil) }
            let window = Double(windowSeconds)
            let elapsed = max(0, now.timeIntervalSince(start))
            return .tokens(reset: start.addingTimeInterval((floor(elapsed / window) + 1) * window))
        }

        enum CodingKeys: String, CodingKey {
            case windowSeconds = "window_seconds"
            case windowTokens = "window_tokens"
            case maxInFlight = "max_in_flight"
            case startedAt = "started_at"
            case inFlight = "in_flight"
            case spent, reserved
        }
    }

    enum CodingKeys: String, CodingKey {
        case id, revision, name, provider, state, health, budget
        case organizationID = "organization_id"
        case pausedUntil = "paused_until"
    }
}

public enum InferenceCredentialAction: Sendable {
    case resume, resumeAndRetry, enable, enableAndRetry, disable, retry, delete
    case pause(until: Timestamp)
    case replaceSecret(String)

    var method: IPC.Method {
        switch self {
        case .resume, .resumeAndRetry: .credentialsResume
        case .enable, .enableAndRetry: .credentialsEnable
        case .disable: .credentialsDisable
        case .retry: .credentialsRetry
        case .delete: .credentialsDelete
        case .pause: .credentialsPause
        case .replaceSecret: .credentialsReplaceSecret
        }
    }
}

/// A credential to create. The key is supplied separately to the helper.
public struct InferenceCredentialConfiguration: Equatable, Sendable {
    public var name: String
    public var provider: InferenceProvider
    public var organizationID: String?
    public var models: [String]
    public var endpoint: String

    public init(name: String, provider: InferenceProvider, organizationID: String?, models: [String], endpoint: String)
    {
        self.name = name
        self.provider = provider
        self.organizationID = organizationID
        self.models = models
        self.endpoint = endpoint
    }
}

extension TaskStore {
    /// Reads key health and budget metadata for Settings.
    public func inferenceCredentials() async throws -> [InferenceCredential] {
        let session = try await settingsSession()
        let result = try await session.call(
            .credentialsList, CredentialRead(workspaceID: try workspace(session)),
            as: CredentialList.self, timeout: IPC.defaultTimeout)
        return result.credentials
    }

    /// Sends a new key to the helper's secret store.
    public func addInferenceCredential(
        _ configuration: InferenceCredentialConfiguration, secret: String, key: String
    ) async throws {
        let session = try await settingsSession()
        let params = CredentialAdd(
            workspaceID: try workspace(session), idempotencyKey: key, name: configuration.name,
            provider: configuration.provider, organizationID: configuration.organizationID,
            models: configuration.models, endpoints: [configuration.endpoint], secret: secret)
        _ = try await session.call(.credentialsAdd, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

    public func changeInferenceCredential(
        _ credential: InferenceCredential, action: InferenceCredentialAction, key: String? = nil
    ) async throws {
        let session = try await settingsSession()
        var params = CredentialChange(
            workspaceID: try workspace(session), idempotencyKey: key ?? Self.newKey(), id: credential.id,
            expectedRevision: credential.revision)
        switch action {
        case .enableAndRetry, .resumeAndRetry: params.retry = true
        case .pause(let until): params.until = until
        case .replaceSecret(let key): params.secret = key
        default: break
        }
        _ = try await session.call(action.method, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

    public func setInferenceBudget(
        for credential: InferenceCredential, windowSeconds: Int64, windowTokens: Int64, maxInFlight: Int
    ) async throws {
        let session = try await settingsSession()
        let params = CredentialBudgetSet(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(), id: credential.id,
            expectedRevision: credential.revision, windowSeconds: windowSeconds, windowTokens: windowTokens,
            maxInFlight: maxInFlight)
        _ = try await session.call(
            .credentialsSetBudget, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

}

private struct CredentialRead: Encodable, Sendable {
    var workspaceID: String
    enum CodingKeys: String, CodingKey { case workspaceID = "workspace_id" }
}

private struct CredentialList: Decodable, Sendable {
    var credentials: [InferenceCredential]
}

private struct CredentialAdd: Encodable, Sendable {
    var workspaceID: String
    var idempotencyKey: String
    var name: String
    var provider: InferenceProvider
    var organizationID: String?
    var models: [String]
    var endpoints: [String]
    var secret: String

    enum CodingKeys: String, CodingKey {
        case workspaceID = "workspace_id"
        case idempotencyKey = "idempotency_key"
        case name, provider
        case organizationID = "organization_id"
        case models, endpoints, secret
    }
}

private struct CredentialChange: Encodable, Sendable {
    var workspaceID: String
    var idempotencyKey: String
    var id: String
    var expectedRevision: Int64
    var retry: Bool?
    var until: Timestamp?
    var secret: String?

    enum CodingKeys: String, CodingKey {
        case workspaceID = "workspace_id"
        case idempotencyKey = "idempotency_key"
        case id, retry, until, secret
        case expectedRevision = "expected_revision"
    }
}

private struct CredentialBudgetSet: Encodable, Sendable {
    var workspaceID: String
    var idempotencyKey: String
    var id: String
    var expectedRevision: Int64
    var windowSeconds: Int64
    var windowTokens: Int64
    var maxInFlight: Int

    enum CodingKeys: String, CodingKey {
        case workspaceID = "workspace_id"
        case idempotencyKey = "idempotency_key"
        case id
        case expectedRevision = "expected_revision"
        case windowSeconds = "window_seconds"
        case windowTokens = "window_tokens"
        case maxInFlight = "max_in_flight"
    }
}
