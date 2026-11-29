import Foundation
import Observation

/// The inline field of Park (docs/ux.md §4): it starts with the note as
/// it is, saves on Return at the revision it started from, and never
/// replaces a note that changed elsewhere meanwhile. Such a conflict shows
/// both versions until the user keeps the stored one or saves theirs.
@MainActor
@Observable
public final class ParkEditor {
    public enum Phase: Hashable, Sendable {
        case editing
        case saving
        /// The note changed elsewhere while the user typed; stored is the
        /// note now, draft still holds theirs.
        case conflict(stored: String)
        case saved
        case failed(ContextFailure)
    }

    /// Saves a note at a revision, as ``TaskStore/park(_:note:expectedRevision:)``.
    public typealias Park = @MainActor (ContextRef, String, Int64) async -> ParkOutcome

    public let ref: ContextRef
    public var draft: String
    /// The note the typing started from, or the stored one after a
    /// conflict.
    public private(set) var base: String
    /// The revision the next save expects.
    public private(set) var revision: Int64
    public private(set) var phase: Phase = .editing

    public init(ref: ContextRef, note: String, revision: Int64) {
        self.ref = ref
        draft = note
        base = note
        self.revision = revision
    }

    /// Why the core would refuse the draft, or nil.
    public var problem: FieldProblem? { BodyCheck.problem(draft, limit: TaskStore.resumeNoteLimit) }

    /// Return: saves the draft. A conflict whose stored note is still the
    /// one the typing started from changed other fields only, so the draft
    /// is saved again at the new revision; one whose stored note is the
    /// draft was saved already, as after a lost reply.
    public func save(with park: Park) async {
        guard phase != .saving, problem == nil else { return }
        phase = .saving
        await send(park, retries: 1)
    }

    /// Saves the draft over the stored note that a conflict showed.
    public func saveMine(with park: Park) async {
        guard case .conflict = phase else { return }
        phase = .saving
        await send(park, retries: 1)
    }

    /// Keeps the note that a conflict showed and drops the draft.
    public func keepStored() {
        guard case .conflict(let stored) = phase else { return }
        draft = stored
        base = stored
        phase = .saved
    }

    /// Typing again after a failure or a conflict goes back to editing.
    public func edited() {
        switch phase {
        case .failed, .saved: phase = .editing
        case .editing, .saving, .conflict: break
        }
    }

    private func send(_ park: Park, retries: Int) async {
        let note = draft
        switch await park(ref, note, revision) {
        case .saved(let saved):
            revision = saved
            base = note
            phase = .saved
        case .conflict(let stored, let current):
            revision = current
            if stored == note {
                base = stored
                phase = .saved
            } else if stored == base, retries > 0 {
                await send(park, retries: retries - 1)
            } else {
                base = stored
                phase = .conflict(stored: stored)
            }
        case .invalid:
            phase = .editing
        case .failed(let failure):
            phase = .failed(failure)
        }
    }
}

/// Text that fits the menu bar item: the whole text, or as much of its
/// start as fits in maxWidth points with an ellipsis (docs/ux.md §2, "Menu
/// bar text is truncated to a fixed maximum width"). width measures a text
/// in the menu bar's font.
public enum MenuBarText {
    public static let maxWidth = 160.0

    public static func truncated(_ text: String, maxWidth: Double = maxWidth, width: (String) -> Double) -> String {
        let line = text.split(whereSeparator: \.isNewline).joined(separator: " ")
        guard width(line) > maxWidth else { return line }
        let characters = Array(line)
        var low = 0
        var high = characters.count
        while low < high {
            let middle = (low + high + 1) / 2
            if width(Self.shortened(characters, to: middle)) <= maxWidth { low = middle } else { high = middle - 1 }
        }
        return Self.shortened(characters, to: low)
    }

    private static func shortened(_ characters: [Character], to count: Int) -> String {
        String(characters.prefix(count)).trimmingCharacters(in: .whitespaces) + "…"
    }
}
