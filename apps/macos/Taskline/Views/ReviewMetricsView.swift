import SwiftUI
import TasklineKit

struct ReviewMetricsView: View {
    @Environment(TaskStore.self) private var store
    let dismiss: () -> Void
    @State private var metrics: IPC.ReviewMetrics?
    @State private var loading = false
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Review and Model Usage").font(.headline)
            if let metrics {
                ScrollView {
                    VStack(alignment: .leading, spacing: 8) {
                        counts(metrics)
                        Divider()
                        processing(metrics)
                    }
                }
            } else if loading {
                ProgressView()
            } else if failed {
                Text("Usage Data Is Unavailable").foregroundStyle(Color(.alertText))
            }
            HStack {
                Button("Refresh") { Task { await load() } }.disabled(loading)
                Spacer()
                Button("Done") { dismiss() }.keyboardShortcut(.cancelAction)
            }
        }
        .padding(20)
        .task { await load() }
    }

    @ViewBuilder
    private func counts(_ value: IPC.ReviewMetrics) -> some View {
        Group {
            Text("Totals for retained workspace records. One batch counts as one review action.")
                .font(.callout).foregroundStyle(.primary)
                .accessibilityIdentifier("sources.metrics.loaded")
            row("Pending Proposals", value.pending)
            row("Accepted Proposals", value.accepted)
            row("Dismissed Proposals", value.dismissed)
            row("Associations Recorded", value.associations)
            row("Separations Recorded", value.separations)
        }
        Group {
            row("Changes Marked Seen", value.changesSeen)
            row("Deferrals", value.deferred)
            row("Times Hidden", value.suppressed)
            row("Reminder Occurrences", value.reminderOccurrences)
            if let count = value.taskEdits { row("Task Edits", count) }
            if let count = value.merges { row("Task Merges", count) }
            if let count = value.splits { row("Task Splits", count) }
            if let count = value.snoozes { row("Snoozes", count) }
            if let count = value.preferenceChanges { row("Preference Changes", count) }
            if let count = value.materialChanges { row("Recorded Context Changes", count) }
            if let count = value.acceptedDigests { row("Digests Accepted by Provider", count) }
            row("Review Actions", value.reviewCommands)
        }
    }

    private func processing(_ value: IPC.ReviewMetrics) -> some View {
        Group {
            Text("Budget charges can include estimates and full reservations when usage is unknown.")
                .font(.callout).foregroundStyle(.primary)
            row("Acquisition Attempts", value.acquisitionAttempts)
            row("Acquisition Tokens Charged", value.acquisitionCharged)
            if let usage = value.acquisitionUsage {
                breakdown("Acquisition Details", usage)
            }
            if let last = value.lastAnalysisAt {
                LabeledContent("Last Model Analysis Attempt") {
                    Text(last.date, format: .dateTime.month(.abbreviated).day().year().hour().minute())
                }
            }
            if let count = value.reanalysisRuns { row("Explicit Reanalysis Runs", count) }
            row("Analysis Attempts", value.analysisAttempts)
            row("Analysis Tokens Charged", value.analysisCharged)
            if let usage = value.analysisUsage {
                breakdown("Analysis Details", usage)
            }
            row("Attempts Without Exact Usage", value.unmeasuredAttempts)
            row("Open Reservations", value.openReservations)
        }
    }

    private func breakdown(_ title: LocalizedStringKey, _ usage: IPC.AttemptBreakdown) -> some View {
        DisclosureGroup(title) {
            row("Attempts with Exact Usage", usage.measured)
            row("Measured Tokens", usage.measuredTokens)
            row("Attempts with Estimated Usage", usage.estimated)
            row("Estimated Tokens", usage.estimatedTokens)
            row("Attempts with Unknown Usage", usage.unavailable)
            row("Tokens Charged for Unknown Usage", usage.unavailableCharged)
            row("Open Reservations", usage.open)
            row("Tokens Reserved", usage.reservedTokens)
        }
    }

    private func row(_ title: LocalizedStringKey, _ count: Int64) -> some View {
        LabeledContent {
            Text(count, format: .number).monospacedDigit().foregroundStyle(.primary)
        } label: {
            Text(title)
        }
    }

    private func load() async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        do {
            metrics = try await store.sourceOverview(metrics: true)?.metrics
        } catch {
            metrics = nil
        }
        failed = metrics == nil
    }
}
