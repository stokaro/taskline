import SwiftUI
import TasklineKit

/// Fetch the selected row's local snapshot on demand. A long Inbox must
/// not send a context request for every row as it scrolls into view.
struct InboxSourceReview: View {
    let taskID: String
    private struct Opening: Identifiable {
        let id = UUID()
        let trace: InteractionTrace?
    }

    @State private var opening: Opening?

    var body: some View {
        Button("Source Changes to Review", systemImage: "text.bubble") {
            opening = Opening(trace: InteractionTrace.start(.conflicts))
        }
        .buttonStyle(.borderless)
        .labelStyle(.iconOnly)
        .help(Text("Source Changes to Review"))
        .accessibilityIdentifier("task.reviewSources")
        .popover(item: $opening) { request in
            InboxSourceCard(target: .task(taskID), opening: request.trace)
        }
    }
}

private struct InboxSourceCard: View {
    let target: ContextRef
    let opening: InteractionTrace?
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var card: IPC.ContextCard?
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("Source Changes to Review").font(.headline)
                Spacer()
                Button("Done") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                    .accessibilityIdentifier("task.reviewDone")
            }
            if let card {
                ScrollView {
                    VStack(alignment: .leading, spacing: 12) {
                        if let snapshot = card.snapshot {
                            conflicts(snapshot)
                            if let gaps = snapshot.gaps, !gaps.isEmpty { ContextGapsView(gaps: gaps) }
                        }
                        ContextChangesSection(target: target)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                .accessibilityIdentifier("task.reviewScroll")
            } else if failed {
                Text("Could not load context changes.")
                Button("Refresh") { Task { await load() } }
            } else {
                ProgressView().accessibilityLabel(Text("Loading"))
            }
        }
        .padding(16)
        .frame(width: 420, height: 460, alignment: .topLeading)
        .task(id: target) { await load() }
    }

    @ViewBuilder private func conflicts(_ snapshot: IPC.ContextSnapshot) -> some View {
        if let rows = snapshot.conflicts, !rows.isEmpty {
            ContextConflictsSection(rows: rows, more: snapshot.moreConflicts == true, initiallyExpanded: true) {
                await load()
            }
            .onAppear { opening?.rendered() }
        } else if snapshot.moreConflicts == true {
            Text("Additional linked sources may need review.")
        } else {
            Text("No conflicting values in the saved evidence.").foregroundStyle(Color(.secondaryText))
        }
    }

    private func load() async {
        failed = false
        let result = await store.card(for: target)
        guard !Task.isCancelled else { return }
        switch result {
        case .success(let loaded): card = loaded
        case .failure:
            card = nil
            failed = true
        }
    }
}
