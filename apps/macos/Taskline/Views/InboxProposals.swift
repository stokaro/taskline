import SwiftUI
import TasklineKit

/// Pending source captures are visible only in Inbox. They remain separate
/// from editable tasks until the owner accepts the evidence.
struct InboxProposals: View {
    private struct PendingDecision: Hashable {
        let proposal: String
        let revision: Int64
        let decision: TaskStore.ProposalDecision
    }

    @Environment(TaskStore.self) private var store
    @State private var proposals: [IPC.ListedProposal] = []
    @State private var held = false
    @State private var hasHeld = false
    @State private var more = false
    @State private var relatedTo: String?
    @State private var anchors: [IPC.ListedProposal] = []
    @State private var moreAnchors = false
    @State private var reviewing = false
    @State private var loading = false
    @State private var deciding: String?
    @State private var issue: String?
    @State private var attachment: IPC.ListedProposal?
    @State private var association: IPC.ListedProposal?
    @State private var taskQuery = ""
    @State private var target: (id: String, revision: Int64)?
    @State private var decisionKeys: [PendingDecision: String] = [:]

    var body: some View {
        // A stack, which is a view of its own when it is empty: the
        // modifiers of an empty group belong to nothing, so its task would
        // never look for the first proposal.
        VStack(spacing: 0) {
            if !proposals.isEmpty || hasHeld {
                Button {
                    issue = nil
                    attachment = nil
                    association = nil
                    reviewing = true
                } label: {
                    Label("Review Proposals", systemImage: "tray")
                }
                .accessibilityIdentifier("inbox.reviewProposals")
                .padding(.horizontal, 16)
                .padding(.bottom, 8)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .sheet(isPresented: $reviewing) { review.interactiveDismissDisabled(loading || deciding != nil) }
        .onChange(of: reviewing) {
            if !reviewing && (held || relatedTo != nil) {
                held = false
                relatedTo = nil
                Task { await load() }
            }
        }
        .task(id: store.connection) {
            guard store.connection == .connected else { return }
            while !Task.isCancelled {
                if !reviewing { await load() }
                try? await Task.sleep(for: .seconds(30))
            }
        }
    }

    private var review: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Capture Proposals")
                .font(.headline)
            if relatedTo != nil && attachment == nil && association == nil {
                Button("All Proposals") {
                    relatedTo = nil
                    Task { await load() }
                }.disabled(loading || deciding != nil)
            } else if store.canSetAttention && attachment == nil && association == nil {
                Toggle("Hidden Proposals Only", isOn: $held)
                    .disabled(loading || deciding != nil)
                    .onChange(of: held) {
                        proposals = []
                        more = false
                        Task { await load() }
                    }
                if held {
                    Text("Hidden by a review rule. You can still inspect each proposal.")
                        .font(.caption)
                }
            }
            if let issue {
                Text(verbatim: issue)
                    .foregroundStyle(Color(.alertText))
                    .accessibilityIdentifier("inbox.proposalProblem")
            }
            if let attachment {
                chooseTask(for: attachment)
            } else if let association {
                chooseProposal(for: association)
            } else if proposals.isEmpty {
                Text("No Pending Proposals")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 12) {
                        ForEach(ProposalReviewGroup.groups(proposals)) { group in
                            reviewGroup(group)
                        }
                        if more {
                            Button("Next Page") { Task { await load(after: proposals.last?.id) } }
                                .disabled(loading || deciding != nil)
                        }
                    }
                    .padding(.trailing, 12)
                    .accessibilityElement(children: .contain)
                    .accessibilityLabel(Text("Capture Proposals"))
                }
            }
            HStack {
                Button("Refresh") {
                    attachment = nil
                    association = nil
                    Task { await load() }
                }
                .disabled(loading || deciding != nil)
                Spacer()
                Button("Done") { reviewing = false }
                    .disabled(loading || deciding != nil)
                    .keyboardShortcut(.cancelAction)
            }
        }
        .padding(16)
        .frame(width: 520, height: 420)
        .accessibilityIdentifier("inbox.proposals")
    }

    @ViewBuilder
    private func reviewGroup(_ group: ProposalReviewGroup) -> some View {
        switch group.id {
        case .rule(let name):
            Text(verbatim: name).font(.title3).accessibilityAddTraits(.isHeader)
            evidenceRows(group)
        case .individual:
            evidenceRows(group)
        case .candidate, .linked, .suggested:
            if group.proposals.count > 1 {
                DisclosureGroup {
                    evidenceRows(group)
                } label: {
                    groupTitle(group)
                }
            } else {
                groupTitle(group)
                evidenceRows(group)
            }
        }
    }

    private func evidenceRows(_ group: ProposalReviewGroup) -> some View {
        ForEach(group.proposals) { item in
            if let count = item.relatedCount, count > 1, relatedTo == nil {
                Button {
                    relatedTo = item.id
                    Task { await load() }
                } label: {
                    HStack {
                        Text("Review Related Proposals")
                        Text(count, format: .number)
                    }
                }
                .disabled(loading || deciding != nil)
            }
            proposalRow(item)
            Divider()
        }
    }

    private func groupTitle(_ group: ProposalReviewGroup) -> some View {
        HStack {
            VStack(alignment: .leading) {
                switch group.id {
                case .linked:
                    Text("Linked Task")
                    if let task = group.proposals.first?.candidate?.task { Text(verbatim: task.title) }
                case .suggested:
                    Text("Possible Task Match")
                    if let task = group.proposals.first?.matchingTask { Text(verbatim: task.title) }
                case .candidate, .rule, .individual:
                    Text("Related Proposals")
                }
            }
            .font(.headline)
            Spacer()
            Text(group.proposals.first?.relatedCount ?? group.proposals.count, format: .number)
                .accessibilityLabel(Text("Capture Proposals"))
                .accessibilityValue(Text(group.proposals.first?.relatedCount ?? group.proposals.count, format: .number))
        }
    }

    private func proposalRow(_ item: IPC.ListedProposal) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(verbatim: item.evidence.title)
                .font(.headline)
            Text(verbatim: item.source.provider + " · " + item.source.resource)
                .foregroundStyle(.secondary)
                .font(.caption)
            if let id = item.source.connectionID {
                AttentionRuleButton(scope: "source", id: id) { await load() }
                    .disabled(loading || deciding != nil)
            }
            if let organizationID = item.source.organizationID {
                Text(verbatim: store.organizationName(organizationID) ?? String(localized: "Unknown Organization"))
                    .foregroundStyle(.secondary)
                    .font(.caption)
            }
            if let excerpt = item.evidence.excerpt {
                Text(verbatim: excerpt + (item.evidence.excerptTruncated == true ? "…" : ""))
                    .textSelection(.enabled)
            }
            if let url = item.evidence.url.flatMap({ URL(string: $0) }),
                ["https", "http"].contains(url.scheme), url.host() != nil, url.user() == nil, url.password() == nil
            {
                Link("View Source", destination: url)
            }
            if let date = item.evidence.dueDate,
                let day = try? Date("\(date)T00:00:00Z", strategy: .iso8601)
            {
                LabeledContent(
                    "Source Due Date",
                    value: day.formatted(Date.FormatStyle(date: .long, time: .omitted, timeZone: .gmt)))
            } else if let due = item.evidence.dueAt {
                LabeledContent("Source Due Date", value: due.date.formatted())
            }
            if store.canAnalyzeProposal(item), let revision = item.evidence.revision {
                let linked = item.candidate?.task
                ProposalAnalysisView(item: item)
                    .id([
                        item.id, String(item.proposal.revision), String(revision), linked?.id ?? "",
                        String(linked?.revision ?? 0),
                    ])
            }
            if let linked = item.candidate?.task {
                Label(linked.title, systemImage: "link").font(.caption)
                if let urgency = linked.urgency {
                    LabeledContent("Urgency", value: urgency.title).font(.caption)
                }
            }
            HStack {
                proposalActions(item)
                Button("Dismiss") { Task { await decide(item, .dismiss) } }
            }
            .disabled(loading || deciding != nil)
        }
    }

    @ViewBuilder
    private func proposalActions(_ item: IPC.ListedProposal) -> some View {
        if let linked = item.candidate?.task {
            Button("Attach to Linked Task") {
                Task { await decide(item, .attach(task: linked.id, revision: linked.revision)) }
            }
            .accessibilityHint(Text(verbatim: linked.title))
        } else if item.candidate?.taskID != nil {
            Text("Linked Task Unavailable").foregroundStyle(.secondary)
        } else {
            Button("Add to Inbox") { Task { await decide(item, .accept) } }
            if store.canAttachProposal {
                Button("Attach to Task…") {
                    taskQuery = ""
                    target = item.matchingTask.map { ($0.id, $0.revision) }
                    attachment = item
                }
            }
        }
        if store.canReviewProposalIdentity {
            Menu("Related Proposals") {
                if item.candidate != nil {
                    Button("Review Separately") { Task { await decide(item, .separate) } }
                } else {
                    Button("Associate with Proposal…") {
                        association = item
                        anchors = []
                        moreAnchors = false
                        Task { await loadAnchors() }
                    }
                }
            }
        }
    }

    private func chooseProposal(for item: IPC.ListedProposal) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(verbatim: item.evidence.title).font(.headline)
            List(anchors.filter { $0.id != item.id }) { anchor in
                Button {
                    Task { await decide(item, .associate(anchor: anchor.id, revision: anchor.proposal.revision)) }
                } label: {
                    VStack(alignment: .leading, spacing: 2) {
                        Text(verbatim: anchor.evidence.title)
                        Text(verbatim: anchor.source.provider + " · " + anchor.source.resource)
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
            .accessibilityLabel(Text("Associate with Proposal…"))
            .disabled(loading || deciding != nil)
            HStack {
                Button("Cancel") { association = nil }
                if moreAnchors { Button("Next Page") { Task { await loadAnchors(after: anchors.last?.id) } } }
                Button("First Page") { Task { await loadAnchors() } }
            }.disabled(loading || deciding != nil)
        }
    }

    private func chooseTask(for item: IPC.ListedProposal) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(verbatim: item.evidence.title).font(.headline)
            if let match = item.matchingTask {
                Button {
                    target = (match.id, match.revision)
                } label: {
                    VStack(alignment: .leading, spacing: 4) {
                        Label("Exact Source Match", systemImage: "link")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                        HStack {
                            Text(verbatim: match.title)
                            Spacer()
                            Text(match.status.title).foregroundStyle(.secondary)
                        }
                    }
                }
                .accessibilityAddTraits(target?.id == match.id ? [.isSelected] : [])
            }
            TextField("Search Tasks", text: $taskQuery)
            List {
                ForEach(store.rows(.all, matching: TaskSearch(taskQuery))) { row in
                    Button {
                        target = store.known(row.id).map { ($0.id, $0.revision) }
                    } label: {
                        Label(
                            row.title,
                            systemImage: target?.id == row.id ? "checkmark.circle.fill" : "circle")
                    }
                    .buttonStyle(.plain)
                    .accessibilityAddTraits(target?.id == row.id ? [.isSelected] : [])
                }
            }
            .accessibilityLabel(Text("Existing Tasks"))
            HStack {
                Button("Cancel") { attachment = nil }
                    .disabled(deciding != nil)
                Spacer()
                Button("Attach Evidence") {
                    guard let target else { return }
                    Task { await decide(item, .attach(task: target.id, revision: target.revision)) }
                }
                .disabled(target == nil || deciding != nil)
            }
        }
    }

    private func loadAnchors(after id: String? = nil) async {
        guard !loading, let selected = association?.id else { return }
        loading = true
        defer { loading = false }
        do {
            let page = try await store.pendingProposals(after: id)
            guard association?.id == selected else { return }
            anchors = page?.proposals ?? []
            moreAnchors = page?.more == true
            issue = nil
        } catch {
            issue = String(localized: "Couldn’t Load Proposals")
        }
    }

    private func load(after id: String? = nil) async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        do {
            let filter = held
            let related = relatedTo
            let page = try await store.pendingProposals(after: id, held: filter, relatedTo: related)
            var hidden = held && page?.proposals.isEmpty == false
            if store.canSetAttention && !held && page?.proposals.isEmpty == true {
                let other = try await store.pendingProposals(held: true)
                hidden = other?.proposals.isEmpty == false
            }
            try Task.checkCancellation()
            guard filter == held, related == relatedTo, id == nil || page?.proposals.isEmpty != true else {
                loading = false
                await load()
                return
            }
            hasHeld = hidden
            proposals = page?.proposals ?? []
            more = page?.more ?? false
            issue = nil
        } catch {
            if reviewing && !Task.isCancelled {
                issue = String(localized: "Couldn’t Load Proposals")
            }
        }
    }

    private func decide(_ item: IPC.ListedProposal, _ decision: TaskStore.ProposalDecision) async {
        guard deciding == nil, !loading else { return }
        deciding = item.id
        defer { deciding = nil }
        let pending = PendingDecision(proposal: item.id, revision: item.proposal.revision, decision: decision)
        let key = decisionKeys[pending] ?? UUID().uuidString.lowercased()
        decisionKeys[pending] = key
        do {
            try await store.decideProposal(item, decision, key: key)
            attachment = nil
            association = nil
            decisionKeys = decisionKeys.filter { $0.key.proposal != item.id }
            issue = nil
            if relatedTo != nil {
                relatedTo = nil
                await load()
                return
            }
            let reload =
                switch decision {
                case .associate, .separate: true
                default: item.candidate != nil || (item.relatedCount ?? 1) > 1
                }
            if reload {
                await load()
            } else {
                proposals.removeAll { $0.id == item.id }
                if proposals.isEmpty { await load() }
            }
        } catch let error as CallError where error.code == .revisionConflict || error.code == .notFound {
            await load()
            attachment = nil
            association = nil
            if case .attach = decision {
                issue = String(localized: "The Task or Proposal Changed. Review It Again.")
            } else {
                issue = String(localized: "This Proposal Changed. Review It Again.")
            }
        } catch {
            if item.candidate != nil { await load() }
            issue = String(localized: "Couldn’t Save the Proposal Decision")
        }
    }
}
