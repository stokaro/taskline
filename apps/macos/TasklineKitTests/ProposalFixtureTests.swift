import Foundation
import Testing

@testable import TasklineKit

@Suite("Capture proposal wire format")
struct ProposalFixtureTests {
    @Test func aSuggestedLinkStaysSeparateFromReviewedAssociations() throws {
        let fixture = """
            {
                "proposal": {
                    "id": "p1", "revision": 3, "kind": "new_task", "state": "pending", "evidence_id": "e1",
                    "created_at": "2026-11-30T09:00:00Z", "updated_at": "2026-11-30T12:00:00Z"
                },
                "evidence": {"title": "Identical title"},
                "source": {"provider": "github", "resource": "northwind/warehouse"}
            }
            """
        let base = try JSONDecoder().decode(IPC.ListedProposal.self, from: Data(fixture.utf8))
        let task = IPC.ListedProposal.TaskMatch(
            id: "t1", revision: 1, title: "Packing list", status: .open, urgency: .urgent)
        func mention(_ id: String, candidate: String? = nil, suggest: Bool = false) -> IPC.ListedProposal {
            var proposal = base.proposal
            proposal.id = id
            proposal.evidenceID = "e-" + id
            return IPC.ListedProposal(
                proposal: proposal, evidence: base.evidence, source: base.source, matchingTask: suggest ? task : nil,
                reviewGroup: nil, candidate: candidate.map { .init(id: $0, taskID: task.id, task: task) })
        }
        let groups = ProposalReviewGroup.groups([
            mention("p2", candidate: "a"), mention("p3", suggest: true), base,
            mention("p4", candidate: "b"), mention("p5", suggest: true), mention("p6"),
        ])
        #expect(groups.map(\.id) == [.linked("t1"), .suggested("t1"), .individual("p1"), .individual("p6")])
        #expect(groups.map { $0.proposals.map(\.id) } == [["p2", "p4"], ["p3", "p5"], ["p1"], ["p6"]])
    }

    @Test func reviewUsesExplicitDatesAndTheUrgencyOfConfirmedLinksOnly() throws {
        func item(_ id: String, urgency: String, due: Bool = false, linked: Bool = true) throws -> IPC.ListedProposal {
            let task = """
                {"id":"t-\(id)", "revision":1, "title":"Stored", "status":"open", "urgency":"\(urgency)"}
                """
            let match =
                linked ? #""candidate":{"id":"a","task_id":"t-\#(id)","task":\#(task)}"# : #""matching_task":\#(task)"#
            let when = due ? #","due_date":"2026-12-01""# : ""
            let data = """
                {
                    "proposal": {
                        "id":"\(id)", "revision":1, "kind":"new_task", "state":"pending", "evidence_id":"e-\(id)",
                        "created_at":"2026-11-30T09:00:00Z", "updated_at":"2026-11-30T09:00:00Z"
                    },
                    "evidence":{"title":"Source"\(when)},
                    "source":{"provider":"github", "resource":"northwind/warehouse"},
                    \(match)
                }
                """
            return try JSONDecoder().decode(IPC.ListedProposal.self, from: Data(data.utf8))
        }
        let items = try [
            item("suggested", urgency: "urgent", linked: false), item("normal", urgency: "normal"),
            item("dated", urgency: "normal", due: true), item("high", urgency: "high"),
            item("urgent", urgency: "urgent"), item("low", urgency: "low"),
        ]
        let ordered = ProposalReviewGroup.groups(items).flatMap(\.proposals)
        #expect(ordered.map(\.id) == ["urgent", "high", "dated", "suggested", "normal", "low"])
    }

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
