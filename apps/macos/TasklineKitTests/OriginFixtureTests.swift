import Foundation
import Testing

@testable import TasklineKit

/// The golden messages of a task read with the origins of its content.
@Suite("Origin messages")
struct OriginFixtureTests {
    private static func detail(_ name: String) throws -> Data {
        try #require(Fixture.all.first { $0.testDescription == "TaskDetail/\(name)" }).data
    }

    /// A read carries each origin once and whether the organization's key
    /// may process the task. A read without the summary, as an older helper
    /// sends it, still decodes, and so does a read decoded as a plain task.
    @Test func readsCarryTheOrigins() throws {
        let mixed = try JSONDecoder().decode(IPC.TaskDetail.self, from: Self.detail("mixed"))
        #expect(
            mixed.originSummary
                == IPC.OriginSummary(
                    origins: [
                        IPC.Origin(scope: .organization, organizationID: "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706"),
                        IPC.Origin(scope: .personal), IPC.Origin(scope: .unknown),
                    ],
                    organizationKeyEligible: false))
        #expect(mixed.task.summary.title == "Water the plants")

        let own = try JSONDecoder().decode(IPC.TaskDetail.self, from: Self.detail("organization"))
        #expect(own.originSummary?.organizationKeyEligible == true)
        let none = try JSONDecoder().decode(IPC.TaskDetail.self, from: Self.detail("no-content"))
        #expect(none.originSummary == IPC.OriginSummary(origins: [], organizationKeyEligible: false))

        let older = try FixtureTests.decode(IPC.TaskDetail.self, from: Self.detail("mixed")) { object in
            object["origin_summary"] = nil
        }
        #expect(older.originSummary == nil)
        #expect(older.task == mixed.task)
        let plain = try JSONDecoder().decode(IPC.Task.self, from: Self.detail("mixed"))
        #expect(plain == mixed.task)
    }

    /// A read of an explicit organization says who set it: an MCP client
    /// by its name, or the user. An inherited one and an older helper leave
    /// it out, and a newer kind still decodes.
    @Test func readsSayWhoSetTheOrganization() throws {
        let client = try JSONDecoder().decode(IPC.TaskDetail.self, from: Self.detail("organization"))
        #expect(client.organizationAssignedBy?.actorKind == .client)
        #expect(client.organizationAssignedBy?.clientName == "claude-personal")
        let user = try JSONDecoder().decode(IPC.TaskDetail.self, from: Self.detail("relations"))
        #expect(user.organizationAssignedBy?.actorKind == .user)
        #expect(user.organizationAssignedBy?.clientName == nil)
        #expect(try JSONDecoder().decode(IPC.TaskDetail.self, from: Self.detail("mixed")).organizationAssignedBy == nil)

        let newer = try FixtureTests.decode(IPC.TaskDetail.self, from: Self.detail("organization")) { object in
            object["organization_assigned_by"] = ["actor_kind": "robot", "at": "2026-11-27T09:00:00Z"]
        }
        #expect(newer.organizationAssignedBy?.actorKind == IPC.AssignerKind(rawValue: "robot"))
        #expect(newer.task == client.task)
    }

    /// The author's members and kinds against the schema.
    @Test func theAuthorMatchesTheSchema() throws {
        let data = try Data(contentsOf: TestBundle.url("protocol.schema.json"))
        let schema = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        let defs = try #require(schema["$defs"] as? [String: [String: Any]])
        let kinds = try #require(defs["AssignerKind"]?["enum"] as? [String])
        #expect(Set(kinds) == Set(IPC.AssignerKind.known.map(\.rawValue)))
        let members = try #require(defs["OrganizationAssignedBy"]?["properties"] as? [String: Any])
        #expect(Set(members.keys) == Set(IPC.OrganizationAssignedBy.CodingKeys.allCases.map(\.rawValue)))
    }
}
