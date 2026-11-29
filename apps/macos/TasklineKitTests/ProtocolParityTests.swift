import Foundation
import Testing

@testable import TasklineKit

/// A golden message from api/ipc/v1/fixtures, which the Go tests generate
/// from the Go types: <schema type>/<case>.json.
struct Fixture: Sendable, CustomTestStringConvertible {
    let type: String
    let name: String
    let data: Data

    var testDescription: String { "\(type)/\(name)" }

    static let all: [Self] = {
        guard let root = try? TestBundle.url("fixtures"),
            let types = try? FileManager.default.contentsOfDirectory(atPath: root.path)
        else { return [] }
        return types.sorted().flatMap { type in
            let dir = root.appending(path: type)
            let files = (try? FileManager.default.contentsOfDirectory(atPath: dir.path)) ?? []
            return files.filter { $0.hasSuffix(".json") }.sorted().compactMap { file in
                (try? Data(contentsOf: dir.appending(path: file))).map {
                    Self(type: type, name: String(file.dropLast(5)), data: $0)
                }
            }
        }
    }()
}

/// Decodes data as T and encodes it again as CoreSession does.
private func roundTrip<T: Codable & SendableMetatype>(_: T.Type) -> @Sendable (Data) throws -> Data {
    { data in try JSONEncoder.ipc.encode(try JSONDecoder().decode(T.self, from: data)) }
}

/// The request envelope is only encoded by the app: build it from the
/// fixture's members and encode it.
private struct RequestMembers: Decodable {
    var id: IPC.RequestID
    var method: String
    var params: JSONValue?
    var timeoutMS: Int64?

    enum CodingKeys: String, CodingKey {
        case id, method, params
        case timeoutMS = "timeout_ms"
    }
}

/// The response envelope is only decoded by the app: decode it and
/// rebuild the members it read.
private func responseRoundTrip(_ data: Data) throws -> Data {
    let response = try JSONDecoder().decode(IPC.Response<JSONValue>.self, from: data)
    var object: [String: JSONValue] = [
        "jsonrpc": .string(response.jsonrpc),
        "id": try JSONDecoder().decode(JSONValue.self, from: JSONEncoder.ipc.encode(response.id)),
    ]
    if let error = response.error {
        object["error"] = try JSONDecoder().decode(JSONValue.self, from: JSONEncoder.ipc.encode(error))
    } else {
        object["result"] = response.result
    }
    return try JSONEncoder.ipc.encode(JSONValue.object(object))
}

/// The Swift type of each schema type that has fixtures.
private let codecs: [String: @Sendable (Data) throws -> Data] = [
    "Request": { data in
        let members = try JSONDecoder().decode(RequestMembers.self, from: data)
        let request = IPC.Request<JSONValue>(
            id: members.id, method: members.method, params: members.params, timeoutMS: members.timeoutMS)
        return try JSONEncoder.ipc.encode(request)
    },
    "Response": responseRoundTrip,
    "HelloParams": roundTrip(IPC.HelloParams.self),
    "HelloResult": roundTrip(IPC.HelloResult.self),
    "DrainParams": roundTrip(IPC.DrainParams.self),
    "DrainResult": roundTrip(IPC.DrainResult.self),
    "CreateTaskParams": roundTrip(IPC.CreateTaskParams.self),
    "CompleteTaskParams": roundTrip(IPC.CompleteTaskParams.self),
    "ReopenTaskParams": roundTrip(IPC.ReopenTaskParams.self),
    "ChangeTaskParams": roundTrip(IPC.ChangeTaskParams.self),
    "SetTaskStatusParams": roundTrip(IPC.SetTaskStatusParams.self),
    "UpdateTaskParams": roundTrip(IPC.UpdateTaskParams.self),
    "MoveTaskParams": roundTrip(IPC.MoveTaskParams.self),
    "AssignTaskOrganizationParams": roundTrip(IPC.AssignTaskOrganizationParams.self),
    "UpdateOrganizationParams": roundTrip(IPC.UpdateOrganizationParams.self),
    "ListTasksParams": roundTrip(IPC.ListTasksParams.self),
    "ListTasksResult": roundTrip(IPC.ListTasksResult.self),
    "GetTaskParams": roundTrip(IPC.GetTaskParams.self),
    "SearchTasksParams": roundTrip(IPC.SearchTasksParams.self),
    "SearchTasksResult": roundTrip(IPC.SearchTasksResult.self),
    "Task": roundTrip(IPC.Task.self),
    "TaskDetail": roundTrip(IPC.TaskDetail.self),
    "MutationResult": roundTrip(IPC.MutationResult.self),
    "ListChangesParams": roundTrip(IPC.ListChangesParams.self),
    "ListChangesResult": roundTrip(IPC.ListChangesResult.self),
    "ParkContextParams": roundTrip(IPC.ParkContextParams.self),
    "ResumeContextParams": roundTrip(IPC.ResumeContextParams.self),
    "GetContextParams": roundTrip(IPC.GetContextParams.self),
    "GetContextResult": roundTrip(IPC.GetContextResult.self),
    "RecentContextsParams": roundTrip(IPC.RecentContextsParams.self),
    "RecentContextsResult": roundTrip(IPC.RecentContextsResult.self),
    "ListGroupsParams": roundTrip(IPC.ListGroupsParams.self),
    "ListGroupsResult": roundTrip(IPC.ListGroupsResult.self),
    "Contact": roundTrip(IPC.Contact.self),
    "ListContactsResult": roundTrip(IPC.ListContactsResult.self),
    "SnoozeTaskParams": roundTrip(IPC.SnoozeTaskParams.self),
    "EndSnoozeParams": roundTrip(IPC.EndSnoozeParams.self),
    "AcknowledgeReminderParams": roundTrip(IPC.AcknowledgeReminderParams.self),
    "CreateReminderParams": roundTrip(IPC.CreateReminderParams.self),
    "UpdateReminderParams": roundTrip(IPC.UpdateReminderParams.self),
    "DeleteReminderParams": roundTrip(IPC.DeleteReminderParams.self),
    "ListAlertsParams": roundTrip(IPC.ListAlertsParams.self),
    "ListAlertsResult": roundTrip(IPC.ListAlertsResult.self),
]

@Suite("Golden messages")
struct FixtureTests {
    @Test func everyFixtureTypeHasASwiftType() {
        #expect(!Fixture.all.isEmpty, "the test bundle has no fixtures")
        #expect(Set(Fixture.all.map(\.type)) == Set(codecs.keys))
    }

    /// Decoding a golden message and encoding it again gives the same JSON:
    /// no member is lost, renamed or added, and null and absent stay apart.
    @Test(arguments: Fixture.all)
    func roundTripsUnchanged(_ fixture: Fixture) throws {
        let codec = try #require(codecs[fixture.type])
        #expect(try canonicalJSON(codec(fixture.data)) == canonicalJSON(fixture.data))
    }

    /// A newer core can send a reminder or occurrence state this app does
    /// not know: the task still decodes and keeps the state's text.
    @Test func aNewerReminderStateDecodes() throws {
        let fixture = try #require(Fixture.all.first { $0.type == "Task" && $0.name == "with-reminders" })
        let text = try #require(String(data: fixture.data, encoding: .utf8))
            .replacingOccurrences(of: "\"state\": \"active\"", with: "\"state\": \"paused\"")
            .replacingOccurrences(of: "\"state\": \"pending\"", with: "\"state\": \"delivered\"")
        let task = try JSONDecoder().decode(IPC.Task.self, from: Data(text.utf8))
        let reminder = try #require(task.reminders?.first)
        #expect(reminder.state.rawValue == "paused")
        #expect(reminder.occurrence?.state.rawValue == "delivered")
        #expect(!IPC.ReminderState.known.contains(reminder.state))
    }

    @Test func timestampsKeepTheirText() throws {
        let data = try #require(Fixture.all.first { $0.type == "Task" }).data
        let task = try JSONDecoder().decode(IPC.Task.self, from: data)
        let object = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        #expect(task.summary.createdAt.text == object["created_at"] as? String)
        #expect(task.summary.createdAt.date.timeIntervalSince1970 > 0)
    }

    @Test(arguments: [
        ("2026-11-27T09:05:00Z", 0.0), ("2026-11-27T09:05:00.1Z", 0.1), ("2026-11-27T09:05:00.123456789Z", 0.123456789),
        ("2026-11-27T10:05:00.5+01:00", 0.5),
    ])
    func parsesTheTimesTheCoreWrites(_ text: String, _ fraction: Double) throws {
        let time = try Timestamp(text: text)
        let whole = try Date("2026-11-27T09:05:00Z", strategy: .iso8601)
        #expect(abs(time.date.timeIntervalSince(whole) - fraction) < 0.000_001)
        #expect(time.text == text)
    }

    @Test func aTimeMadeHereParsesAgain() throws {
        let made = Timestamp(Date(timeIntervalSince1970: 1_795_000_000.25))
        #expect(made.text == "2026-11-18T11:06:40.250Z")
        #expect(try Timestamp(text: made.text).date == made.date)
        #expect(throws: DecodingError.self) { try Timestamp(text: "2026-11-27T09:05:00") }
        #expect(throws: DecodingError.self) { try Timestamp(text: "2026-11-27T09:05:00.1234567890Z") }
    }

    @Test func updateKeepsNullApartFromAbsent() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "UpdateTaskParams/clear-excerpt" }).data
        let params = try JSONDecoder().decode(IPC.UpdateTaskParams.self, from: data)
        #expect(params.excerpt == .null)
        #expect(params.details == .absent)
        #expect(params.title == .set("Renew both passports"))
    }

    /// During a handoff the app can meet an older core, whose hello has no
    /// features and no max_notification_changes; it still decodes.
    @Test func anOlderHelloDecodes() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "HelloResult/owner" }).data
        var object = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        object["features"] = nil
        var limits = try #require(object["limits"] as? [String: Any])
        limits["max_notification_changes"] = nil
        object["limits"] = limits
        let older = try JSONSerialization.data(withJSONObject: object)
        let hello = try JSONDecoder().decode(IPC.HelloResult.self, from: older)
        #expect(hello.features == nil)
        #expect(hello.limits.maxNotificationChanges == nil)
    }

    /// A group or organization command's result carries the entity it
    /// left. A result without the members, as an older helper sends it,
    /// still decodes.
    @Test func resultsCarryGroupsAndOrganizations() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "MutationResult/applied" }).data
        let older = try JSONDecoder().decode(IPC.MutationResult.self, from: data)
        #expect(older.group == nil)
        #expect(older.organization == nil)

        let grouped = try Self.decode(IPC.MutationResult.self, from: data) { object in
            object["task"] = nil
            object["command"] = "groups.create"
            object["group"] = Self.group
        }
        let group = try #require(grouped.group)
        #expect(group.name == "Passports")
        #expect(group.sortKey == "a0")
        #expect(group.parentID == "7e6d5c4b-3a29-4180-9f7e-6d5c4b3a2918")
        #expect(group.organizationID == nil)
        #expect(group.effectiveOrganizationID == "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706")
        #expect(group.archivedAt == nil)
        #expect(grouped.task == nil)

        let organized = try Self.decode(IPC.MutationResult.self, from: data) { object in
            object["task"] = nil
            object["command"] = "organizations.create"
            object["organization"] = Self.organization
        }
        #expect(organized.organization?.name == "Acme")
        #expect(organized.organization?.revision == 2)
    }

    /// A revision conflict on a group or an organization carries its stored
    /// state. A conflict without the members, as an older helper sends it,
    /// still decodes.
    @Test func conflictsCarryTheCurrentGroupOrOrganization() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "Response/revision-conflict" }).data
        let older = try #require(try JSONDecoder().decode(IPC.Response<JSONValue>.self, from: data).error?.data)
        #expect(older.currentGroup == nil)
        #expect(older.currentOrganization == nil)

        let response = try Self.decode(IPC.Response<JSONValue>.self, from: data) { object in
            var error = object["error"] as? [String: Any] ?? [:]
            var errorData = error["data"] as? [String: Any] ?? [:]
            errorData["current"] = nil
            errorData["current_group"] = Self.group
            errorData["current_organization"] = Self.organization
            error["data"] = errorData
            object["error"] = error
        }
        let current = try #require(response.error?.data)
        #expect(current.current == nil)
        #expect(current.currentGroup?.revision == 4)
        #expect(current.currentOrganization?.name == "Acme")
    }

    /// A task carries its group, sort key and organization. A task without
    /// them, as an older helper sends it, still decodes, and so does a
    /// stored result without a sort key.
    @Test func tasksCarryTheirPlace() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "Task/completed" }).data
        let task = try JSONDecoder().decode(IPC.Task.self, from: data).summary
        #expect(task.groupID == "4a3b2c1d-0e9f-4a8b-b7c6-d5e4f3a2b1c0")
        #expect(task.sortKey == "V")
        #expect(task.organizationAssignment == .explicit)
        #expect(task.organizationID == "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706")
        #expect(task.effectiveOrganizationID == "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706")

        let older = try Self.decode(IPC.Task.self, from: data) { object in
            for member in [
                "group_id", "sort_key", "organization_assignment", "organization_id", "effective_organization_id",
            ] {
                object[member] = nil
            }
        }.summary
        #expect(older.groupID == nil)
        #expect(older.sortKey == nil)
        #expect(older.organizationAssignment == nil)
        #expect(older.organizationID == nil)
        #expect(older.effectiveOrganizationID == nil)
        #expect(older.title == task.title)

        let legacy = try #require(Fixture.all.first { $0.testDescription == "Task/legacy-replay" }).data
        let replayed = try JSONDecoder().decode(IPC.Task.self, from: legacy).summary
        #expect(replayed.sortKey == nil)
        #expect(replayed.groupID == nil)
        #expect(replayed.organizationAssignment == .inherited)
    }

    /// A result that names fewer entities than the command changed says so.
    /// A result without the member, whole or from an older helper, decodes
    /// with it absent.
    @Test func resultsSayWhenAffectedIsCut() throws {
        let cut = try #require(Fixture.all.first { $0.testDescription == "MutationResult/truncated" }).data
        let truncated = try JSONDecoder().decode(IPC.MutationResult.self, from: cut)
        #expect(truncated.affectedTruncated == true)
        #expect(truncated.command == IPC.Method.tasksMove.rawValue)

        let whole = try #require(Fixture.all.first { $0.testDescription == "MutationResult/applied" }).data
        #expect(try JSONDecoder().decode(IPC.MutationResult.self, from: whole).affectedTruncated == nil)
    }

    /// A page that ends inside a commit says how many of its records it
    /// holds, and a page from an older helper, without the member, decodes
    /// with it absent. The app sends after_index, 0 included.
    @Test func feedPagesCarryTheIndex() throws {
        let split = try #require(Fixture.all.first { $0.testDescription == "ListChangesResult/split" }).data
        let page = try JSONDecoder().decode(IPC.ListChangesResult.self, from: split)
        #expect(page.nextSeq == 12)
        #expect(page.nextIndex == 2)
        let older = Data(#"{"epoch":"e1","changes":[],"next_seq":3,"more":false,"reset":false}"#.utf8)
        #expect(try JSONDecoder().decode(IPC.ListChangesResult.self, from: older).nextIndex == nil)

        let inside = try #require(Fixture.all.first { $0.testDescription == "ListChangesParams/inside-a-commit" }).data
        #expect(try JSONDecoder().decode(IPC.ListChangesParams.self, from: inside).afterIndex == 2048)
        let start = IPC.ListChangesParams(workspaceID: FakeCore.workspace, afterIndex: 0)
        let sent = try #require(
            try JSONSerialization.jsonObject(with: JSONEncoder.ipc.encode(start)) as? [String: Any])
        #expect(sent["after_index"] as? Int == 0)
    }

    /// A move always sends group_id, as null for Inbox, and keeps a null
    /// after_id, which puts the task first, apart from an absent one, which
    /// puts it last.
    @Test func moveSendsItsGroupAndPlace() throws {
        let inbox = try #require(Fixture.all.first { $0.testDescription == "MoveTaskParams/inbox-last" }).data
        let toInbox = try JSONDecoder().decode(IPC.MoveTaskParams.self, from: inbox)
        #expect(toInbox.groupID == nil)
        #expect(toInbox.afterID == .absent)
        let sent = try #require(
            try JSONSerialization.jsonObject(with: JSONEncoder.ipc.encode(toInbox)) as? [String: Any])
        #expect(sent["group_id"] is NSNull)
        #expect(sent["after_id"] == nil)

        let grouped = try #require(Fixture.all.first { $0.testDescription == "MoveTaskParams/group-after" }).data
        let toGroup = try JSONDecoder().decode(IPC.MoveTaskParams.self, from: grouped)
        #expect(toGroup.groupID == "4a3b2c1d-0e9f-4a8b-b7c6-d5e4f3a2b1c0")
        #expect(toGroup.afterID == .set("7e6d5c4b-3a29-4180-9f8e-7d6c5b4a3928"))

        #expect(throws: DecodingError.self) {
            try Self.decode(IPC.MoveTaskParams.self, from: inbox) { object in object["group_id"] = nil }
        }

        let first = IPC.MoveTaskParams(
            workspaceID: "w", idempotencyKey: "k", id: "t", expectedRevision: 2, groupID: "g", afterID: .null)
        let firstSent = try #require(
            try JSONSerialization.jsonObject(with: JSONEncoder.ipc.encode(first)) as? [String: Any])
        #expect(firstSent["after_id"] is NSNull)
        #expect(firstSent["group_id"] as? String == "g")
    }

    /// A new task can go into a group at a place in its manual order; a
    /// creation without them, as the app sent before groups, is unchanged.
    @Test func createPlacesTheTask() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "CreateTaskParams/group-first" }).data
        let params = try JSONDecoder().decode(IPC.CreateTaskParams.self, from: data)
        #expect(params.groupID == "4a3b2c1d-0e9f-4a8b-b7c6-d5e4f3a2b1c0")
        #expect(params.afterID == .null)

        let plain = IPC.CreateTaskParams(workspaceID: "w", idempotencyKey: "k", id: "t", title: "Plain")
        let sent = try #require(
            try JSONSerialization.jsonObject(with: JSONEncoder.ipc.encode(plain)) as? [String: Any])
        #expect(Set(sent.keys) == ["workspace_id", "idempotency_key", "id", "title"])
    }

    /// The list of one group in manual order, of Inbox, or of a group with
    /// its subgroups.
    @Test func listsNameTheirPlaceAndOrder() throws {
        let manual = try #require(Fixture.all.first { $0.testDescription == "ListTasksParams/group-manual" }).data
        let group = try JSONDecoder().decode(IPC.ListTasksParams.self, from: manual)
        #expect(group.groupID == "4a3b2c1d-0e9f-4a8b-b7c6-d5e4f3a2b1c0")
        #expect(group.order == .manual)
        #expect(group.inbox == nil)

        let inboxData = try #require(Fixture.all.first { $0.testDescription == "ListTasksParams/inbox" }).data
        let inbox = try JSONDecoder().decode(IPC.ListTasksParams.self, from: inboxData)
        #expect(inbox.inbox == true)
        #expect(inbox.order == .created)

        let nested = try #require(Fixture.all.first { $0.testDescription == "ListTasksParams/subgroups" }).data
        #expect(try JSONDecoder().decode(IPC.ListTasksParams.self, from: nested).includeSubgroups == true)
    }

    /// A group is decoded as strictly as a task: a missing required member
    /// fails.
    @Test func aGroupWithoutARequiredMemberFails() throws {
        var group = Self.group
        group["sort_key"] = nil
        let data = try JSONSerialization.data(withJSONObject: group)
        #expect(throws: DecodingError.self) { try JSONDecoder().decode(IPC.Group.self, from: data) }
    }

    private static var group: [String: Any] {
        [
            "id": "2f1e0d9c-8b7a-4695-a4b3-c2d1e0f9a8b7", "workspace_id": "0b8f3c1e-5d2a-4f6b-9c7d-1e2f3a4b5c6d",
            "revision": 4, "name": "Passports", "sort_key": "a0", "parent_id": "7e6d5c4b-3a29-4180-9f7e-6d5c4b3a2918",
            "effective_organization_id": "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706",
            "created_at": "2026-11-28T09:30:00.123456Z", "created_by": "6a1d2c3b-4e5f-4a7b-8c9d-0e1f2a3b4c5d",
            "updated_at": "2026-11-28T09:45:00.5Z", "updated_by": "6a1d2c3b-4e5f-4a7b-8c9d-0e1f2a3b4c5d",
        ]
    }

    private static var organization: [String: Any] {
        [
            "id": "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706", "workspace_id": "0b8f3c1e-5d2a-4f6b-9c7d-1e2f3a4b5c6d",
            "revision": 2, "name": "Acme", "created_at": "2026-11-28T09:00:00Z",
            "created_by": "6a1d2c3b-4e5f-4a7b-8c9d-0e1f2a3b4c5d", "updated_at": "2026-11-28T09:10:00Z",
            "updated_by": "6a1d2c3b-4e5f-4a7b-8c9d-0e1f2a3b4c5d",
        ]
    }

    /// Decodes a fixture after edit changed its JSON object.
    static func decode<T: Decodable>(
        _: T.Type, from data: Data, editing edit: (inout [String: Any]) -> Void
    ) throws -> T {
        var object = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        edit(&object)
        return try JSONDecoder().decode(T.self, from: JSONSerialization.data(withJSONObject: object))
    }

    @Test func errorsDecodeTheirData() throws {
        let data = try #require(Fixture.all.first { $0.testDescription == "Response/incompatible-version" }).data
        let response = try JSONDecoder().decode(IPC.Response<JSONValue>.self, from: data)
        let error = try #require(response.error)
        #expect(error.data?.code == .incompatibleVersion)
        #expect(error.data?.supported?.min == IPC.Version(major: 2, minor: 0))
        #expect(IPC.supported.negotiate(with: try #require(error.data?.supported)) == nil)
    }
}

/// The Swift types against api/ipc/v1/protocol.schema.json.
@Suite("Schema")
struct SchemaTests {
    let schema: [String: Any]
    let defs: [String: [String: Any]]

    init() throws {
        let data = try Data(contentsOf: TestBundle.url("protocol.schema.json"))
        schema = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        defs = try #require(schema["$defs"] as? [String: [String: Any]])
    }

    private func properties(_ name: String) -> Set<String>? {
        (defs[name]?["properties"] as? [String: Any]).map { Set($0.keys) }
    }

    private func values(_ name: String) -> [String]? { defs[name]?["enum"] as? [String] }

    private static func keys<K: CodingKey & CaseIterable>(_: K.Type) -> Set<String> {
        Set(K.allCases.map(\.stringValue))
    }

    @Test func membersMatch() throws {
        let types: [(String, Set<String>)] = [
            ("Request", Self.keys(IPC.Request<JSONValue>.CodingKeys.self)),
            ("Response", Self.keys(IPC.Response<JSONValue>.CodingKeys.self)),
            ("Error", Self.keys(IPC.RPCError.CodingKeys.self)),
            ("ErrorData", Self.keys(IPC.ErrorData.CodingKeys.self)),
            ("FieldError", Self.keys(IPC.FieldError.CodingKeys.self)),
            ("Version", Self.keys(IPC.Version.CodingKeys.self)),
            ("VersionRange", Self.keys(IPC.VersionRange.CodingKeys.self)),
            ("HelloParams", Self.keys(IPC.HelloParams.CodingKeys.self)),
            ("ClientInfo", Self.keys(IPC.ClientInfo.CodingKeys.self)),
            ("HelloResult", Self.keys(IPC.HelloResult.CodingKeys.self)),
            ("ServerInfo", Self.keys(IPC.ServerInfo.CodingKeys.self)),
            ("StoreInfo", Self.keys(IPC.StoreInfo.CodingKeys.self)),
            ("Actor", Self.keys(IPC.Actor.CodingKeys.self)),
            ("ClientRef", Self.keys(IPC.ClientRef.CodingKeys.self)),
            ("Workspace", Self.keys(IPC.Workspace.CodingKeys.self)),
            ("Limits", Self.keys(IPC.Limits.CodingKeys.self)),
            ("DrainParams", Self.keys(IPC.DrainParams.CodingKeys.self)),
            ("DrainRefusal", Self.keys(IPC.DrainRefusal.CodingKeys.self)),
            ("DrainResult", Self.keys(IPC.DrainResult.CodingKeys.self)),
            ("Deadline", Self.keys(IPC.Deadline.CodingKeys.self)),
            ("DeadlineSpec", Self.keys(IPC.DeadlineSpec.CodingKeys.self)),
            ("TaskSummary", Self.keys(IPC.TaskSummary.CodingKeys.self)),
            ("Task", IPC.Task.memberNames),
            ("Reminder", Self.keys(IPC.Reminder.CodingKeys.self)),
            ("Occurrence", Self.keys(IPC.Occurrence.CodingKeys.self)),
            ("TaskDetail", IPC.TaskDetail.memberNames),
            ("OriginSummary", Self.keys(IPC.OriginSummary.CodingKeys.self)),
            ("Origin", Self.keys(IPC.Origin.CodingKeys.self)),
            ("CreateTaskParams", Self.keys(IPC.CreateTaskParams.CodingKeys.self)),
            ("CompleteTaskParams", Self.keys(IPC.CompleteTaskParams.CodingKeys.self)),
            ("ReopenTaskParams", Self.keys(IPC.ReopenTaskParams.CodingKeys.self)),
            ("ChangeTaskParams", Self.keys(IPC.ChangeTaskParams.CodingKeys.self)),
            ("SetTaskStatusParams", Self.keys(IPC.SetTaskStatusParams.CodingKeys.self)),
            ("UpdateTaskParams", Self.keys(IPC.UpdateTaskParams.CodingKeys.self)),
            ("MoveTaskParams", Self.keys(IPC.MoveTaskParams.CodingKeys.self)),
            ("AssignTaskOrganizationParams", Self.keys(IPC.AssignTaskOrganizationParams.CodingKeys.self)),
            ("UpdateOrganizationParams", Self.keys(IPC.UpdateOrganizationParams.CodingKeys.self)),
            ("GetTaskParams", Self.keys(IPC.GetTaskParams.CodingKeys.self)),
            ("ListTasksParams", Self.keys(IPC.ListTasksParams.CodingKeys.self)),
            ("ListTasksResult", Self.keys(IPC.ListTasksResult.CodingKeys.self)),
            ("SearchTasksParams", Self.keys(IPC.SearchTasksParams.CodingKeys.self)),
            ("SearchHit", IPC.SearchHit.memberNames),
            ("SearchTasksResult", Self.keys(IPC.SearchTasksResult.CodingKeys.self)),
            ("Affected", Self.keys(IPC.Affected.CodingKeys.self)),
            ("Ref", Self.keys(IPC.Ref.CodingKeys.self)),
            ("MutationResult", Self.keys(IPC.MutationResult.CodingKeys.self)),
            ("ListChangesParams", Self.keys(IPC.ListChangesParams.CodingKeys.self)),
            ("Change", Self.keys(IPC.Change.CodingKeys.self)),
            ("ListChangesResult", Self.keys(IPC.ListChangesResult.CodingKeys.self)),
            ("Group", Self.keys(IPC.Group.CodingKeys.self)),
            ("ListGroupsParams", Self.keys(IPC.ListGroupsParams.CodingKeys.self)),
            ("ListGroupsResult", Self.keys(IPC.ListGroupsResult.CodingKeys.self)),
            ("CreateGroupParams", Self.keys(IPC.CreateGroupParams.CodingKeys.self)),
            ("UpdateGroupParams", Self.keys(IPC.UpdateGroupParams.CodingKeys.self)),
            ("MoveGroupParams", Self.keys(IPC.MoveGroupParams.CodingKeys.self)),
            ("ChangeGroupParams", Self.keys(IPC.ChangeGroupParams.CodingKeys.self)),
            ("DeleteGroupParams", Self.keys(IPC.DeleteGroupParams.CodingKeys.self)),
            ("Organization", Self.keys(IPC.Organization.CodingKeys.self)),
            ("ParkContextParams", Self.keys(IPC.ParkContextParams.CodingKeys.self)),
            ("ResumeContextParams", Self.keys(IPC.ResumeContextParams.CodingKeys.self)),
            ("GetContextParams", Self.keys(IPC.GetContextParams.CodingKeys.self)),
            ("GetContextResult", Self.keys(IPC.GetContextResult.CodingKeys.self)),
            ("ContextCard", Self.keys(IPC.ContextCard.CodingKeys.self)),
            ("ContextActivity", Self.keys(IPC.ContextActivity.CodingKeys.self)),
            ("RecentContextsParams", Self.keys(IPC.RecentContextsParams.CodingKeys.self)),
            ("RecentContextsResult", Self.keys(IPC.RecentContextsResult.CodingKeys.self)),
            ("RecentContext", Self.keys(IPC.RecentContext.CodingKeys.self)),
            ("Contact", Self.keys(IPC.Contact.CodingKeys.self)),
            ("ContactMethod", Self.keys(IPC.ContactMethod.CodingKeys.self)),
            ("ContactSummary", Self.keys(IPC.ContactSummary.CodingKeys.self)),
            ("ListContactsResult", Self.keys(IPC.ListContactsResult.CodingKeys.self)),
            ("TaskContact", Self.keys(IPC.TaskContact.CodingKeys.self)),
            ("TaskLink", Self.keys(IPC.TaskLink.CodingKeys.self)),
            ("SnoozeTaskParams", Self.keys(IPC.SnoozeTaskParams.CodingKeys.self)),
            ("EndSnoozeParams", Self.keys(IPC.EndSnoozeParams.CodingKeys.self)),
            ("AcknowledgeReminderParams", Self.keys(IPC.AcknowledgeReminderParams.CodingKeys.self)),
            ("CreateReminderParams", Self.keys(IPC.CreateReminderParams.CodingKeys.self)),
            ("UpdateReminderParams", Self.keys(IPC.UpdateReminderParams.CodingKeys.self)),
            ("DeleteReminderParams", Self.keys(IPC.DeleteReminderParams.CodingKeys.self)),
            ("ListAlertsParams", Self.keys(IPC.ListAlertsParams.CodingKeys.self)),
            ("Alert", Self.keys(IPC.Alert.CodingKeys.self)),
            ("ListAlertsResult", Self.keys(IPC.ListAlertsResult.CodingKeys.self)),
        ]
        for (name, swift) in types {
            let schema = try #require(properties(name), "the schema has no \(name)")
            #expect(swift == schema, "\(name): Swift \(swift.sorted()) against schema \(schema.sorted())")
        }
    }

    /// A member the schema requires is one the Swift type cannot do
    /// without, and any other member is one it can. Each member of every
    /// object in every fixture is left out in turn, and the fixture must
    /// then fail to decode exactly when the schema requires the member. A
    /// member no fixture holds is not reached; membersMatch checks that it
    /// exists at all.
    @Test(arguments: Fixture.all.filter { codecs[$0.type] != nil })
    func requiredMembersMatch(_ fixture: Fixture) throws {
        let codec = try #require(codecs[fixture.type])
        let root = try JSONSerialization.jsonObject(with: fixture.data)
        for node in objects(in: root, of: fixture.type, at: []) where !Self.unchecked.contains(node.schemaType) {
            let properties = defs[node.schemaType]?["properties"] as? [String: [String: Any]] ?? [:]
            let required = Set(defs[node.schemaType]?["required"] as? [String] ?? [])
            for member in node.object.keys.sorted() {
                let isRequired = required.contains(member)
                if isRequired, Self.isNullable(properties[member]) { continue }
                if Self.readAsOptional.contains("\(node.schemaType).\(member)") { continue }
                let without = try JSONSerialization.data(
                    withJSONObject: Self.removing(member, at: node.path, from: root))
                let decodes = (try? codec(without)) != nil
                let place = (node.path.map { "\($0)" } + [member]).joined(separator: ".")
                let rule = isRequired ? "requires" : "does not require"
                let swift = decodes ? "decodes without it" : "fails without it"
                #expect(
                    decodes != isRequired,
                    "\(node.schemaType).\(member) at \(place): the schema \(rule) it; Swift \(swift)")
            }
        }
    }

    /// The schema types whose own members requiredMembersMatch does not
    /// check, though it checks the objects inside them: the request
    /// envelope, which the app only encodes; the response envelope, which
    /// holds exactly one of result and error, as JSON-RPC requires; and the
    /// deadline shapes, whose members depend on their kind
    /// (DeadlineCodingTests checks those).
    private static let unchecked: Set<String> = ["Request", "Response", "Deadline", "DeadlineSpec"]

    /// Members the schema requires that the app reads as optional on
    /// purpose: during a handoff it can meet an older core, whose hello
    /// has neither of the first two (FixtureTests.anOlderHelloDecodes),
    /// whose tasks have no organization assignment
    /// (FixtureTests.tasksCarryTheirPlace), whose organizations have no
    /// settings (OrganizationFixtureTests.organizationsCarryTheirSettings),
    /// whose task reads have no origin summary
    /// (OriginFixtureTests.readsCarryTheOrigins) and no contacts or links
    /// (ContactFixtureTests.readsCarryContactsAndLinks).
    private static let readAsOptional: Set<String> = [
        "HelloResult.features", "Limits.max_notification_changes", "Task.organization_assignment",
        "TaskSummary.organization_assignment", "Organization.personal_sources_allowed",
        "TaskDetail.organization_assignment", "TaskDetail.origin_summary", "TaskDetail.contacts", "TaskDetail.links",
    ]

    /// An object in a fixture, where it is and the schema type it has.
    private struct Node {
        let path: [Any]
        let schemaType: String
        let object: [String: Any]
    }

    /// Every object in value that the schema describes, value first.
    private func objects(in value: Any, of schemaType: String, at path: [Any]) -> [Node] {
        guard let object = value as? [String: Any] else { return [] }
        var found = [Node(path: path, schemaType: schemaType, object: object)]
        let properties = defs[schemaType]?["properties"] as? [String: [String: Any]] ?? [:]
        for (member, child) in object.sorted(by: { $0.key < $1.key }) {
            guard let property = properties[member] else { continue }
            if let reference = Self.reference(property) {
                found += objects(in: child, of: reference, at: path + [member])
            } else if let items = property["items"] as? [String: Any], let reference = Self.reference(items),
                let elements = child as? [Any]
            {
                for (index, element) in elements.enumerated() {
                    found += objects(in: element, of: reference, at: path + [member, index])
                }
            }
        }
        return found
    }

    /// The schema type a property refers to, itself or as one of its
    /// choices.
    private static func reference(_ property: [String: Any]) -> String? {
        let choices = [property] + (property["oneOf"] as? [[String: Any]] ?? [])
        return choices.lazy.compactMap { ($0["$ref"] as? String)?.split(separator: "/").last.map(String.init) }.first
    }

    /// Whether a property takes null, which a required member may then be.
    private static func isNullable(_ property: [String: Any]?) -> Bool {
        guard let property else { return false }
        if let types = property["type"] as? [String], types.contains("null") { return true }
        return (property["oneOf"] as? [[String: Any]] ?? []).contains { $0["type"] as? String == "null" }
    }

    /// root with the member of the object at path left out.
    private static func removing(_ member: String, at path: [Any], from root: Any) -> Any {
        guard let step = path.first else {
            var object = root as? [String: Any] ?? [:]
            object[member] = nil
            return object
        }
        let rest = Array(path.dropFirst())
        if let key = step as? String, var object = root as? [String: Any], let child = object[key] {
            object[key] = removing(member, at: rest, from: child)
            return object
        }
        if let index = step as? Int, var array = root as? [Any], array.indices.contains(index) {
            array[index] = removing(member, at: rest, from: array[index])
            return array
        }
        return root
    }

    @Test func enumsMatch() throws {
        let enums: [(String, [String])] = [
            ("Status", IPC.TaskStatus.allCases.map(\.rawValue)),
            ("ActiveStatus", IPC.TaskStatus.active.map(\.rawValue)),
            ("Urgency", IPC.Urgency.allCases.map(\.rawValue)),
            ("ListScope", IPC.ListScope.allCases.map(\.rawValue)),
            ("Outcome", IPC.Outcome.allCases.map(\.rawValue)),
            ("ReminderState", IPC.ReminderState.known.map(\.rawValue)),
            ("OccurrenceState", IPC.OccurrenceState.known.map(\.rawValue)),
            ("StaleState", IPC.StaleState.known.map(\.rawValue)),
            ("DeadlineKind", IPC.DeadlineKind.allCases.map(\.rawValue)),
            ("ChangeOp", IPC.ChangeOp.known.map(\.rawValue)),
            ("State", IPC.ServerState.allCases.map(\.rawValue)),
            ("ActorKind", IPC.ActorKind.allCases.map(\.rawValue)),
            ("Scope", IPC.Scope.allCases.map(\.rawValue)),
            ("WorkspaceKind", IPC.WorkspaceKind.allCases.map(\.rawValue)),
            ("RefusalReason", IPC.RefusalReason.allCases.map(\.rawValue)),
            ("Code", IPC.ErrorCode.known.map(\.rawValue)),
            ("OrganizationAssignment", IPC.OrganizationAssignment.allCases.map(\.rawValue)),
            ("OriginScope", IPC.OriginScope.allCases.map(\.rawValue)),
            ("ListOrder", IPC.ListOrder.allCases.map(\.rawValue)),
            ("SearchField", IPC.SearchField.allCases.map(\.rawValue)),
            ("ContextKind", IPC.ContextKind.allCases.map(\.rawValue)),
            ("ClientKind", IPC.ClientKind.allCases.map(\.rawValue)),
            ("ContactMethodKind", IPC.ContactMethodKind.allCases.map(\.rawValue)),
            ("ContactRole", IPC.ContactRole.allCases.map(\.rawValue)),
            ("LinkKind", IPC.LinkKind.allCases.map(\.rawValue)),
        ]
        for (name, swift) in enums {
            let schema = try #require(values(name), "the schema has no enum \(name)")
            #expect(Set(swift) == Set(schema), "\(name): Swift \(swift) against schema \(schema)")
        }
    }

    @Test func limitsAndVersionsMatch() throws {
        let meta = try #require(schema["x-taskline"] as? [String: Any])
        #expect(meta["max_frame_bytes"] as? Int == IPC.maxFrameBytes)
        let api = try #require(meta["api"] as? [String: [String: Int]])
        #expect(api["min"] == ["major": IPC.supported.min.major, "minor": IPC.supported.min.minor])
        #expect(api["max"] == ["major": IPC.supported.max.major, "minor": IPC.supported.max.minor])
        let request = try #require(defs["Request"]?["properties"] as? [String: [String: Any]])
        #expect(request["timeout_ms"]?["maximum"] as? Int == Int(IPC.maxTimeout.components.seconds * 1000))
        let methods = try #require(meta["methods"] as? [String: Any])
        for method in IPC.Method.allCases {
            #expect(methods[method.rawValue] != nil, "the schema has no method \(method.rawValue)")
        }
    }
}
