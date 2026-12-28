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
    @State private var request: UUID?
    @State private var result: IPC.ProposalAnalysis?
    @State private var failed = false

    var body: some View {
        DisclosureGroup("Find an Action") {
            VStack(alignment: .leading, spacing: 6) {
                Text("The model receives the title and visible excerpt. Analysis never changes tasks or deadlines.")
                TextField("Registered Model", text: $model)
                TextField("Provider Endpoint", text: $endpoint)
                if item.candidate?.task != nil {
                    Toggle("Include the linked task as context", isOn: $includeLinkedTask)
                    if includeLinkedTask {
                        Text("Up to 2,000 characters from the linked task will also be sent.")
                    }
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
            .onChange(of: model) { result = nil }
            .onChange(of: endpoint) { result = nil }
            .onChange(of: includeLinkedTask) { result = nil }
        }
        .task(id: request) {
            guard let active = request else { return }
            do {
                let response = try await store.analyzeProposal(
                    item, model: model, endpoint: endpoint, includeLinkedTask: includeLinkedTask)
                guard !Task.isCancelled, request == active else { return }
                result = response
            } catch {
                guard !Task.isCancelled, request == active else { return }
                failed = true
            }
            request = nil
        }
        .onDisappear { request = nil }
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
