import SwiftUI
import TasklineKit

struct ReviewSection: View {
    let task: IPC.TaskSummary
    @Environment(TaskStore.self) private var store
    @State private var current: IPC.ListedReview?
    @State private var editor = false
    @State private var at = Date()
    @State private var alert = false
    @State private var sourceDraft = ReviewSourceDraft()
    @State private var busy = false
    @State private var problem: String?
    @State private var attempt: Attempt?

    var body: some View {
        Section("Follow-up") {
            if let review = current, review.condition.state == .waiting {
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
            }
            Button(action: startEditing) {
                if task.reviewAt == nil { Text("Set Review…") } else { Text("Reschedule Review…") }
            }
            .accessibilityIdentifier("review.edit")
            if let problem, !editor {
                Text(problem).font(.caption).foregroundStyle(Color(.alertText))
            }
        }
        .disabled(busy)
        .task(id: task.reviewAt) { await refreshReview() }
        .popover(isPresented: $editor) { editorContent }
    }

    private var editorContent: some View {
        VStack(alignment: .leading, spacing: 12) {
            DatePicker("Review At", selection: $at, displayedComponents: [.date, .hourAndMinute])
                .environment(\.timeZone, current.flatMap { TimeZone(identifier: $0.condition.timeZone) } ?? .current)
                .accessibilityIdentifier("review.at")
            Toggle("Notify at the Review Time", isOn: $alert)
                .accessibilityIdentifier("review.alert")
            ReviewSourceFields(draft: $sourceDraft)
            if let problem { Text(problem).font(.caption).foregroundStyle(Color(.alertText)) }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { editor = false }.keyboardShortcut(.cancelAction)
                Button("Save") { Task { await save() } }
                    .keyboardShortcut(.defaultAction)
                    .disabled(at <= Date() || !sourceDraft.isComplete)
                    .accessibilityIdentifier("review.save")
            }
        }
        .padding(16)
        .frame(width: 320)
        .disabled(busy)
    }

    private func startEditing() {
        guard !busy else { return }
        let now = Date.now
        let planned = current?.condition.reviewAt.date ?? now
        at = planned > now ? planned : now.addingTimeInterval(3600)
        alert = current?.alertEnabled ?? false
        sourceDraft = ReviewSourceDraft(current?.condition.predicate)
        problem = nil
        attempt = nil
        editor = true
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
            current = try await store.review(of: task.id)
        } catch {
            if !Task.isCancelled { problem = String(localized: "Could not read the review.") }
        }
    }

    private func save() async {
        guard !busy, at > Date(), sourceDraft.isComplete else { return }
        let settings = TaskStore.ReviewSettings(time: at, alert: alert, predicate: sourceDraft.predicate)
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
            try await store.setReview(
                of: task.id, settings: settings, replacing: current?.condition, key: key)
            problem = nil
            editor = false
            await load()
        } catch let error as CallError where error.code == .revisionConflict {
            await load()
            attempt = nil
            problem = String(localized: "The review changed. Check the current values before saving.")
        } catch {
            problem = String(localized: "Could not save the review.")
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
