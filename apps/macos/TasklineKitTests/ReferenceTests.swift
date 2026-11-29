import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// A task's links and contacts through the store: each change shows at
/// once, waits in the outbox with its key and an ID the app chose, and
/// the read after it agrees.
@MainActor
@Suite("Links and contacts")
struct ReferenceTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
        core.offerReferences()
    }

    private func started(reading id: String) async -> TaskStore {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        store.loadDetails(id)
        await eventually("the task was not read") { store.references(of: id) != nil }
        return store
    }

    @Test func aLinkIsAddedRelabeledAndRemoved() async throws {
        let id = core.external(title: "Renew the passport")
        let store = await started(reading: id)
        let link = try #require(store.addLink(to: id, target: " https://example.com/form ", label: "Form").id)
        #expect(store.references(of: id)?.links.map(\.target) == ["https://example.com/form"])
        #expect(store.references(of: id)?.links.first?.id == link)
        await eventually { store.pendingCount == 0 }
        #expect(core.links[id]?.map(\.id) == [link])
        #expect(core.links[id]?.first?.label == "Form")
        #expect(core.calls(.tasksAddLink).count == 1)

        #expect(store.setLabel("", ofLink: link, of: id) == .queued(id: link))
        #expect(store.references(of: id)?.links.first?.label == nil, "an empty label shows the address at once")
        await eventually { store.pendingCount == 0 }
        #expect(core.links[id]?.first?.label == nil)
        #expect(store.setLabel("", ofLink: link, of: id) == .unchanged)

        #expect(store.removeLink(link, of: id) == .queued(id: link))
        #expect(store.references(of: id)?.links.isEmpty == true)
        await eventually { store.pendingCount == 0 }
        #expect(core.links[id]?.isEmpty == true)
        #expect(store.references(of: id)?.links.isEmpty == true)
        #expect(store.removeLink(link, of: id) == .unavailable)
        await store.prepareForQuit()
    }

    /// The store refuses what the core would, before anything is queued.
    @Test func aLinkTheCoreWouldRefuseIsNotQueued() async throws {
        let id = core.external(title: "Plan the trip")
        let store = await started(reading: id)
        #expect(store.addLink(to: id, target: "  ") == .invalid(.empty))
        #expect(store.addLink(to: id, target: "ftp://example.com") == .invalid(.invalidCharacter))
        #expect(store.addLink(to: id, target: "https://user:secret@example.com") == .invalid(.invalidCharacter))
        let long = "https://example.com/" + String(repeating: "a", count: 2048)
        #expect(store.addLink(to: id, target: long) == .invalid(.tooLong(count: long.count, limit: 2048)))
        #expect(store.addLink(to: id, target: "https://example.com", label: "a\u{7}b") == .invalid(.invalidCharacter))
        #expect(store.addLink(to: "missing", target: "https://example.com") == .unavailable)
        #expect(store.addLink(to: id, target: "https://example.com").id != nil)
        #expect(store.addLink(to: id, target: "https://example.com") == .unchanged)
        await eventually { store.pendingCount == 0 }
        #expect(core.calls(.tasksAddLink).count == 1)
        await store.prepareForQuit()
    }

    /// A removed link comes back in its place under a new ID.
    @Test func aRemovedLinkComesBackInItsPlace() async throws {
        let id = core.external(title: "Compare offers")
        let store = await started(reading: id)
        let first = try #require(store.addLink(to: id, target: "https://a.example").id)
        store.addLink(to: id, target: "https://b.example")
        await eventually { store.pendingCount == 0 }
        let removed = try #require(store.references(of: id)?.links.first)
        store.removeLink(first, of: id)
        let again = try #require(store.restoreLink(removed, to: id, at: 0).id)
        #expect(again != first)
        #expect(store.references(of: id)?.links.map(\.target) == ["https://a.example", "https://b.example"])
        await eventually { store.pendingCount == 0 }
        #expect(core.links[id]?.map(\.target) == ["https://a.example", "https://b.example"])
        await store.prepareForQuit()
    }

    /// A name the workspace knows relates that contact; a new one creates
    /// the contact first, and its name shows before the core answers.
    @Test func aContactIsRelatedByName() async throws {
        let ada = core.externalContact("Ada Lovelace")
        let id = core.external(title: "Review the draft")
        let store = await started(reading: id)
        await eventually("the contacts did not load") { store.contactRows.map(\.id) == [ada] }

        let known = try #require(store.addContact(named: "ada lovelace", role: .requester, to: id).id)
        let new = try #require(store.addContact(named: "Grace Hopper", role: .assignee, to: id).id)
        #expect(store.references(of: id)?.contacts.map(\.displayName) == ["Ada Lovelace", "Grace Hopper"])
        await eventually { store.pendingCount == 0 }
        #expect(core.calls(.contactsCreate).count == 1)
        #expect(core.relations[id]?.map(\.id) == [known, new])
        #expect(core.relations[id]?.first?.contactID == ada)
        #expect(store.contactRows.map(\.displayName) == ["Ada Lovelace", "Grace Hopper"])
        #expect(store.addContact(named: " ", role: .assignee, to: id) == .invalid(.empty))
        #expect(store.addContact(named: "Ada Lovelace", role: .requester, to: id) == .unchanged)
        await store.prepareForQuit()
    }

    /// Another role relates the contact again in the same place.
    @Test func aContactGetsAnotherRoleAndIsRemoved() async throws {
        core.externalContact("Ada Lovelace")
        core.externalContact("Grace Hopper")
        let id = core.external(title: "Prepare the talk")
        let store = await started(reading: id)
        await eventually { store.contactRows.count == 2 }
        let ada = try #require(store.addContact(named: "Ada Lovelace", role: .requester, to: id).id)
        store.addContact(named: "Grace Hopper", role: .collaborator, to: id)
        await eventually { store.pendingCount == 0 }

        let assignee = try #require(store.setRole(.assignee, ofContact: ada, of: id).id)
        #expect(store.references(of: id)?.contacts.map(\.role) == [.assignee, .collaborator])
        await eventually { store.pendingCount == 0 }
        #expect(core.relations[id]?.map(\.id).first == assignee)
        #expect(core.relations[id]?.map(\.role) == [.assignee, .collaborator])
        #expect(store.setRole(.assignee, ofContact: assignee, of: id) == .unchanged)

        #expect(store.removeContact(assignee, of: id) == .queued(id: assignee))
        await eventually { store.pendingCount == 0 }
        #expect(core.relations[id]?.map(\.displayName) == ["Grace Hopper"])
        #expect(core.workspaceContacts.count == 2, "the contact stays in the workspace")
        await store.prepareForQuit()
    }

    /// A change left in the outbox on disk, as a quit while the core was
    /// away leaves it, is sent at the next start with its key and its ID.
    @Test func aQueuedChangeOnDiskIsSentWithItsID() async throws {
        let id = core.external(title: "Offline")
        let link = UUID().uuidString.lowercased()
        let params = IPC.AddTaskLinkParams(
            workspaceID: "", idempotencyKey: UUID().uuidString.lowercased(), taskID: id, id: link,
            kind: .externalURL, target: "https://example.com")
        var saved = AppState()
        saved.outbox.append(
            PendingMutation(id: params.idempotencyKey, kind: .reference(.addLink(params)), queuedAt: Date()))
        try stateStore.save(saved)
        #expect(stateStore.load().outbox.first?.kind == .reference(.addLink(params)))
        let store = await started(reading: id)
        await eventually { store.pendingCount == 0 }
        #expect(core.links[id]?.map(\.id) == [link])
        #expect(store.references(of: id)?.links.map(\.id) == [link])
        await store.prepareForQuit()
    }

    /// The parameters the store sends have the members the schema names.
    @Test func theParametersMatchTheSchema() throws {
        let data = try Data(contentsOf: TestBundle.url("protocol.schema.json"))
        let schema = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        let defs = try #require(schema["$defs"] as? [String: [String: Any]])
        func keys<K: CodingKey & CaseIterable>(_: K.Type) -> Set<String> { Set(K.allCases.map(\.stringValue)) }
        let types: [(String, Set<String>)] = [
            ("AddTaskLinkParams", keys(IPC.AddTaskLinkParams.CodingKeys.self)),
            ("UpdateTaskLinkParams", keys(IPC.UpdateTaskLinkParams.CodingKeys.self)),
            ("AddTaskContactParams", keys(IPC.AddTaskContactParams.CodingKeys.self)),
            ("RemoveTaskRelationParams", keys(IPC.RemoveTaskRelationParams.CodingKeys.self)),
            ("ContactMethodSpec", keys(IPC.ContactMethodSpec.CodingKeys.self)),
            ("CreateContactParams", keys(IPC.CreateContactParams.CodingKeys.self)),
            ("ListContactsParams", keys(IPC.ListContactsParams.CodingKeys.self)),
        ]
        for (name, swift) in types {
            let members = try #require(defs[name]?["properties"] as? [String: Any], "the schema has no \(name)")
            #expect(swift == Set(members.keys), "\(name): Swift \(swift.sorted()) against \(members.keys.sorted())")
        }
    }
}
