import SwiftUI
import TasklineKit

struct ReviewSourceTarget: Hashable {
    let connectionID: String
    let resource: String
}

struct ReviewSourceDraft {
    var kind: IPC.ReviewPredicateKind?
    var target: ReviewSourceTarget?
    var eventID = ""
    var actor = ""

    init(_ predicate: IPC.ReviewPredicate? = nil) {
        if let predicate {
            kind = predicate.kind
            target = ReviewSourceTarget(connectionID: predicate.connectionID, resource: predicate.resource)
            eventID = predicate.thread ?? predicate.externalID ?? ""
            actor = predicate.expectedActor ?? ""
        }
    }

    var isComplete: Bool { kind == nil || predicate != nil }

    var predicate: IPC.ReviewPredicate? {
        guard let kind, let target else { return nil }
        let identifier = eventID.trimmingCharacters(in: .whitespacesAndNewlines)
        let expected = actor.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !identifier.isEmpty, identifier.count <= 500, expected.count <= 320 else { return nil }
        switch kind {
        case .reply:
            return IPC.ReviewPredicate(
                kind: kind, connectionID: target.connectionID, resource: target.resource,
                thread: identifier, expectedActor: expected.isEmpty ? nil : expected)
        case .sourceDone:
            return IPC.ReviewPredicate(
                kind: kind, connectionID: target.connectionID, resource: target.resource, externalID: identifier)
        }
    }
}

struct ReviewSourceFields: View {
    @Binding var draft: ReviewSourceDraft
    @Environment(TaskStore.self) private var store
    @State private var connections: [IPC.SourceConnection] = []
    @State private var expanded = false
    @State private var loadFailed = false

    var body: some View {
        DisclosureGroup("Source Condition", isExpanded: $expanded) {
            Picker("Resolve When", selection: $draft.kind) {
                Text("Manually Reviewed").tag(nil as IPC.ReviewPredicateKind?)
                Text("A Reply Arrives").tag(IPC.ReviewPredicateKind?.some(.reply))
                Text("Source Object Closes").tag(IPC.ReviewPredicateKind?.some(.sourceDone))
            }
            .accessibilityIdentifier("review.predicate.kind")
            .onChange(of: draft.kind) { _, _ in
                draft.eventID = ""
                draft.actor = ""
            }
            if let kind = draft.kind {
                targetPicker
                if loadFailed { Text("Could not load your sources.").font(.caption) }
                if kind == .reply {
                    TextField("Thread ID", text: $draft.eventID).accessibilityIdentifier("review.predicate.thread")
                    TextField("Expected Sender (Optional)", text: $draft.actor)
                        .accessibilityIdentifier("review.predicate.actor")
                } else {
                    TextField("Source Object ID", text: $draft.eventID).accessibilityIdentifier(
                        "review.predicate.object")
                }
            }
        }
        .task(id: expanded) {
            if expanded { await load() }
        }
    }

    private var targetPicker: some View {
        Picker("Source", selection: $draft.target) {
            Text("Choose Source").tag(nil as ReviewSourceTarget?)
            ForEach(connections, id: \.id) { connection in
                ForEach(connection.resources, id: \.self) { resource in
                    let target = ReviewSourceTarget(connectionID: connection.id, resource: resource)
                    Text(verbatim: "\(connection.account) · \(resource)").tag(ReviewSourceTarget?.some(target))
                }
            }
            if let held = draft.target, !offers(held) {
                Text(verbatim: held.resource).tag(ReviewSourceTarget?.some(held))
            }
        }
        .accessibilityIdentifier("review.predicate.source")
        .disabled(loadFailed && connections.isEmpty && draft.target == nil)
    }

    private func offers(_ target: ReviewSourceTarget) -> Bool {
        connections.contains { $0.id == target.connectionID && $0.resources.contains(target.resource) }
    }

    private func load() async {
        do {
            connections = try await store.sourceOverview()?.connections ?? []
            loadFailed = false
        } catch {
            if !Task.isCancelled { loadFailed = true }
        }
    }
}
