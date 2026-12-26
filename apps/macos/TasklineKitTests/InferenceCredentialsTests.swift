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
              "health": {"state": "backoff", "usable": false, "next_retry_at": "2026-12-01T09:00:00Z"},
              "budget": {"window_seconds": 3600, "window_tokens": 3000, "max_in_flight": 2, "spent": 17, "reserved": 0}
            }
            """
        let key = try JSONDecoder().decode(InferenceCredential.self, from: Data(sample.utf8))
        #expect(key.revision == 3)
        #expect(key.provider == "future_vendor")
        #expect(key.organizationID != nil)
        #expect(key.health.usable == false)
        #expect(key.health.nextRetryAt?.text == "2026-12-01T09:00:00Z")
        #expect(key.budget.windowTokens == 3000)
        #expect(key.budget.maxInFlight == 2)
    }
}
