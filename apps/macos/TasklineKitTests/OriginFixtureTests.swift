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
}
