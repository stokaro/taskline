import Foundation
import Testing

@testable import TasklineKit

/// The golden messages of organization assignment and settings, and the
/// fields a task's revision conflict names.
@Suite("Organization messages")
struct OrganizationFixtureTests {
    /// An organization carries its settings. An organization without them,
    /// as an older helper sends it, still decodes.
    @Test func organizationsCarryTheirSettings() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "MutationResult/organization" }).data
        let result = try JSONDecoder().decode(IPC.MutationResult.self, from: data)
        #expect(result.command == IPC.Method.organizationsUpdate.rawValue)
        #expect(result.organization?.personalSourcesAllowed == true)

        let older = try FixtureTests.decode(IPC.MutationResult.self, from: data) { object in
            var organization = object["organization"] as? [String: Any] ?? [:]
            organization["personal_sources_allowed"] = nil
            object["organization"] = organization
        }
        let organization = try #require(older.organization)
        #expect(organization.personalSourcesAllowed == nil)
        #expect(organization.name == "Acme")
    }

    /// A revision conflict on a task names the fields edited since the
    /// expected revision; a conflict without them, as an older helper or a
    /// conflict with no such field sends it, decodes with the member
    /// absent.
    @Test func conflictsNameTheFieldsEditedSince() throws {
        let edited = try #require(Fixture.all.first { $0.testDescription == "Response/revision-conflict-fields" }).data
        let data = try #require(try JSONDecoder().decode(IPC.Response<JSONValue>.self, from: edited).error?.data)
        #expect(data.code == .revisionConflict)
        #expect(data.conflictingFields == ["title", "urgency"])
        #expect(data.current != nil)

        let plain = try #require(Fixture.all.first { $0.testDescription == "Response/revision-conflict" }).data
        let older = try JSONDecoder().decode(IPC.Response<JSONValue>.self, from: plain)
        #expect(older.error?.data?.conflictingFields == nil)
    }

    /// An assignment always sends organization_assignment, and
    /// organization_id only for an organization: explicit without it is a
    /// personal task.
    @Test func assignSendsTheAssignment() throws {
        let named = try #require(
            Fixture.all.first { $0.testDescription == "AssignTaskOrganizationParams/organization" }
        ).data
        let toOrganization = try JSONDecoder().decode(IPC.AssignTaskOrganizationParams.self, from: named)
        #expect(toOrganization.organizationAssignment == .explicit)
        #expect(toOrganization.organizationID == "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706")

        let personal = IPC.AssignTaskOrganizationParams(
            workspaceID: "w", idempotencyKey: "k", id: "t", expectedRevision: 3, organizationAssignment: .explicit)
        let sent = try #require(
            try JSONSerialization.jsonObject(with: JSONEncoder.ipc.encode(personal)) as? [String: Any])
        #expect(
            Set(sent.keys) == ["workspace_id", "idempotency_key", "id", "expected_revision", "organization_assignment"])
        #expect(sent["organization_assignment"] as? String == "explicit")

        let inherit = try #require(
            Fixture.all.first { $0.testDescription == "AssignTaskOrganizationParams/inherit" }
        ).data
        let toGroup = try JSONDecoder().decode(IPC.AssignTaskOrganizationParams.self, from: inherit)
        #expect(toGroup.organizationAssignment == .inherited)
        #expect(toGroup.organizationID == nil)
        #expect(throws: DecodingError.self) {
            try FixtureTests.decode(IPC.AssignTaskOrganizationParams.self, from: inherit) { object in
                object["organization_assignment"] = nil
            }
        }
    }

    /// A new task can have an organization of its own; a creation without
    /// one sends neither member.
    @Test func createAssignsTheOrganization() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "CreateTaskParams/organization" }).data
        let params = try JSONDecoder().decode(IPC.CreateTaskParams.self, from: data)
        #expect(params.organizationAssignment == .explicit)
        #expect(params.organizationID == "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706")

        let minimal = try #require(Fixture.all.first { $0.testDescription == "CreateTaskParams/minimal" }).data
        let plain = try JSONDecoder().decode(IPC.CreateTaskParams.self, from: minimal)
        #expect(plain.organizationAssignment == nil)
        #expect(plain.organizationID == nil)
    }

    /// A settings change keeps an absent setting apart from a value, and
    /// sends nothing for it.
    @Test func updateOrganizationKeepsAbsentApart() throws {
        let allow = try #require(Fixture.all.first { $0.testDescription == "UpdateOrganizationParams/allow" }).data
        let allowed = try JSONDecoder().decode(IPC.UpdateOrganizationParams.self, from: allow)
        #expect(allowed.personalSourcesAllowed == .set(true))

        let keep = try #require(Fixture.all.first { $0.testDescription == "UpdateOrganizationParams/keep" }).data
        let params = try JSONDecoder().decode(IPC.UpdateOrganizationParams.self, from: keep)
        #expect(params.personalSourcesAllowed == .absent)
        let sent = try #require(
            try JSONSerialization.jsonObject(with: JSONEncoder.ipc.encode(params)) as? [String: Any])
        #expect(sent["personal_sources_allowed"] == nil)

        let deny = IPC.UpdateOrganizationParams(
            workspaceID: "w", idempotencyKey: "k", id: "o", expectedRevision: 2, personalSourcesAllowed: .set(false))
        let denied = try #require(
            try JSONSerialization.jsonObject(with: JSONEncoder.ipc.encode(deny)) as? [String: Any])
        #expect(denied["personal_sources_allowed"] as? Bool == false)
    }
}
