import SwiftUI
import TasklineKit

/// The inspector's deadline: none, a date, or a date and time, each in a
/// time zone (docs/data-model.md, "Deadline representation"). The kind and
/// the zone save at once. The date and the time save on Return or when the
/// field loses the focus, and Escape puts the saved value back. A zone
/// change keeps the date, or the time on the clock, and then shows how the
/// instant moved in the user's time. A time a clock change repeats or skips
/// is asked about before it is saved, also when the core finds a clock
/// change there that this Mac's tz data does not have.
struct DeadlineEditor: View {
    let task: IPC.TaskSummary
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager
    @State private var draft: Date
    /// The deadline the draft was set over. A save expects it, so a
    /// deadline changed elsewhere meanwhile is not replaced unseen.
    @State private var base: IPC.Deadline
    @State private var problem: FieldProblem?
    /// The instant before and after the last zone change, in the user's time.
    @State private var shift: Shift?
    /// The instant before a zone change that waits on a question.
    @State private var instantBeforeQuestion: Date?
    @State private var choosingZone = false
    @FocusState private var focused: Bool

    init(task: IPC.TaskSummary) {
        self.task = task
        _draft = State(initialValue: Self.shown(task.deadline))
        _base = State(initialValue: task.deadline)
    }

    var body: some View {
        Section {
            // A pop-up button of AppKit: a SwiftUI picker offers no press
            // action to accessibility clients.
            LabeledContent {
                PopUpChoice(
                    label: String(localized: "Deadline"), options: kinds, title: Self.kindTitle, selection: kind,
                    identifier: "inspector.deadline.kind"
                )
                .fixedSize()
            } label: {
                Text("Deadline").accessibilityHidden(true)
            }
            // On the section, each row would run these and ask the question
            // for itself.
            .onChange(of: task.deadline) { old, new in
                // A change made elsewhere shows unless the person is changing
                // the date; a save then finds it and keeps theirs in the banner.
                if !focused || draft == Self.shown(old) { restore() }
                if new.at?.date != shift?.now { shift = nil }
            }
            .confirmationDialog(
                question.map(Self.title) ?? "", isPresented: questionShown, titleVisibility: .visible,
                presenting: question
            ) { question in
                ForEach(question.candidates, id: \.self) { candidate in
                    Button(Self.choice(candidate, of: question)) { answer(question, with: candidate) }
                }
                Button("Keep Editing", role: .cancel) {
                    store.dismissDeadlineQuestion(of: task.id)
                    instantBeforeQuestion = nil
                    restore()
                }
            } message: { question in
                Text(Self.explanation(question))
            }
            if task.deadline.kind != .noDeadline {
                dateField
                zoneRow
                notes
            }
            if let problem {
                FieldProblemText(problem: problem, field: .deadline)
            }
        }
    }

    private var dateField: some View {
        DatePicker(
            "Due", selection: $draft, in: Self.range,
            displayedComponents: base.kind == .date ? [.date] : [.date, .hourAndMinute]
        )
        .datePickerStyle(.field)
        // The draft shows as a change of the deadline it was set over, which
        // a change made elsewhere does not move while the person types.
        .environment(\.timeZone, base.shownTimeZone)
        .focused($focused)
        .onKeyPress(.return) {
            commit()
            return .handled
        }
        .onExitCommand(perform: restore)
        .onChange(of: focused) { _, isFocused in
            if !isFocused { commit() }
        }
        .onDisappear(perform: commit)
        .disabled(!task.deadline.hasKnownTimeZone)
        .accessibilityIdentifier("inspector.deadline.date")
    }

    @ViewBuilder private var zoneRow: some View {
        LabeledContent("Time Zone") {
            let zone = ZoneName.title(task.deadline.timeZone ?? "")
            Button(zone) { choosingZone = true }
                .popover(isPresented: $choosingZone, arrowEdge: .trailing) {
                    TimeZoneList(selected: task.deadline.timeZone, choose: changeZone)
                }
                .accessibilityLabel(Text("Time Zone"))
                .accessibilityValue(Text(zone))
                .accessibilityIdentifier("inspector.deadline.zone")
        }
        if !task.deadline.hasKnownTimeZone {
            let zone = task.deadline.timeZone ?? ""
            Text("This Mac does not know the time zone “\(zone)”. Choose one to change the deadline.")
                .font(.caption)
                .foregroundStyle(.secondary)
        }
    }

    /// The instant in the user's time, right after a zone change or when
    /// the deadline's zone shows another time, and whether it is overdue
    /// or due today.
    @ViewBuilder private var notes: some View {
        if let shift {
            Text("In your time: \(shift.now.formatted(Self.style)), was \(shift.was.formatted(Self.style)).")
                .font(.caption)
                .accessibilityIdentifier("inspector.deadline.shift")
        } else if task.deadline.kind == .datetime, let at = task.deadline.at?.date,
            task.deadline.shownTimeZone.secondsFromGMT(for: at) != TimeZone.current.secondsFromGMT(for: at)
        {
            Text("In your time: \(at.formatted(Self.style)).")
                .font(.caption)
                .foregroundStyle(.secondary)
        }
        if let overdueAt = task.overdueAt?.date {
            DueNote(overdueAt: overdueAt)
        }
    }

    /// The kinds the pop-up offers. A deadline in a zone this Mac does not
    /// know keeps its kind until the person picks a zone, since the app
    /// cannot tell its day or time there, but it can be removed.
    private var kinds: [IPC.DeadlineKind] {
        guard task.deadline.kind != .noDeadline, !task.deadline.hasKnownTimeZone else {
            return IPC.DeadlineKind.allCases
        }
        return [.noDeadline, task.deadline.kind]
    }

    private static func kindTitle(_ kind: IPC.DeadlineKind) -> String {
        switch kind {
        case .noDeadline: String(localized: "None")
        case .date: String(localized: "Date")
        case .datetime: String(localized: "Date and Time")
        }
    }

    private var kind: Binding<IPC.DeadlineKind> {
        Binding(get: { task.deadline.kind }, set: { change(to: $0) })
    }

    private var question: DeadlineQuestion? { store.deadlineQuestion(of: task.id) }

    private var questionShown: Binding<Bool> {
        Binding(
            get: { question != nil },
            set: { shown in
                if !shown { store.dismissDeadlineQuestion(of: task.id) }
            })
    }

    /// A new deadline is in this Mac's zone. A date keeps the day of the
    /// deadline it replaces, or is today. A date and time is at 9:00 on
    /// that day, or at the next full hour.
    private func change(to kind: IPC.DeadlineKind) {
        // The pop-up reports the item chosen again too; a date and time
        // chosen again would otherwise move to midnight.
        guard kind != task.deadline.kind else { return }
        shift = nil
        let known = task.deadline.hasKnownTimeZone ? task.deadline.timeZone : nil
        let name = known ?? TimeZone.current.identifier
        let zone = TimeZone(identifier: name) ?? .current
        let hadNone = task.deadline.kind == .noDeadline
        let day = WallTime(hadNone ? .now : Self.shown(task.deadline), in: zone).midnight
        switch kind {
        case .noDeadline:
            save(IPC.DeadlineSpec(kind: .noDeadline))
        case .date:
            save(IPC.DeadlineSpec(kind: .date, date: day.dateText, timeZone: name))
        case .datetime:
            var wall = hadNone ? WallTime(.now.addingTimeInterval(3_600), in: zone) : day
            if task.deadline.kind == .date { wall.hour = 9 }
            wall.minute = 0
            wall.second = 0
            save(IPC.DeadlineSpec(kind: .datetime, local: wall.localText, timeZone: name))
        }
    }

    /// Saves the date or the time in the field, as a change of the deadline
    /// the draft was set over: its kind and zone, also when the deadline
    /// changed elsewhere since, so the banner offers what the person
    /// changed. Seconds that another client set are kept until the person
    /// changes the time.
    private func commit() {
        guard base.hasKnownTimeZone, let name = base.timeZone else { return }
        var wall = WallTime(draft, in: base.shownTimeZone)
        switch base.kind {
        case .date where wall.dateText != base.date:
            save(IPC.DeadlineSpec(kind: .date, date: wall.dateText, timeZone: name))
        case .datetime where draft != base.at?.date:
            wall.second = 0
            save(IPC.DeadlineSpec(kind: .datetime, local: wall.localText, timeZone: name))
        default:
            problem = nil
        }
    }

    private func changeZone(to name: String) {
        choosingZone = false
        guard name != task.deadline.timeZone else { return }
        let was = task.deadline.kind == .datetime ? task.deadline.at?.date : nil
        switch save(task.deadline.moved(to: name)) {
        case .queued:
            if let was, let now = store.task(task.id)?.deadline.at?.date { shift = Shift(was: was, now: now) }
        case .needsChoice:
            instantBeforeQuestion = was
        default:
            break
        }
    }

    private func answer(_ question: DeadlineQuestion, with candidate: Timestamp) {
        if case .queued = save(question.answer(candidate)), let was = instantBeforeQuestion {
            shift = Shift(was: was, now: candidate.date)
        }
        instantBeforeQuestion = nil
    }

    /// Saves spec over the deadline the draft was set over: when the
    /// deadline changed elsewhere since, the store keeps the edit for the
    /// banner instead of queuing it.
    @discardableResult
    private func save(_ spec: IPC.DeadlineSpec) -> EditResult {
        let result = model.edit(task.id, .deadline(spec), over: .deadline(base.spec), undoManager: undoManager)
        switch result {
        case .invalid(let found):
            problem = found
        case .unchanged, .changedSince:
            restore()
        case .queued:
            problem = nil
            base = store.task(task.id)?.deadline ?? base
        case .needsChoice, .unavailable:
            problem = nil
        }
        return result
    }

    private func restore() {
        draft = Self.shown(task.deadline)
        base = task.deadline
        problem = nil
    }

    /// What the date field shows: noon of a date's day, so the day is the
    /// same in the field's zone, or a datetime's instant.
    private static func shown(_ deadline: IPC.Deadline) -> Date {
        switch deadline.kind {
        case .noDeadline:
            return .now
        case .date:
            guard var noon = deadline.date.flatMap(WallTime.init(date:)) else { return .now }
            noon.hour = 12
            return noon.firstInstant(in: deadline.shownTimeZone)
        case .datetime:
            return deadline.at?.date ?? .now
        }
    }

    /// The dates the field offers. The store refuses a day outside 1900 to
    /// 9999 in the deadline's zone.
    private static let range =
        Date(timeIntervalSince1970: -2_208_988_800)...Date(timeIntervalSince1970: 253_402_257_600)

    private static let style = Date.FormatStyle(date: .abbreviated, time: .shortened)

    /// The time of a wall clock date, which is kept in UTC.
    private static let clockTime = Date.FormatStyle(date: .omitted, time: .shortened, timeZone: .gmt)

    // MARK: Questions

    private static func title(_ question: DeadlineQuestion) -> String {
        let time = question.local.utcClockDate.formatted(clockTime)
        switch question.kind {
        case .repeated: return String(localized: "\(time) Happens Twice")
        case .skipped: return String(localized: "\(time) Does Not Exist")
        }
    }

    private static func explanation(_ question: DeadlineQuestion) -> String {
        let clock = question.local.utcClockDate
        let day = clock.formatted(Date.FormatStyle(date: .long, time: .omitted, timeZone: .gmt))
        let time = clock.formatted(clockTime)
        let city = ZoneName.city(question.timeZone)
        switch question.kind {
        case .repeated:
            return String(
                localized: "On \(day), the clocks in \(city) go back, so \(time) happens twice. Which one do you mean?")
        case .skipped:
            return String(localized: "On \(day), the clocks in \(city) go forward and skip \(time).")
        }
    }

    /// A candidate as a button: the time with the zone's abbreviation and
    /// offset for a repeated time, or "Use 3:00 AM" after a gap.
    private static func choice(_ candidate: Timestamp, of question: DeadlineQuestion) -> String {
        let zone = TimeZone(identifier: question.timeZone) ?? .gmt
        let time = candidate.date.formatted(Date.FormatStyle(date: .omitted, time: .shortened, timeZone: zone))
        switch question.kind {
        case .skipped:
            return String(localized: "Use \(time)")
        case .repeated:
            let offset = candidate.date.formatted(Date.FormatStyle(timeZone: zone).timeZone(.localizedGMT(.short)))
            let name = candidate.date.formatted(Date.FormatStyle(timeZone: zone).timeZone(.specificName(.short)))
            return name == offset ? "\(time) (\(offset))" : "\(time) \(name) (\(offset))"
        }
    }
}

/// "Overdue" once the deadline has passed, or "Due today" on its last day.
/// The view draws itself again at those two moments, and at no other time.
private struct DueNote: View {
    let overdueAt: Date

    var body: some View {
        TimelineView(.explicit([Self.dueToday(overdueAt), overdueAt])) { _ in
            let now = Date.now
            if overdueAt <= now {
                Label("Overdue", systemImage: "exclamationmark.circle")
                    .foregroundStyle(Color(.alertText))
            } else if now >= Self.dueToday(overdueAt) {
                Label("Due today", systemImage: "clock")
                    .foregroundStyle(Color(.secondaryText))
            }
        }
    }

    /// The start of the last day before the deadline passes: the day it
    /// passes on, or the day before when it passes at midnight.
    static func dueToday(_ overdueAt: Date) -> Date {
        let calendar = Calendar.current
        let day = calendar.startOfDay(for: overdueAt)
        guard day == overdueAt else { return day }
        return calendar.date(byAdding: .day, value: -1, to: day) ?? day
    }
}

/// The instant of a deadline before and after a zone change.
private struct Shift: Equatable {
    var was: Date
    var now: Date
}

/// How a zone's tz database name reads in the interface.
private enum ZoneName {
    /// The name with spaces for underscores: "America/New York".
    static func title(_ name: String) -> String { name.replacing("_", with: " ") }

    /// The last part of the name: "New York".
    static func city(_ name: String) -> String {
        String(name.split(separator: "/").last ?? Substring(name)).replacing("_", with: " ")
    }
}

/// The zones this Mac knows, to search by name.
private struct TimeZoneList: View {
    let selected: String?
    let choose: (String) -> Void
    @State private var search = ""

    var body: some View {
        VStack(spacing: 0) {
            // Return picks the first match, so the list works from the
            // keyboard without Full Keyboard Access.
            TextField("Search", text: $search)
                .textFieldStyle(.roundedBorder)
                .padding(8)
                .onSubmit {
                    // Without a query every zone matches; Return picks none.
                    guard !query.isEmpty else { return }
                    matches.first.map(choose)
                }
                // The placeholder is no label for VoiceOver.
                .accessibilityLabel(Text("Search Time Zones"))
                .accessibilityIdentifier("inspector.deadline.zoneSearch")
            List(matches, id: \.self) { name in
                Button {
                    choose(name)
                } label: {
                    HStack {
                        Text(ZoneName.title(name))
                        Spacer()
                        if name == selected {
                            Image(systemName: "checkmark")
                                .accessibilityLabel(Text("Selected"))
                        }
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
            .accessibilityLabel(Text("Time Zones"))
        }
        .frame(width: 300, height: 360)
        .hostingViewLabel(String(localized: "Time Zones"), window: String(localized: "Time Zones"))
    }

    private var query: String { search.trimmingCharacters(in: .whitespaces) }

    private var matches: [String] {
        let all = TimeZone.knownTimeZoneIdentifiers
        guard !query.isEmpty else { return all }
        return all.filter { ZoneName.title($0).localizedStandardContains(query) }
    }
}
