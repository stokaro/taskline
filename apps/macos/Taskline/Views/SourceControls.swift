import SwiftUI
import TasklineKit

struct SourceControls: View {
    let scope: IPC.SourceSchedule
    let reload: @MainActor () async -> Void
    @Environment(TaskStore.self) private var store
    @State private var group: String?
    @State private var busy = false
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Button("Check Now") { perform { try await store.requestCheck(scope) } }
                    .disabled(!scope.enabled)
                Button {
                    change(scope.schedule, enabled: !scope.enabled)
                } label: {
                    if scope.enabled { Text("Pause") } else { Text("Resume") }
                }
                if let seconds = scope.schedule.everySeconds, (60...604_800).contains(seconds) {
                    Menu("Cadence") {
                        Button("Fixed Interval") { cadence(nil, nil) }
                        Button("Adaptive · 1 min to 1 day") { cadence(60, 86_400) }
                            .disabled(seconds > 86_400)
                        Button("Adaptive · 5 min to 7 days") { cadence(300, 604_800) }
                            .disabled(seconds < 300)
                    }
                    .fixedSize()
                }
            }
            .disabled(busy)
            AttentionRuleButton(scope: "source", id: scope.connectionID, reload: reload)
                .disabled(busy)
            Button("Recheck Saved Evidence") {
                perform { try await store.reviewRetainedEvidence(scope) }
            }
            .help(
                "Check up to 32 saved records locally without contacting the source or a model."
            )
            .accessibilityIdentifier("sources.recheck")
            .disabled(busy || !scope.enabled || scope.progress == nil)
            if failed { Text("Source Update Failed").foregroundStyle(Color(.alertText)) }
            if !store.canManageAssistance {
                Divider()
                Picker("Gather for", selection: $group) {
                    Text("Inbox").tag(nil as String?)
                    ForEach(store.groupRows) { row in
                        Text(verbatim: row.name).tag(Optional(row.id))
                    }
                }
                Toggle(
                    "Include This Connection",
                    isOn: Binding(
                        get: { store.includesSource(scope.connectionID, forGroup: group) },
                        set: { store.includeSource(scope.connectionID, forGroup: group, enabled: $0) }))
                Text("Gather checks up to 12 eligible scopes. Note text stays on this Mac.")
                    .font(.caption)
            }
        }
        .accessibilityIdentifier("sources.controls")
    }

    private func cadence(_ minimum: Int64?, _ maximum: Int64?) {
        var schedule = scope.schedule
        schedule.adaptiveMinSeconds = minimum
        schedule.adaptiveMaxSeconds = maximum
        change(schedule, enabled: scope.enabled)
    }

    private func change(_ schedule: IPC.Schedule, enabled: Bool) {
        perform { try await store.setSourceSchedule(scope, enabled: enabled, schedule: schedule) }
    }

    private func perform(_ action: @MainActor @escaping () async throws -> Void) {
        guard !busy else { return }
        busy = true
        failed = false
        Task {
            defer { busy = false }
            do {
                try await action()
                await reload()
            } catch {
                failed = true
            }
        }
    }
}
