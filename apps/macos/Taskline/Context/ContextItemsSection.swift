import SwiftUI
import TasklineKit

struct ContextItemsSection: View {
    let target: ContextRef
    let snapshot: IPC.ContextSnapshot?
    @Environment(TaskStore.self) private var store
    @State private var expanded = false
    @State private var loaded = false
    @State private var items: [IPC.ContextItemView] = []
    @State private var more = false
    @State private var problem: String?
    @State private var loading = false
    @State private var draft: Draft?
    @State private var history: IPC.ContextItemView?

    var body: some View {
        SectionDisclosure(title: "Facts and Decisions", identifier: "context.facts", expanded: $expanded) {
            VStack(alignment: .leading, spacing: 8) {
                if let problem {
                    Text(problem).font(.caption).foregroundStyle(Color(.secondaryText))
                }
                if let history {
                    historyView(history)
                } else if draft != nil {
                    editor
                } else {
                    listing
                }
            }
            .padding(.top, 6)
        }
        .task(id: expanded) {
            if expanded && !loaded { await load() }
        }
    }

    private var listing: some View {
        VStack(alignment: .leading, spacing: 8) {
            ForEach(visibleItems) { view in
                HStack(alignment: .top, spacing: 8) {
                    statement(view)
                    Spacer(minLength: 8)
                    Button("Review…") {
                        problem = nil
                        draft = Draft(item: view.item)
                    }
                    .accessibilityLabel(Text("Review \(view.item.statement.text)"))
                }
            }
            HStack {
                Button("Add Fact or Decision…") {
                    problem = nil
                    draft = Draft(item: nil)
                }
                .accessibilityIdentifier("context.fact.add")
                if more { Button("Load More") { Task { await load(after: items.last?.id) } } }
                Button("Refresh") { Task { await load() } }
                if loading { ProgressView().controlSize(.small).accessibilityLabel(Text("Loading")) }
            }
            .disabled(loading)
        }
    }

    private var visibleItems: [IPC.ContextItemView] {
        if loaded { return items }
        guard let snapshot else { return [] }
        return snapshot.knowledge + snapshot.uncertain
    }

    private var editor: some View {
        VStack(alignment: .leading, spacing: 8) {
            Picker("Type", selection: draftBinding(\.statement.kind, default: .fact)) {
                ForEach(IPC.ContextItemKind.allCases, id: \.self) { Text(kindTitle($0)).tag($0) }
            }
            .disabled(draft?.item != nil || loading)
            Picker("Interpretation", selection: draftBinding(\.statement.state, default: .proposed)) {
                ForEach(IPC.ContextItemState.allCases, id: \.self) { Text(stateTitle($0)).tag($0) }
            }
            TextField("Fact or Decision", text: draftBinding(\.statement.text, default: ""), axis: .vertical)
                .lineLimit(2...5)
                .accessibilityIdentifier("context.fact.text")
            TextField("Reason", text: reasonBinding, axis: .vertical).lineLimit(1...3)
            HStack {
                Button("Save") { Task { await save() } }
                    .disabled(draft?.canSave != true)
                    .accessibilityIdentifier("context.fact.save")
                Button("Cancel") {
                    draft = nil
                    problem = nil
                }
                if let item = draft?.item, item.revision > 1 {
                    Button("Previous Version") { Task { await showHistory(item, at: item.revision - 1) } }
                }
            }
        }
        .disabled(loading)
    }

    private func historyView(_ view: IPC.ContextItemView) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            statement(view)
            Text("Version \(view.item.revision)").font(.caption)
            HStack {
                if view.item.revision > 1 {
                    Button("Previous Version") { Task { await showHistory(view.item, at: view.item.revision - 1) } }
                }
                Button("Back to Review") {
                    history = nil
                    problem = nil
                }
            }
            .disabled(loading)
        }
    }

    private func statement(_ view: IPC.ContextItemView) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(view.item.statement.text).textSelection(.enabled)
            Text("\(stateTitle(view.item.statement.state)) · \(verificationTitle(view.verification))")
                .font(.caption).foregroundStyle(Color(.secondaryText))
            ContextWindowLabel(view: view)
            if let reason = view.item.statement.reason { Text(reason).font(.caption) }
        }
    }

    private func load(after id: String? = nil) async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        do {
            let page = try await store.contextItems(for: target, after: id)
            if Task.isCancelled { return }
            items = id == nil ? page.items : items + page.items
            more = page.more
            loaded = true
            problem = nil
        } catch {
            if !Task.isCancelled { problem = String(localized: "Could not load facts and decisions.") }
        }
    }

    private func save() async {
        guard var draft, draft.canSave, !loading else { return }
        let key = draft.keyForAttempt()
        self.draft = draft
        loading = true
        do {
            try await store.recordContextItem(draft.statement, for: target, replacing: draft.item, key: key)
            self.draft = nil
            loading = false
            await load()
        } catch let error as CallError where error.code == .revisionConflict {
            loading = false
            problem = String(localized: "The fact or its evidence changed. Review the current version before saving.")
        } catch {
            loading = false
            problem = String(localized: "Could not save this fact or decision.")
        }
    }

    private func showHistory(_ item: IPC.ContextItem, at revision: Int64) async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        do {
            history = try await store.contextItem(id: item.id, revision: revision)
            problem = nil
        } catch {
            problem = String(localized: "Could not load this version.")
        }
    }

    private func draftBinding<T>(_ field: WritableKeyPath<Draft, T>, default fallback: T) -> Binding<T> {
        Binding(get: { draft?[keyPath: field] ?? fallback }, set: { draft?[keyPath: field] = $0 })
    }

    private var reasonBinding: Binding<String> {
        Binding(get: { draft?.statement.reason ?? "" }, set: { draft?.statement.reason = $0.isEmpty ? nil : $0 })
    }

    private struct Draft {
        let item: IPC.ContextItem?
        var statement: IPC.ContextStatement
        private var attempted: IPC.ContextStatement?
        private var key = UUID().uuidString.lowercased()

        init(item: IPC.ContextItem?) {
            self.item = item
            statement = item?.statement ?? .init(kind: .fact, state: .current, text: "")
            // Only a new, explicit conflict review may retain a value. A
            // revision of the decision (including retraction) releases it.
            statement.keepField = nil
            statement.taskRevision = nil
        }

        var canSave: Bool {
            guard !statement.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return false }
            switch statement.state {
            case .current, .proposed: return true
            case .disputed, .superseded, .retracted:
                return !(statement.reason ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            }
        }

        mutating func keyForAttempt() -> String {
            if let attempted, attempted != statement { key = UUID().uuidString.lowercased() }
            attempted = statement
            return key
        }
    }

    private func kindTitle(_ kind: IPC.ContextItemKind) -> String {
        switch kind {
        case .fact: String(localized: "Fact")
        case .decision: String(localized: "Decision")
        }
    }

    private func stateTitle(_ state: IPC.ContextItemState) -> String {
        switch state {
        case .proposed: String(localized: "Proposed")
        case .current: String(localized: "Current")
        case .disputed: String(localized: "Disputed")
        case .superseded: String(localized: "Superseded")
        case .retracted: String(localized: "Retracted")
        }
    }

    private func verificationTitle(_ verification: IPC.ContextVerification) -> String {
        switch verification {
        case .current: String(localized: "Verified")
        case .due: String(localized: "Needs Verification")
        case .unknown: String(localized: "Verification Unknown")
        }
    }
}

struct ContextWindowLabel: View {
    let view: IPC.ContextItemView

    var body: some View {
        if view.outsideWindow == "future", let from = view.item.statement.effectiveFrom {
            LabeledContent("Applies From") {
                Text(from.date, format: .dateTime.year().month().day().hour().minute())
            }
            .font(.caption)
        } else if view.outsideWindow == "expired", let until = view.item.statement.effectiveUntil {
            LabeledContent("Expired On") {
                Text(until.date, format: .dateTime.year().month().day().hour().minute())
            }
            .font(.caption)
        }
    }
}
