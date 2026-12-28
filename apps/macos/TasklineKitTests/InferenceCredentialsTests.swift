import Foundation
import Testing

@testable import TasklineKit

@Suite("Inference key metadata")
struct InferenceCredentialsTests {
    @Test func keyStatusDecodesWithoutASecretAndAllowsFutureProviders() throws {
        let sample = """
            {
              "id": "edab0c78-2dd1-4407-88dd-fa4b6c3e5a51",
              "revision": 3,
              "name": "Example key",
              "provider": "future_vendor",
              "state": "enabled",
              "organization_id": "73b57cee-5bdd-4828-a099-a607c88524da",
              "health": {
                "state": "backoff", "usable": false, "next_retry_at": "2026-12-01T09:00:00Z",
                "last_success_at": "2026-11-30T06:00:00Z", "last_failure": "rate_limit", "failure_count": 3
              },
              "budget": {"window_seconds": 3600, "window_tokens": 3000, "max_in_flight": 2, "spent": 17, "reserved": 0}
            }
            """
        let key = try JSONDecoder().decode(InferenceCredential.self, from: Data(sample.utf8))
        #expect(key.revision == 3)
        #expect(key.provider == "future_vendor")
        #expect(key.organizationID != nil)
        #expect(key.health.usable == false)
        #expect(key.health.nextRetryAt?.text == "2026-12-01T09:00:00Z")
        #expect(key.health.lastSuccessAt?.text == "2026-11-30T06:00:00Z")
        #expect(key.health.lastFailure == "rate_limit")
        #expect(key.health.failureCount == 3)
        #expect(key.budget.windowTokens == 3000)
        #expect(key.budget.maxInFlight == 2)
    }
}

@Suite("Model usage")
struct ModelUsageTests {
    @Test func olderHelpersAndUnusedPurposesMayOmitDetails() throws {
        let totals = """
            "pending":0,"accepted":1,"dismissed":0,"associations":0,"separations":0,"changes_seen":0,
            "deferred":0,"suppressed":0,"reminder_occurrences":0,"review_commands":1,
            "acquisition_attempts":0,"acquisition_charged":0,"analysis_attempts":4,"analysis_charged":95,
            "unmeasured_attempts":2,"open_reservations":1
            """
        let previous = try JSONDecoder().decode(IPC.ReviewMetrics.self, from: Data("{\(totals)}".utf8))
        #expect(previous.analysisCharged == 95)
        #expect(previous.analysisUsage == nil)
        #expect(previous.acquisitionUsage == nil)

        let sample = """
            {"schedules":[],"metrics":{\(totals),"analysis_usage":{
              "measured":1,"measured_tokens":23,"estimated":1,"estimated_tokens":29,
              "unavailable":1,"unavailable_charged":43,"open":1,"reserved_tokens":103
            }}}
            """
        let overview = try JSONDecoder().decode(IPC.SourceOverview.self, from: Data(sample.utf8))
        let metrics = try #require(overview.metrics)
        let usage = try #require(metrics.analysisUsage)
        #expect(metrics.acquisitionUsage == nil)
        #expect(usage.measuredTokens == 23)
        #expect(usage.estimatedTokens == 29)
        #expect(usage.unavailableCharged == 43)
        #expect(usage.reservedTokens == 103)
        #expect(usage.open == metrics.openReservations)
        #expect(usage.estimated + usage.unavailable == metrics.unmeasuredAttempts)
    }
}

@Suite("Key budget visibility")
struct KeyBudgetStatusTests {
    private let start = Date(timeIntervalSince1970: 1_798_790_400)

    @Test func reservationsCarryAcrossWindowBoundaries() throws {
        let sample = """
            {
              "window_seconds": 3600, "window_tokens": 3000, "max_in_flight": 2,
              "spent": 2000, "reserved": 1000, "in_flight": 1,
              "started_at": "2027-01-01T00:00:00Z"
            }
            """
        var budget = try JSONDecoder().decode(InferenceCredential.Budget.self, from: Data(sample.utf8))
        let first = try #require(budget.startedAt?.date)
        let next = first.addingTimeInterval(3600)
        #expect(budget.deferral(at: first) == .tokens(reset: next))
        #expect(budget.currentSpent(at: next) == 0)
        #expect(budget.deferral(at: next) == nil)
        budget.reserved = 3000
        #expect(budget.deferral(at: next) == .tokens(reset: next.addingTimeInterval(3600)))
        budget.inFlight = 2
        #expect(budget.deferral(at: next) == .busy)
        budget.windowTokens = 0
        budget.maxInFlight = 0
        #expect(budget.deferral(at: first) == nil)
    }

    @Test func oldHelperDoesNotInventAResetDate() throws {
        let sample = """
            {"window_seconds": 3600, "window_tokens": 3000, "max_in_flight": 1, "spent": 3000, "reserved": 0}
            """
        let budget = try JSONDecoder().decode(InferenceCredential.Budget.self, from: Data(sample.utf8))
        #expect(budget.deferral(at: start) == .tokens(reset: nil))
    }
}
