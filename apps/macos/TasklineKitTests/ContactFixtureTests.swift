import Foundation
import Testing

@testable import TasklineKit

/// The golden messages of contacts and of a task's contacts and links.
@Suite("Contact messages")
struct ContactFixtureTests {
    private static func fixture(_ name: String) throws -> Data {
        try #require(Fixture.all.first { $0.testDescription == name }).data
    }

    /// A task read carries its contacts and links in order, a source
    /// reference with its source origin and a reference to a deleted task
    /// marked as such. A read without them, as an older
    /// helper sends it, still decodes, and a read without contacts or links
    /// carries empty lists.
    @Test func readsCarryContactsAndLinks() throws {
        let read = try JSONDecoder().decode(IPC.TaskDetail.self, from: Self.fixture("TaskDetail/relations"))
        #expect(
            read.contacts == [
                IPC.TaskContact(
                    id: "9e8d7c6b-5a49-4382-b716-05f4e3d2c1b0", contactID: "8c7b6a59-4837-4261-a5f4-e3d2c1b0a998",
                    displayName: "Ada Lovelace", role: .requester)
            ])
        let links = try #require(read.links)
        #expect(links.map(\.kind) == [.externalURL, .sourceReference, .taskReference])
        #expect(links[0].target == "https://example.com/passport")
        #expect(links[0].label == "Appointment form")
        #expect(links[0].sourceOriginID == nil)
        #expect(links[1].label == nil)
        #expect(links[1].sourceOriginID == "3d2c1b0a-9f8e-4d7c-a6b5-4c3b2a190807")
        #expect(links[1].createdAt.text == "2026-11-27T09:06:00.123456Z")
        #expect(links.map(\.targetDeleted) == [nil, nil, true])
        #expect(links[2].target == "3c2b1a09-8f7e-4d6c-9b5a-4e3d2c1b0a9f")

        let plain = try JSONDecoder().decode(IPC.TaskDetail.self, from: Self.fixture("TaskDetail/mixed"))
        #expect(plain.contacts?.isEmpty == true)
        #expect(plain.links?.isEmpty == true)

        let older = try FixtureTests.decode(IPC.TaskDetail.self, from: Self.fixture("TaskDetail/relations")) { object in
            object["contacts"] = nil
            object["links"] = nil
        }
        #expect(older.contacts == nil)
        #expect(older.links == nil)
        #expect(older.task == read.task)
    }

    /// contacts.get answers with the whole contact, its methods in order;
    /// a contact without an organization name, a note or methods leaves
    /// the first two out and has an empty list.
    @Test func contactsCarryTheirMethods() throws {
        let full = try JSONDecoder().decode(IPC.Contact.self, from: Self.fixture("Contact/full"))
        #expect(full.displayName == "Ada Lovelace")
        #expect(full.organizationName == "Acme")
        #expect(full.note == "Prefers mornings.")
        #expect(
            full.methods == [
                IPC.ContactMethod(id: "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5e", kind: .email, value: "ada@example.com")
            ])

        let minimal = try JSONDecoder().decode(IPC.Contact.self, from: Self.fixture("Contact/minimal"))
        #expect(minimal.organizationName == nil)
        #expect(minimal.note == nil)
        #expect(minimal.methods.isEmpty)
        #expect(minimal.revision == 3)
    }

    @Test func aContactDraftKeepsTheObservedRevisionAndUneditedFields() throws {
        let original = try JSONDecoder().decode(IPC.Contact.self, from: Self.fixture("Contact/full"))
        var draft = ContactDraft(original)
        #expect(!draft.isChanged)
        draft.organizationName = ""
        draft.note = "Available Fridays."
        draft.addMethod()
        draft.methods[1].value = "other@example.com"

        let key = "11111111-2222-4333-8444-555555555555"
        let update = draft.request(key: key)
        #expect(update.expectedRevision == original.revision)
        #expect(update.displayName == .absent)
        #expect(update.organizationName == .null)
        #expect(update.note == .set("Available Fridays."))
        #expect(draft.methods.first?.id == original.methods.first?.id)
        #expect(draft.methods.last?.id != nil)

        let encoded = try JSONEncoder.ipc.encode(update)
        let json = try JSONDecoder().decode([String: JSONValue].self, from: encoded)
        #expect(json["display_name"] == nil)
        #expect(json["organization_name"] == .null)
        #expect(json["idempotency_key"] == .string(key))
    }

    /// contacts.list answers with summaries by name; an empty workspace
    /// answers with an empty list.
    @Test func listsCarrySummaries() throws {
        let two = try JSONDecoder().decode(IPC.ListContactsResult.self, from: Self.fixture("ListContactsResult/two"))
        #expect(two.contacts.map(\.displayName) == ["Ada Lovelace", "Grace Hopper"])
        #expect(two.contacts[1].revision == 4)
        let empty = try Self.fixture("ListContactsResult/empty")
        #expect(try JSONDecoder().decode(IPC.ListContactsResult.self, from: empty).contacts.isEmpty)
    }

    /// A contact command's result carries the contact it left, and a
    /// revision conflict on a contact carries the stored one. A result
    /// without the member, as an older helper sends it, still decodes.
    @Test func resultsAndConflictsCarryTheContact() throws {
        let result = try JSONDecoder().decode(IPC.MutationResult.self, from: Self.fixture("MutationResult/contact"))
        #expect(result.command == "contacts.create")
        #expect(result.contact?.displayName == "Ada Lovelace")
        #expect(result.task == nil)
        let older = try JSONDecoder().decode(IPC.MutationResult.self, from: Self.fixture("MutationResult/applied"))
        #expect(older.contact == nil)

        let response = try JSONDecoder().decode(
            IPC.Response<JSONValue>.self, from: Self.fixture("Response/revision-conflict-contact"))
        let data = try #require(response.error?.data)
        #expect(data.code == .revisionConflict)
        #expect(data.currentContact?.revision == 2)
        #expect(data.currentContact?.displayName == "Ada King")
        #expect(data.current == nil)
    }
}
