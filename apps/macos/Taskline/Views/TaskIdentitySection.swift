import SwiftUI
import TasklineKit

struct TaskIdentitySection: View {
    let task: IPC.TaskSummary
    @State private var showing = false

    var body: some View {
        Section {
            Button("Merge or Split Tasks…") { showing = true }
                .accessibilityIdentifier("inspector.identity")
                .sheet(isPresented: $showing) {
                    IdentitySheet(task: task)
                }
        }
    }
}

/// A search hit or an existing alias opens a comparison. Only a separate
/// confirmation can change which task represents this work.
private struct IdentitySheet: View {
    let task: IPC.TaskSummary
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var query = ""
    @State private var aliases: [IPC.TaskSummary] = []
    @State private var review: TaskIdentityReview?
    @State private var busy = false
    @State private var message: LocalizedStringKey?

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Merge or Split Tasks").font(.title2.bold())
            if let review {
                comparison(review)
            } else {
                selection
            }
            if let message {
                Text(message).foregroundStyle(.secondary)
                Button("Refresh") { Task { await refresh() } }
            }
            HStack {
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                if busy { ProgressView().controlSize(.small) }
                Spacer()
                if let review {
                    Button("Back") { self.review = nil }
                    if review.splitting {
                        Button("Split Tasks") { save(review) }.accessibilityIdentifier("identity.split")
                    } else {
                        Button("Keep First and Merge") { save(review) }.accessibilityIdentifier("identity.merge")
                    }
                }
            }
        }
        .padding(20)
        .frame(minWidth: 520, idealWidth: 580, minHeight: 420, idealHeight: 530)
        .disabled(busy)
        .interactiveDismissDisabled(busy)
        .task(id: task.id) { await refresh() }
    }

    private var selection: some View {
        VStack(alignment: .leading) {
            Text(task.title).font(.headline)
            TextField("Find by title or task ID", text: $query)
                .accessibilityIdentifier("identity.query")
            List {
                if !aliases.isEmpty {
                    Section("Merged Tasks") {
                        ForEach(aliases) { candidate in row(candidate) }
                    }
                }
                Section("Other Tasks in the Same Organization or Personal Inbox") {
                    ForEach(store.identityCandidates(for: task, matching: query)) { candidate in row(candidate) }
                }
            }
            Text("Showing up to 50 matches. Select a task to compare before making changes.")
                .font(.callout).foregroundStyle(.secondary)
        }
    }

    private func row(_ candidate: IPC.TaskSummary) -> some View {
        Button {
            Task { await preview(candidate.id) }
        } label: {
            VStack(alignment: .leading) {
                Text(candidate.title)
                Text(candidate.id).font(.caption).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("identity.candidate.\(candidate.id)")
    }

    private func comparison(_ pair: TaskIdentityReview) -> some View {
        VStack(alignment: .leading) {
            if pair.splitting {
                Text("The second task will return with its original fields and links. Future reminders will resume.")
            } else {
                Text(
                    "Keep the first task. Pause the second task’s alerts and preserve its fields and links."
                )
            }
            ScrollView {
                IdentitySummary(detail: pair.primary)
                Divider().padding(.vertical, 8)
                IdentitySummary(detail: pair.member)
            }
        }
    }

    private func refresh() async {
        busy = true
        defer { busy = false }
        message = nil
        review = nil
        aliases = []
        do {
            let current = try await store.identityDetails(task.id)
            var found: [IPC.TaskSummary] = []
            for alias in current.aliases ?? [] {
                let detail = try await store.identityDetails(alias)
                found.append(detail.task.summary)
            }
            aliases = found
        } catch { failure(error) }
    }

    private func preview(_ member: String) async {
        busy = true
        defer { busy = false }
        message = nil
        do {
            review = try await store.reviewIdentity(of: task.id, with: member)
        } catch { failure(error) }
    }

    private func save(_ pair: TaskIdentityReview) {
        busy = true
        Task {
            defer { busy = false }
            do {
                try await store.applyIdentity(pair)
                dismiss()
            } catch { failure(error) }
        }
    }

    private func failure(_ error: any Error) {
        review = nil
        if let reason = error as? TaskIdentityReview.Failure, reason == .pendingChanges {
            message = "Wait for pending edits and resolve conflicts on both tasks before continuing."
        } else {
            message = "Could not confirm the current tasks. Refresh and review both tasks again."
        }
    }
}

private struct IdentitySummary: View {
    let detail: IPC.TaskDetail
    @Environment(TaskStore.self) private var store

    var body: some View {
        let task = detail.task.summary
        VStack(alignment: .leading, spacing: 6) {
            Text(task.title).font(.headline)
            Text(task.id).font(.caption).foregroundStyle(.secondary)
            if let group = task.groupID.flatMap(store.groupName) { Text(group) }
            if let name = task.effectiveOrganizationID.flatMap(store.organizationName) { Text(name) }
            HStack {
                Text(task.status.title)
                Text(task.urgency.title)
                if task.pinned { Text("Pinned to Next") }
            }
            if let excerpt = task.excerpt { Text(excerpt) }
            if let details = detail.task.details { Text(details) }
            if let date = task.deadline.date ?? task.deadline.at?.date.formatted() {
                LabeledContent("Deadline", value: date)
            }
            if let review = task.reviewAt { LabeledContent("Review", value: review.date.formatted()) }
            ForEach(detail.task.reminders ?? [], id: \.id) { reminder in
                LabeledContent("Reminder") {
                    VStack(alignment: .trailing) {
                        Text(reminder.remindAt.date.formatted())
                        reminderStatus(reminder)
                    }
                }
            }
            ForEach(detail.contacts ?? []) { contact in
                LabeledContent {
                    Text(contact.displayName)
                } label: {
                    Text(contact.role.title)
                }
            }
            ForEach(detail.links ?? []) { link in Text(link.target) }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .textSelection(.enabled)
    }
}

extension IdentitySummary {
    @ViewBuilder
    fileprivate func reminderStatus(_ reminder: IPC.Reminder) -> some View {
        switch reminder.state {
        case .disabled: Text("Disabled")
        case .canceled: Text("Canceled")
        case .done: Text("Done")
        case .active:
            if let occurrence = reminder.occurrence, occurrence.generation == reminder.generation,
                let end = occurrence.snoozedUntil, end.date > .now,
                occurrence.state == .snoozed || occurrence.state == .canceled
            {
                Text("Snoozed until \(AppModel.reminderText(end.date))")
            }
            if detail.mergedInto != nil { Text("Paused") }
        default: Text("Unknown")
        }
    }
}
