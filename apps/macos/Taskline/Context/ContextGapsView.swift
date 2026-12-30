import SwiftUI
import TasklineKit

struct ContextGapsView: View {
    let gaps: [IPC.ContextGap]
    var body: some View {
        if gaps.isEmpty {
            Text("Context coverage is incomplete.").foregroundStyle(Color(.secondaryText))
        } else {
            DisclosureGroup {
                ForEach(gaps.indices, id: \.self) { i in
                    details(gaps[i])
                }
            } label: {
                Label("Context coverage is incomplete.", systemImage: "exclamationmark.triangle")
            }
            .font(.callout)
            .accessibilityIdentifier("context.coverage")
        }
    }
    private func details(_ gap: IPC.ContextGap) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            if let provider = gap.provider, let resource = gap.resource {
                Text(verbatim: provider + " · " + resource).lineLimit(2).textSelection(.enabled)
            }
            Text(explanation(gap.reason))
            if let stamp = gap.checkedAt {
                Text(stamp.date, format: .dateTime.month(.abbreviated).day().hour().minute()).foregroundStyle(
                    .secondary)
            }
        }.font(.caption).accessibilityElement(children: .combine)
    }
    private func explanation(_ reason: String) -> LocalizedStringKey {
        switch reason {
        case "interpreting": "Waiting for local interpretation"
        case "reconciling": "Waiting for task reconciliation"
        case "partial": "Only part of this source was checked"
        case "checking": "The source check is in progress"
        case "paused": "The source is paused"
        case "queued": "A source check is queued"
        case "unavailable": "Source evidence is unavailable"
        case "unchecked": "No completed source check"
        case "blocked": "Processing is blocked"
        case "more": "More dependencies need checking"
        default: "Source check failed"
        }
    }
}
