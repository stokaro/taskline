import Foundation
import Testing

@testable import TasklineKit

@Suite("Capture proposal wire format")
struct ProposalFixtureTests {
    @Test func showsTruncatedEvidenceWithTheSourceAndUsesTheDisplayedRevision() throws {
        let fixture = """
            {
              "proposals": [{
                "proposal": {
                  "id": "904d4259-0508-4fbe-8a34-ed545aecb486",
                  "revision": 3,
                  "kind": "new_task",
                  "state": "pending",
                  "evidence_id": "6752d1cc-eba8-4668-bc17-3f62c2c138db",
                  "created_at": "2026-11-30T09:00:00Z",
                  "updated_at": "2026-11-30T12:00:00Z"
                },
                "evidence": {
                  "state": "present",
                  "title": "Review the guide",
                  "excerpt": "Confirm the contact list",
                  "excerpt_truncated": true,
                  "url": "https://github.com/example/planning/issues/81"
                },
                "source": {
                  "provider": "github",
                  "resource": "example/planning",
                  "organization_id": "30c9157f-569e-4067-bea2-be09a1047ea0"
                }
              }],
              "more": true
            }
            """
        let page = try JSONDecoder().decode(IPC.ListProposalsResult.self, from: Data(fixture.utf8))
        let item = try #require(page.proposals.first)
        #expect(page.more)
        #expect(item.evidence.excerptTruncated == true)
        #expect(item.evidence.url?.hasSuffix("/issues/81") == true)
        #expect(item.source.resource == "example/planning")
        #expect(item.source.organizationID != nil)

        let requestID = "f0000000-0000-4000-8000-000000000001"
        let change = IPC.DecideProposalParams(
            workspaceID: FakeCore.workspace, idempotencyKey: requestID, id: item.id,
            expectedRevision: item.proposal.revision)
        let wire = try JSONSerialization.jsonObject(with: JSONEncoder().encode(change)) as? [String: Any]
        #expect(wire?["expected_revision"] as? Int64 == 3)
        #expect(wire?["idempotency_key"] as? String == requestID)
        #expect(wire?["id"] as? String == item.id)
        #expect(wire?.count == 4)
    }
}
