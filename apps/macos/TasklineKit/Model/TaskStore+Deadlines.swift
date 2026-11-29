import Foundation

/// A question the person answers before a datetime deadline is saved: which
/// of the two instants of a local time a clock change repeats they mean, or
/// whether to use the first time after one a clock change skips. The answer
/// is sent as the instant `at`, so the core does not ask again.
public struct DeadlineQuestion: Hashable, Sendable {
    public enum Kind: Hashable, Sendable {
        /// The clocks go back over the time, so it happens twice.
        case repeated
        /// The clocks skip the time, so it does not happen.
        case skipped
    }

    public var kind: Kind
    /// The time as the person set it.
    public var local: WallTime
    /// The deadline's zone, a name in the tz database.
    public var timeZone: String
    /// Both instants, earliest first, or the first instant after the gap.
    public var candidates: [Timestamp]

    public init(kind: Kind, local: WallTime, timeZone: String, candidates: [Timestamp]) {
        self.kind = kind
        self.local = local
        self.timeZone = timeZone
        self.candidates = candidates
    }

    /// The deadline that saves a candidate: its instant in UTC, whatever
    /// offset the core wrote it with, and the zone.
    public func answer(_ candidate: Timestamp) -> IPC.DeadlineSpec {
        IPC.DeadlineSpec(kind: .datetime, at: Timestamp(candidate.date).text, timeZone: timeZone)
    }
}

extension IPC.Deadline {
    /// The spec that sets this deadline again exactly: the date, or the
    /// instant as the core stored it, with the zone. Never a local time, so
    /// an Undo needs no question and lands on the same instant.
    public var spec: IPC.DeadlineSpec {
        switch kind {
        case .noDeadline: IPC.DeadlineSpec(kind: .noDeadline)
        case .date: IPC.DeadlineSpec(kind: .date, date: date, timeZone: timeZone)
        case .datetime: IPC.DeadlineSpec(kind: .datetime, at: at?.text, timeZone: timeZone)
        }
    }

    /// The spec that moves this deadline to another zone. A date keeps its
    /// day. A datetime keeps the time its clock shows and is sent as that
    /// local time in the new zone, so a clock change there asks first; in a
    /// zone this Mac does not know, its clock is unknown, so it keeps its
    /// instant.
    public func moved(to zone: String) -> IPC.DeadlineSpec {
        switch kind {
        case .noDeadline:
            return spec
        case .date:
            return IPC.DeadlineSpec(kind: .date, date: date, timeZone: zone)
        case .datetime:
            guard let at, let old = timeZone.flatMap(TimeZone.init(identifier:)) else {
                return IPC.DeadlineSpec(kind: .datetime, at: at?.text, timeZone: zone)
            }
            return IPC.DeadlineSpec(kind: .datetime, local: WallTime(at.date, in: old).localText, timeZone: zone)
        }
    }

    /// Whether this Mac knows the deadline's zone. Without it, the app
    /// cannot tell what the deadline's clock shows, and the editor keeps
    /// the deadline as it is until the person picks a zone.
    public var hasKnownTimeZone: Bool { timeZone.flatMap(TimeZone.init(identifier:)) != nil }

    /// Whether other names the same deadline: the kind, the day or the
    /// instant, and the zone.
    func isSame(as other: Self) -> Bool {
        kind == other.kind && date == other.date && at?.date == other.at?.date && timeZone == other.timeZone
    }
}

extension TaskStore {
    /// Whether two edits set the same value. Two deadlines are the same
    /// when they name the same day or instant in the same zone: the core
    /// may write an instant as 08:00:00Z that the app wrote as 08:00:00.000Z.
    static func setSameValue(_ first: TaskEdit, _ second: TaskEdit) -> Bool {
        guard case .deadline(let one) = first, case .deadline(let other) = second,
            case .valid(let oneDeadline, _) = DeadlineCheck(one),
            case .valid(let otherDeadline, _) = DeadlineCheck(other)
        else { return first == second }
        return oneDeadline.isSame(as: otherDeadline)
    }
}

/// What a deadline spec sets, checked as the core checks it
/// (docs/api-and-mcp.md, "Deadlines"), with the overdue instant the core
/// will derive.
enum DeadlineCheck: Equatable {
    case valid(IPC.Deadline, overdueAt: Timestamp?)
    case invalid(FieldProblem)
    case needsChoice(DeadlineQuestion)

    /// Why the core would refuse the deadline; nil when it would take it
    /// or a question comes first.
    var problem: FieldProblem? {
        if case .invalid(let problem) = self { return problem }
        return nil
    }

    /// Instants a deadline may name: from 1900-01-01T00:00Z, and before
    /// 10000-01-01T00:00Z.
    static let first = Date(timeIntervalSince1970: -2_208_988_800)
    static let end = Date(timeIntervalSince1970: 253_402_300_800)

    /// A date or an instant in a zone this Mac does not know is taken as it
    /// is, since an Undo sends the deadline the core stored. A local time
    /// there is refused: the app cannot tell which instant it names.
    init(_ spec: IPC.DeadlineSpec) {
        let zone = spec.timeZone.flatMap(TimeZone.init(identifier:))
        switch spec.kind {
        case .noDeadline:
            self = .valid(.unset, overdueAt: nil)
        case .date:
            guard let name = spec.timeZone else {
                self = .invalid(.missingTimeZone)
                return
            }
            guard let text = spec.date, let day = WallTime(date: text), day.isInDeadlineRange else {
                self = .invalid(.outOfRange)
                return
            }
            let end = zone.map { day.nextMidnight.firstInstant(in: $0) }
            guard end.map({ $0 < Self.end }) ?? true else {
                self = .invalid(.outOfRange)
                return
            }
            let deadline = IPC.Deadline(kind: .date, date: day.dateText, timeZone: name)
            self = .valid(deadline, overdueAt: end.map(Timestamp.init))
        case .datetime:
            self = Self.datetime(spec, zone: zone)
        }
    }

    private static func datetime(_ spec: IPC.DeadlineSpec, zone: TimeZone?) -> Self {
        guard let name = spec.timeZone else { return .invalid(.missingTimeZone) }
        if let text = spec.at {
            guard let at = try? Timestamp(text: text), at.date >= first, at.date < end else {
                return .invalid(.outOfRange)
            }
            return .valid(IPC.Deadline(kind: .datetime, at: at, timeZone: name), overdueAt: at)
        }
        guard let local = spec.local.flatMap(WallTime.init(local:)), local.isInDeadlineRange else {
            return .invalid(.outOfRange)
        }
        guard let zone else { return .invalid(.unknownTimeZone) }
        switch local.resolve(in: zone) {
        case .exact(let instant):
            guard instant >= first, instant < end else { return .invalid(.outOfRange) }
            let at = Timestamp(instant)
            return .valid(IPC.Deadline(kind: .datetime, at: at, timeZone: name), overdueAt: at)
        case .repeated(let instants):
            let candidates = instants.map(Timestamp.init)
            return .needsChoice(DeadlineQuestion(kind: .repeated, local: local, timeZone: name, candidates: candidates))
        case .skipped(let next):
            return .needsChoice(
                DeadlineQuestion(kind: .skipped, local: local, timeZone: name, candidates: [Timestamp(next)]))
        }
    }
}

// Deadlines: a date or a time in a zone, and the questions a clock change
// raises before one is saved.
extension TaskStore {
    /// The question a deadline of the task waits on: one the app asked
    /// before saving, or one the core raised when its tz data saw a clock
    /// change where this Mac's did not.
    public func deadlineQuestion(of id: String) -> DeadlineQuestion? { deadlineQuestions[id] }

    /// Leaves the deadline as it is; nothing was queued for the question.
    public func dismissDeadlineQuestion(of id: String) {
        deadlineQuestions[id] = nil
    }

    /// Closes the question a task waits on when its deadline changed
    /// elsewhere meanwhile, since an answer would replace that change
    /// unseen. The time the person set waits in the banner, which asks the
    /// question again when they apply it.
    func deadlineChangedElsewhere(_ id: String, question: DeadlineQuestion, title: String) {
        deadlineQuestions[id] = nil
        let spec = IPC.DeadlineSpec(kind: .datetime, local: question.local.localText, timeZone: question.timeZone)
        keepConflicted([.deadline(spec)], of: id)
        notices.append(Notice(id: UUID(), kind: .changedElsewhere(title: title)))
    }

    /// What a deadline edit did before it is queued.
    enum DeadlineChange {
        /// The deadline changed; the edit sets the old one back.
        case changed(undo: TaskEdit)
        /// Nothing changed, for the reason the result gives.
        case kept(EditResult)
    }

    /// Sets the deadline of task to spec, as the core will: the date and
    /// zone with the end of that day, or the instant. A local time a clock
    /// change repeats or skips is a question first, with nothing changed.
    func changeDeadline(
        _ task: inout IPC.TaskSummary, _ params: inout IPC.UpdateTaskParams, to spec: IPC.DeadlineSpec
    ) -> DeadlineChange {
        switch DeadlineCheck(spec) {
        case .invalid(let problem):
            return .kept(.invalid(problem))
        case .needsChoice(let question):
            deadlineQuestions[task.id] = question
            return .kept(.needsChoice(question))
        case .valid(let deadline, let overdueAt):
            guard !deadline.isSame(as: task.deadline) else { return .kept(.unchanged) }
            let undo = TaskEdit.deadline(task.deadline.spec)
            deadlineQuestions[task.id] = nil
            task.deadline = deadline
            task.overdueAt = overdueAt
            params.deadline = .set(spec)
            return .changed(undo: undo)
        }
    }

    /// Shows the deadline an unsent update sets.
    static func applyPendingDeadline(_ patch: IPC.Patch<IPC.DeadlineSpec>, to task: inout IPC.TaskSummary) {
        switch patch {
        case .set(let spec):
            guard case .valid(let deadline, let overdueAt) = DeadlineCheck(spec) else { return }
            task.deadline = deadline
            task.overdueAt = overdueAt
        case .null:
            task.deadline = .unset
            task.overdueAt = nil
        case .absent:
            break
        }
    }

    /// The question of a local time the core refused because a clock change
    /// repeats or skips it, with the instants the core offers.
    static func deadlineQuestion(_ entry: PendingMutation, _ refusal: Refusal) -> DeadlineQuestion? {
        guard refusal.code == .validationFailed, case .update(let params) = entry.kind,
            case .set(let spec) = params.deadline, let local = spec.local.flatMap(WallTime.init(local:)),
            let zone = spec.timeZone, let field = refusal.fields.first(where: { $0.field == "deadline.local" }),
            let candidates = field.candidates, !candidates.isEmpty
        else { return nil }
        switch field.reason {
        case "ambiguous_time":
            return DeadlineQuestion(kind: .repeated, local: local, timeZone: zone, candidates: candidates)
        case "nonexistent_time":
            return DeadlineQuestion(kind: .skipped, local: local, timeZone: zone, candidates: candidates)
        default:
            return nil
        }
    }
}
