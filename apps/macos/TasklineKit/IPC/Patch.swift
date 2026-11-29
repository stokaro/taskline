import Foundation

extension IPC {
    /// A member of an update: absent keeps the field, null clears it and a
    /// value sets it (docs/architecture.md §4).
    public enum Patch<Value: Codable & Hashable & Sendable>: Hashable, Sendable {
        case absent
        case null
        case set(Value)
    }
}

extension KeyedDecodingContainer {
    /// Reads a patch member: absent, null or a value.
    func decodePatch<Value>(forKey key: Key) throws -> IPC.Patch<Value> {
        guard contains(key) else { return .absent }
        if try decodeNil(forKey: key) { return .null }
        return .set(try decode(Value.self, forKey: key))
    }
}

extension KeyedEncodingContainer {
    /// Writes a patch member: nothing when absent, null or the value.
    mutating func encodePatch<Value>(_ patch: IPC.Patch<Value>, forKey key: Key) throws {
        switch patch {
        case .absent: break
        case .null: try encodeNil(forKey: key)
        case .set(let value): try encode(value, forKey: key)
        }
    }
}
