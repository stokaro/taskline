import Foundation
import Testing

@testable import TasklineKit

@Suite("Deadline decoding")
struct DeadlineCodingTests {
    private func decode(_ json: String) throws -> IPC.Deadline {
        try JSONDecoder().decode(IPC.Deadline.self, from: Data(json.utf8))
    }

    @Test func decodesEachKind() throws {
        #expect(try decode(#"{"kind":"none"}"#) == .unset)
        let date = try decode(#"{"kind":"date","date":"2026-12-04","time_zone":"Europe/Prague"}"#)
        #expect(date.kind == .date && date.date == "2026-12-04" && date.timeZone == "Europe/Prague")
        let datetime = try decode(#"{"kind":"datetime","at":"2026-11-27T16:30:00Z","time_zone":"Europe/Prague"}"#)
        #expect(datetime.at == (try Timestamp(text: "2026-11-27T16:30:00Z")))
    }

    /// A deadline whose members do not fit its kind is refused, as is a
    /// kind the schema does not name: the empty kind a zero Go value
    /// would encode, or a later one.
    @Test(arguments: [
        #"{"kind":""}"#,
        #"{"kind":"weekly"}"#,
        #"{}"#,
        #"{"kind":"none","time_zone":"UTC"}"#,
        #"{"kind":"date","date":"2026-12-04"}"#,
        #"{"kind":"date","date":"2026-12-04","time_zone":""}"#,
        #"{"kind":"date","at":"2026-11-27T16:30:00Z","time_zone":"UTC"}"#,
        #"{"kind":"datetime","time_zone":"UTC"}"#,
        #"{"kind":"datetime","date":"2026-12-04","at":"2026-11-27T16:30:00Z","time_zone":"UTC"}"#,
    ])
    func refusesAMalformedDeadline(_ json: String) {
        #expect(throws: DecodingError.self) { try decode(json) }
    }

    /// A task summary without a deadline member is refused: the schema
    /// requires it.
    @Test func aTaskNeedsItsDeadline() throws {
        var task = FakeCore.newTask(id: "t-1", title: "Renew the passport")
        task.deadline = IPC.Deadline(kind: .date, date: "2026-12-04", timeZone: "Europe/Prague")
        task.overdueAt = try Timestamp(text: "2026-12-04T23:00:00Z")
        let data = try JSONEncoder.ipc.encode(task)
        guard case .object(var object) = try JSONDecoder().decode(JSONValue.self, from: data) else {
            Issue.record("a task encodes as an object")
            return
        }
        let decoded = try JSONDecoder().decode(IPC.TaskSummary.self, from: data)
        #expect(decoded.deadline == task.deadline && decoded.overdueAt == task.overdueAt)
        object["deadline"] = nil
        let without = try JSONEncoder.ipc.encode(JSONValue.object(object))
        #expect(throws: DecodingError.self) { try JSONDecoder().decode(IPC.TaskSummary.self, from: without) }
    }
}
