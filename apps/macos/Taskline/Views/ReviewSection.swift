import SwiftUI
import TasklineKit

struct ReviewSection: View {
    let task: IPC.TaskSummary
    @Environment(TaskStore.self) private var store
    @State private var current: IPC.ListedReview?
    @State private var editing: ReviewDraft?
    @State private var busy = false
    @State private var problem: String?

    var body: some View {
        Section("Follow-up") {
            if let review = current, review.condition.taskID == task.id, review.condition.state == .waiting {
                LabeledContent {
                    let zone = TimeZone(identifier: review.condition.timeZone) ?? .current
                    let format = Date.FormatStyle(date: .abbreviated, time: .shortened, timeZone: zone)
                    Text(review.condition.reviewAt.date, format: format)
                } label: {
                    if review.condition.reviewAt.date <= Date() { Text("Review Due") } else { Text("Review") }
                }
                if let check = review.sourceCheck {
                    ReviewCheckLabel(check: check)
                }
                Button("Mark Reviewed") { Task { await resolve(review.condition, state: .satisfied) } }
                    .accessibilityIdentifier("review.resolve")
                Button("Clear Review") { Task { await resolve(review.condition, state: .canceled) } }
            } else if let condition = current?.condition, condition.taskID == task.id,
                condition.state == .satisfied, condition.evidence != nil
            {
                ReviewMatchLabel(condition: condition)
            }
            Button(action: startEditing) {
                if task.reviewAt == nil { Text("Set Review…") } else { Text("Reschedule Review…") }
            }
            .accessibilityIdentifier("review.edit")
            // On the section, each row would read the review and present
            // the popover for itself.
            .task(id: ReviewSelection(id: task.id, at: task.reviewAt)) { await refreshReview() }
            .popover(item: $editing) { draft in
                ReviewEditor(taskID: task.id, draft: draft) { editing = nil }
            }
            .onChange(of: editing?.id) { _, editor in
                if editor == nil { Task { await load() } }
            }
            if let problem {
                Text(problem).font(.caption).foregroundStyle(Color(.alertText))
            }
        }
        .disabled(busy)
    }

    private func startEditing() {
        guard !busy, current == nil || current?.condition.taskID == task.id else { return }
        problem = nil
        editing = ReviewDraft(current, now: .now)
    }

    private func refreshReview() async {
        await load()
        while !Task.isCancelled {
            do {
                try await Task.sleep(for: .seconds(60))
            } catch {
                return
            }
            if !busy { await load() }
        }
    }

    private func load() async {
        do {
            let review = try await store.review(of: task.id)
            guard !Task.isCancelled else { return }
            current = review
            problem = nil
        } catch {
            if !Task.isCancelled { problem = String(localized: "Could not read the review.") }
        }
    }

    private func resolve(_ review: IPC.ReviewCondition, state: IPC.ReviewState) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        do {
            try await store.resolveReview(review, as: state)
            problem = nil
            await load()
        } catch {
            await load()
            problem = String(localized: "Could not close the review.")
        }
    }
}

private struct ReviewSelection: Equatable {
    let id: String
    let at: Timestamp?
}

/// Report the source event without suggesting that the underlying work is done.
private struct ReviewMatchLabel: View {
    let condition: IPC.ReviewCondition

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            if condition.predicate?.kind == .reply {
                Text("Follow-up closed after a matching reply.")
            } else {
                Text("Follow-up closed when the source item was marked done.")
            }
            if let predicate = condition.predicate {
                Text(
                    verbatim: [predicate.resource, predicate.expectedActor].compactMap { $0 }.joined(separator: " · ")
                )
                .textSelection(.enabled)
            }
            Text(condition.updatedAt.date, format: .dateTime.month().day().hour().minute())
        }
        .font(.caption)
        .foregroundStyle(Color(.secondaryText))
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("review.match")
    }
}

/// What the editor of a review starts with: the review it replaces, or an
/// hour from now without an alert.
private struct ReviewDraft: Identifiable {
    let id = UUID()
    let replaced: IPC.ListedReview?
    var at: Date
    var alert: Bool
    var source: ReviewSourceDraft

    init(_ review: IPC.ListedReview?, now: Date) {
        let planned = review?.condition.reviewAt.date ?? now
        replaced = review
        at = planned > now ? planned : now.addingTimeInterval(3600)
        alert = review?.alertEnabled ?? false
        source = ReviewSourceDraft(review?.condition.predicate)
    }
}

/// The popover that sets a review. It keeps its fields itself: state of the
/// section that only the popover's content reads does not reach a popover
/// that is being opened, and the editor came up with the time the section
/// was made, which had passed, so Save stayed disabled.
private struct ReviewEditor: View {
    let taskID: String
    let close: () -> Void
    @Environment(TaskStore.self) private var store
    @State private var draft: ReviewDraft
    @State private var replaced: IPC.ListedReview?
    @State private var busy = false
    @State private var problem: String?
    @State private var attempt: Attempt?

    init(taskID: String, draft: ReviewDraft, close: @escaping () -> Void) {
        self.taskID = taskID
        self.close = close
        _draft = State(initialValue: draft)
        _replaced = State(initialValue: draft.replaced)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            DatePicker("Review At", selection: $draft.at, displayedComponents: [.date, .hourAndMinute])
                .environment(\.timeZone, replaced.flatMap { TimeZone(identifier: $0.condition.timeZone) } ?? .current)
                .accessibilityIdentifier("review.at")
            Toggle("Notify at the Review Time", isOn: $draft.alert)
                .accessibilityIdentifier("review.alert")
            ReviewSourceFields(draft: $draft.source)
            if let problem { Text(problem).font(.caption).foregroundStyle(Color(.alertText)) }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel, action: close).keyboardShortcut(.cancelAction)
                Button("Save") { Task { await save() } }
                    .keyboardShortcut(.defaultAction)
                    .disabled(draft.at <= Date() || !draft.source.isComplete)
                    .accessibilityIdentifier("review.save")
            }
        }
        .padding(16)
        .frame(width: 320)
        .disabled(busy)
    }

    private func save() async {
        guard !busy, draft.at > Date(), draft.source.isComplete else { return }
        let settings = TaskStore.ReviewSettings(
            time: draft.at, alert: draft.alert, predicate: draft.source.predicate)
        let key: String
        if let attempt, attempt.settings == settings {
            key = attempt.key
        } else {
            key = UUID().uuidString.lowercased()
        }
        attempt = Attempt(settings: settings, key: key)
        busy = true
        defer { busy = false }
        do {
            try await store.setReview(of: taskID, settings: settings, replacing: replaced?.condition, key: key)
            close()
        } catch let error as CallError where error.code == .revisionConflict {
            do {
                replaced = try await store.review(of: taskID)
            } catch {
                problem = String(localized: "Could not read the review.")
                return
            }
            attempt = nil
            problem = String(localized: "The review changed. Check the current values before saving.")
        } catch {
            problem = String(localized: "Could not save the review.")
        }
    }

    private struct Attempt {
        let settings: TaskStore.ReviewSettings
        let key: String
    }
}

private struct ReviewCheckLabel: View {
    let check: IPC.ReviewSourceCheck

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(title)
            if let endedAt = check.endedAt {
                Text(endedAt.date, format: .dateTime.month().day().hour().minute())
            }
        }
        .font(.caption)
        .foregroundStyle(Color(.secondaryText))
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("review.sourceCheck")
    }

    private var title: LocalizedStringResource {
        switch check.status {
        case .deferred: "Source check pending."
        case .queued: "Source check queued."
        case .checking: "Checking the selected source…"
        case .partial: "The source check was incomplete."
        case .checked: "Selected source checked."
        case .unavailable: "The selected source is unavailable."
        }
    }
}
