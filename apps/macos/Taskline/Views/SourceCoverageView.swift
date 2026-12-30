import SwiftUI
import TasklineKit

/// Collection coverage for each configured connection and selected resource.
struct SourceCoverageView: View {
    private struct Scope: Hashable {
        let connection: String
        let resource: String
    }

    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var overview: IPC.SourceOverview?
    @State private var selected: Scope?
    @State private var loading = false
    @State private var showingMetrics = false
    @State private var showingAssistance = false
    @State private var showingMCP = false
    @State private var refresh = 0
    @State private var issue: LocalizedStringKey?

    var body: some View {
        Group {
            if showingAssistance {
                AssistanceSettingsView { showingAssistance = false }
            } else if showingMCP {
                MCPSettingsView(connections: overview?.connections ?? []) {
                    showingMCP = false
                    Task { await load() }
                }
            } else if showingMetrics {
                ReviewMetricsView { showingMetrics = false }
            } else {
                coveragePanel
            }
        }
        .frame(width: 650, height: 450)
        .hostingViewLabel(
            showingMetrics ? String(localized: "Review and Model Usage") : String(localized: "Source Coverage")
        )
        .task { await load() }

    }

    private var coveragePanel: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Source Coverage").font(.headline)
            if let issue {
                Text(issue)
                    .foregroundStyle(Color(.alertText))
            }
            if let overview {
                if let connections = overview.connections, !connections.isEmpty {
                    scopes(connections, schedules: overview.schedules)
                } else {
                    Text("No Sources Configured")
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .accessibilityIdentifier("sources.empty")
                }
            } else if loading {
                ProgressView()
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                Spacer()
            }
            if store.canManageAssistance {
                HStack {
                    Button("Note Assistance") { showingAssistance = true }
                        .accessibilityIdentifier("sources.assistance")
                    Spacer()
                }
            }
            HStack {
                Button("Refresh") { Task { await load() } }
                    .disabled(loading)
                if store.canManageMCP {
                    Button("MCP Connections") { showingMCP = true }
                        .disabled(loading || overview == nil)
                        .accessibilityIdentifier("sources.mcp")
                }
                Button("Review and Model Usage") { showingMetrics = true }
                    .accessibilityIdentifier("sources.metrics")
                Spacer()
                Button("Done") { dismiss() }
                    .keyboardShortcut(.cancelAction)
            }
        }
        .padding(16)
    }

    private func scopes(_ connections: [IPC.SourceConnection], schedules: [IPC.SourceSchedule]) -> some View {
        HStack(spacing: 0) {
            List(selection: $selected) {
                ForEach(connections, id: \.id) { connection in
                    Section {
                        ForEach(connection.resources, id: \.self) { resource in
                            Text(verbatim: resource)
                                .lineLimit(2)
                                .tag(Scope(connection: connection.id, resource: resource))
                        }
                    } header: {
                        Text(verbatim: connection.provider + " · " + connection.account)
                    }
                }
            }
            .frame(width: 245)
            .accessibilityLabel(Text("Source Scopes"))
            Divider()
            if let selected {
                let schedule = schedules.first {
                    $0.connectionID == selected.connection && $0.resource == selected.resource
                }
                ScopeCoverage(
                    connection: selected.connection, resource: selected.resource, schedule: schedule, refresh: refresh,
                    reload: load)
            } else {
                Text("Choose a Source Scope")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
    }

    private func load() async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        do {
            overview = try await store.sourceOverview()
            refresh &+= 1
            guard let connections = overview?.connections else {
                issue = overview == nil ? "Source Coverage Is Unavailable" : nil
                selected = nil
                return
            }
            if let selected,
                connections.contains(where: {
                    $0.id == selected.connection && $0.resources.contains(selected.resource)
                })
            {
                issue = nil
                return
            }
            selected = connections.first.flatMap { connection in
                connection.resources.first.map { Scope(connection: connection.id, resource: $0) }
            }
            issue = nil
        } catch {
            issue = "Couldn’t Load Source Coverage"
        }
    }
}

private struct ScopeCoverage: View {
    struct Query: Equatable {
        let connection: String
        let resource: String
        let refresh: Int
    }

    let connection: String
    let resource: String
    let schedule: IPC.SourceSchedule?
    let refresh: Int
    let reload: @MainActor () async -> Void
    @Environment(TaskStore.self) private var store
    @State private var run: IPC.SourceRun?
    @State private var historyUnavailable = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 9) {
                Text(verbatim: resource)
                    .font(.headline)
                    .textSelection(.enabled)
                if let schedule {
                    SourceControls(scope: schedule, reload: reload)
                    scheduleDetails(schedule)
                    if let progress = schedule.progress {
                        windowDetails(progress)
                        processingDetails(progress)
                    } else {
                        Text("No Collection Window Recorded")
                    }
                    history
                } else {
                    Text("No Schedule Configured")
                }
            }
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .task(id: Query(connection: connection, resource: resource, refresh: refresh)) { await loadHistory() }
        .accessibilityIdentifier("sources.scopeCoverage")
    }

    private func scheduleDetails(_ schedule: IPC.SourceSchedule) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            LabeledContent("Schedule Status") { Text(scheduleStatus(schedule.reason)) }
            if let minimum = schedule.schedule.adaptiveMinSeconds,
                let maximum = schedule.schedule.adaptiveMaxSeconds,
                let interval = schedule.adaptiveIntervalSeconds
            {
                LabeledContent("Current Collection Interval") { Text(verbatim: collectionInterval(interval)) }
                LabeledContent("Fastest Collection Interval") { Text(verbatim: collectionInterval(minimum)) }
                LabeledContent("Slowest Collection Interval") { Text(verbatim: collectionInterval(maximum)) }
                if let reason = schedule.adaptiveReason {
                    LabeledContent("Collection Interval Reason") { Text(cadenceReason(reason)) }
                }
            }
            if let next = schedule.nextAt {
                date("Next Eligible Run", next)
            }
            if let last = schedule.lastAttemptAt {
                date("Last Run Started", last)
            }
            if let finished = schedule.lastCompleteAt {
                date("Last Collection Finished", finished)
            }
        }
    }

    private func collectionInterval(_ seconds: Int64) -> String {
        Duration.seconds(seconds).formatted(.units(allowed: [.days, .hours, .minutes, .seconds], width: .abbreviated))
    }

    private func cadenceReason(_ value: String) -> LocalizedStringKey {
        switch value {
        case "requested": "Requested Refresh"
        case "source_changed": "Source Changed"
        case "linked_deadline": "Upcoming Linked Deadline"
        case "disputed_context": "Disputed Context Evidence"
        case "linked_pin": "Pinned Linked Task"
        case "current_task": "Recently Resumed Linked Task"
        case "unchanged": "No Changes in the Last Complete Check"
        case "partial": "Partial Collection"
        default: "Unknown"
        }
    }

    private func processingDetails(_ progress: IPC.SourceProgress) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            Divider()
            Text("Saved Evidence").font(.headline)
            if let last = progress.interpretedAt { date("Last Local Interpretation", last) }
            if let last = progress.reconciledAt { date("Last Reconciliation", last) }
            if let first = progress.oldestDirty { date("Oldest Pending Change", first) }
            if let pending = progress.pendingInterpretation {
                LabeledContent("Waiting for Interpretation") { Text(pending, format: .number) }
            }
            if let pending = progress.pendingReconciliation {
                LabeledContent("Waiting for Reconciliation") { Text(pending, format: .number) }
            }
            if let deferred = progress.deferred {
                LabeledContent("Retry Scheduled") { Text(deferred, format: .number) }
            }
            if let blocked = progress.blocked { LabeledContent("Blocked Records") { Text(blocked, format: .number) } }
            Text("A completed scan only confirms collection. Saved evidence can still be waiting for review.")
                .font(.caption).foregroundStyle(.secondary)
        }
    }

    private func windowDetails(_ progress: IPC.SourceProgress) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            Divider()
            if let through = progress.readThrough {
                date("Read Through", through)
            } else {
                Text("No Scan Has Finished")
            }
            if let from = progress.attemptedFrom {
                date("Window Start", from)
            } else {
                LabeledContent("Window Start") { Text("Start of Source") }
            }
            date("Window End", progress.attemptedUntil)
            if progress.inFlight {
                Text("The Collection Window Is Still Open")
            }
            if let dropped = progress.omitted, dropped > 0 {
                LabeledContent("Omitted Records") { Text(dropped, format: .number) }
            }
            if progress.truncated == true {
                Text("Collection Results Were Truncated")
            }
        }
    }

    @ViewBuilder private var history: some View {
        if let run {
            Divider()
            LabeledContent("Latest Run") { Text(runState(run.state)) }
            LabeledContent("Latest Coverage") { Text(coverage(run.coverage)) }
            if let failure = run.failure {
                LabeledContent("Failure Code") { Text(verbatim: failure) }
            }
            if let retry = run.retryAt {
                date("Retry At", retry)
            }
        } else if historyUnavailable {
            Text("Run History Is Unavailable")
        }
    }

    private func date(_ label: LocalizedStringKey, _ stamp: Timestamp) -> some View {
        LabeledContent(label) {
            Text(stamp.date, format: .dateTime.month(.abbreviated).day().year().hour().minute())
        }
    }

    private func scheduleStatus(_ value: String) -> LocalizedStringKey {
        switch value {
        case "scheduled": "Scheduled"
        case "requested": "Refresh Requested"
        case "continuing": "Collection Will Continue"
        case "backoff": "Waiting to Retry"
        case "running": "Running"
        case "paused": "Paused"
        case "no_slot": "No Upcoming Run"
        default: "Unknown"
        }
    }

    private func runState(_ value: String) -> LocalizedStringKey {
        switch value {
        case "running": "Running"
        case "succeeded": "Finished"
        case "failed": "Failed"
        case "fenced": "Interrupted"
        default: "Unknown"
        }
    }

    private func coverage(_ value: String?) -> LocalizedStringKey {
        switch value {
        case "complete_for_scope": "Complete for the Selected Scope"
        case "partial": "Partial"
        case "blocked": "Blocked"
        default: "Unknown"
        }
    }

    private func loadHistory() async {
        run = nil
        historyUnavailable = false
        guard schedule != nil else { return }
        do {
            let latest = try await store.latestSourceRun(connectionID: connection, resource: resource)
            if !Task.isCancelled { run = latest }
        } catch {
            if !Task.isCancelled { historyUnavailable = true }
        }
    }
}
