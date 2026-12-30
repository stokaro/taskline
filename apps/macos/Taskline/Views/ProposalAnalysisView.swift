import SwiftUI
import TasklineKit

/// Optional, explicit analysis. Reviewing or accepting a proposal never
/// incurs a model call by itself.
struct ProposalAnalysisView: View {
    let item: IPC.ListedProposal
    @Environment(TaskStore.self) private var store
    @State private var model = ""
    @State private var endpoint = ""
    @State private var includeLinkedTask = false
    @State private var reanalyze = false
    @State private var request: UUID?
    @State private var result: IPC.ProposalAnalysis?
    @State private var failed = false
    @State private var expanded = false

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Button {
                expanded.toggle()
            } label: {
                Label("Find an Action", systemImage: expanded ? "chevron.down" : "chevron.right")
            }
            .accessibilityIdentifier("inbox.showAnalysis")
            if expanded { inputs }
        }
        .task(id: request) { await analyze() }
        .onDisappear { request = nil }
    }

    private var inputs: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("The model receives the title and visible excerpt. Analysis never changes tasks or deadlines.")
            TextField("Registered Model", text: $model).accessibilityIdentifier("inbox.model")
            TextField("Provider Endpoint", text: $endpoint).accessibilityIdentifier("inbox.endpoint")
            if item.candidate?.task != nil {
                Toggle("Include the linked task as context", isOn: $includeLinkedTask)
                if includeLinkedTask {
                    Text("Up to 2,000 characters from the linked task will also be sent.")
                }
            }
            Toggle("Run again even if a saved answer is available", isOn: $reanalyze)
                .accessibilityIdentifier("inbox.reanalyzeProposal")
            if reanalyze {
                Text("This sends the selected content again and uses the model budget.")
            }
            HStack {
                Button("Analyze This Proposal") {
                    result = nil
                    failed = false
                    request = UUID()
                }
                .disabled(model.isEmpty || endpoint.isEmpty)
                .accessibilityIdentifier("inbox.analyzeProposal")
                if request != nil { ProgressView().controlSize(.small) }
            }
            if let result {
                outcome(result)
            } else if failed {
                Text("Analysis unavailable. Check the key and its limits in Settings.")
            }
        }
        .disabled(request != nil)
        .font(.callout)
        .textFieldStyle(.roundedBorder)
        .onChange(of: model) { clearResponse() }
        .onChange(of: endpoint) { clearResponse() }
        .onChange(of: includeLinkedTask) { clearResponse() }
        .onChange(of: reanalyze) { if reanalyze { clearResponse() } }
    }

    private func clearResponse() {
        failed = false
        result = nil
    }

    private func analyze() async {
        guard let active = request else { return }
        let force = reanalyze
        reanalyze = false
        do {
            let response = try await store.analyzeProposal(
                item, model: model, endpoint: endpoint, includeLinkedTask: includeLinkedTask, reanalyze: force)
            guard !Task.isCancelled, request == active else { return }
            result = response
        } catch {
            guard !Task.isCancelled, request == active else { return }
            failed = true
        }
        request = nil
    }

    @ViewBuilder private func outcome(_ analysis: IPC.ProposalAnalysis) -> some View {
        switch analysis.state {
        case "excerpt":
            if let excerpt = analysis.excerpt {
                Text(verbatim: excerpt).textSelection(.enabled).fontWeight(.medium)
                switch analysis.confidence {
                case "high": Text("High confidence")
                case "medium": Text("Medium confidence")
                default: Text("Low confidence")
                }
            }
        case "no_action":
            Text("No clear action was found.")
        case "stale":
            Text("Source changed. Refresh proposals.")
        case "unavailable":
            Text("Analysis unavailable. Check the key and its limits in Settings.")
                .accessibilityIdentifier("inbox.analysisUnavailable")
            if let retry = analysis.nextRetryAt {
                LabeledContent("Next Eligible Retry", value: retry.date.formatted())
            }
        default:
            Text("Analysis could not verify an excerpt.")
        }
        Text("Review the source before acting. Coverage may be incomplete.")
            .foregroundStyle(.secondary)
    }
}
