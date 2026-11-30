import Foundation

/// The values in a contact editor and the revision they were read from.
public struct ContactDraft: Hashable, Sendable {
    public var displayName: String
    public var organizationName: String
    public var note: String
    public var methods: [IPC.ContactMethodSpec]
    private let original: IPC.Contact

    public init(_ contact: IPC.Contact) {
        original = contact
        displayName = contact.displayName
        organizationName = contact.organizationName ?? ""
        note = contact.note ?? ""
        methods = Self.methods(of: contact)
    }

    public var isChanged: Bool {
        displayName != original.displayName || organizationName != (original.organizationName ?? "")
            || note != (original.note ?? "") || methods != Self.methods(of: original)
    }

    public mutating func addMethod() {
        methods.append(IPC.ContactMethodSpec(id: UUID().uuidString.lowercased(), kind: .email, value: ""))
    }

    public static let maxMethods = 10

    func request(key: String) -> IPC.UpdateContactParams {
        IPC.UpdateContactParams(
            workspaceID: original.workspaceID, idempotencyKey: key, id: original.id,
            expectedRevision: original.revision,
            displayName: displayName == original.displayName ? .absent : .set(displayName),
            organizationName: Self.change(organizationName, from: original.organizationName),
            note: Self.change(note, from: original.note),
            methods: methods == Self.methods(of: original) ? .absent : .set(methods))
    }

    private static func methods(of contact: IPC.Contact) -> [IPC.ContactMethodSpec] {
        contact.methods.map { IPC.ContactMethodSpec(id: $0.id, kind: $0.kind, value: $0.value) }
    }

    private static func change(_ value: String, from original: String?) -> IPC.Patch<String> {
        if value == (original ?? "") { return .absent }
        if value.isEmpty { return .null }
        return .set(value)
    }
}

public enum ContactEditorError: Error {
    case unavailable
}

extension TaskStore {
    /// Loads the current contact from the helper before opening an editor.
    public func readContact(_ id: String) async throws -> IPC.Contact {
        guard let session else { throw ContactEditorError.unavailable }
        return try await session.call(
            .contactsGet, IPC.GetContactParams(workspaceID: try workspace(session), id: id),
            as: IPC.Contact.self, timeout: IPC.defaultTimeout)
    }

    /// Saves the fields that changed, at the revision visible in the form.
    /// The editor reuses the key when retrying this same draft.
    public func saveContact(_ draft: ContactDraft, key: String) async throws -> IPC.Contact {
        let params = draft.request(key: key)
        guard let session, try workspace(session) == params.workspaceID else { throw ContactEditorError.unavailable }
        let result = try await session.call(
            .contactsUpdate, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        guard let contact = result.contact else { return try await readContact(params.id) }
        if self.session === session {
            updateContactSummary(contact)
        }
        return contact
    }
}
