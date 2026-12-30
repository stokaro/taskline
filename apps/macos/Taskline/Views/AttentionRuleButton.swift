import SwiftUI
import TasklineKit

struct AttentionRuleButton: View {
    let scope: String
    let id: String
    let reload: @MainActor () async -> Void
    @Environment(TaskStore.self) private var store
    @State private var editing = false

    var body: some View {
        if store.canSetAttention {
            Button {
                editing = true
            } label: {
                if scope == "source" { Text("Source Review Rule") } else { Text("Review Rule") }
            }
            .accessibilityIdentifier("attention.edit")
            .sheet(isPresented: $editing) {
                AttentionRuleEditor(scope: scope, id: id, reload: reload)
            }
        }
    }
}

private struct AttentionRuleEditor: View {
    let scope: String
    let id: String
    let reload: @MainActor () async -> Void
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var current: IPC.AttentionRule?
    @State private var previous: IPC.AttentionRule?
    @State private var treatment = "surface"
    @State private var reason = ""
    @State private var expires = false
    @State private var expiry = Date().addingTimeInterval(86_400)
    @State private var ready = false
    @State private var busy = false
    @State private var problem: LocalizedStringResource?

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Review Rule").font(.headline)
            if scope == "source" {
                Text("Applies to all resources on this connection. Digest only affects context changes.")
            } else {
                Text("Applies to routine changes on this topic.")
            }
            Text("Deadlines, urgent tasks and changes to cited evidence stay in review.")
                .font(.caption).foregroundStyle(Color(.secondaryText))
            if let problem {
                Text(problem).foregroundStyle(Color(.alertText))
                Button("Reload Rule") { Task { await load() } }
            }
            if ready {
                controls
                if let current { history(current) }
            }
            HStack {
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                Spacer()
                Button("Save") {
                    let note = reason.trimmingCharacters(in: .whitespacesAndNewlines)
                    save(
                        .choose(treatment: treatment, reason: note.isEmpty ? nil : note, until: expires ? expiry : nil))
                }
                .keyboardShortcut(.defaultAction)
                .disabled(!ready || reason.count > 200 || (expires && expiry <= Date.now))
            }
        }
        .padding(20)
        .frame(width: 440)
        .fixedSize(horizontal: false, vertical: true)
        .disabled(busy)
        .interactiveDismissDisabled(busy)
        .task { await load() }
    }

    private var controls: some View {
        VStack(alignment: .leading, spacing: 10) {
            Picker("Routine Updates", selection: $treatment) {
                Text("Show in Review").tag("surface")
                Text("Digest Only").tag("digest")
                Text("Hide from Review and Digests").tag("suppress")
            }
            TextField("Optional Reason", text: $reason)
            if reason.count > 200 { Text("Use up to 200 characters.").foregroundStyle(Color(.alertText)) }
            Toggle("Expire This Rule", isOn: $expires)
            if expires {
                DatePicker("Until", selection: $expiry)
            }
        }
    }

    @ViewBuilder private func history(_ rule: IPC.AttentionRule) -> some View {
        Divider()
        LabeledContent("Revision", value: rule.revision.formatted())
        if let date = rule.until?.date, date <= Date.now {
            Text("Expired").foregroundStyle(Color(.secondaryText))
        }
        if let previous {
            LabeledContent("Previous Rule") {
                switch previous.treatment {
                case "digest": Text("Digest Only")
                case "suppress": Text("Hide from Review and Digests")
                default: Text("Show in Review")
                }
            }
            if let note = previous.reason { Text(verbatim: note).font(.caption) }
            if let date = previous.until?.date { LabeledContent("Until", value: date.formatted()) }
            Button("Restore Previous Rule") { save(.restore(revision: previous.revision)) }
                .disabled(previous.until.map { $0.date <= Date.now } ?? false)
        } else if rule.revision == 1 && rule.treatment != "surface" {
            Button("Return to Review") { save(.choose(treatment: "surface", reason: nil, until: nil)) }
        }
    }

    private func load() async {
        guard !busy else { return }
        busy = true
        ready = false
        defer { busy = false }
        do {
            current = try await store.attentionRule(scope: scope, id: id)
            previous = nil
            if let current, current.revision > 1 {
                previous = try await store.attentionRule(scope: scope, id: id, revision: current.revision - 1)
            }
            treatment = current?.treatment ?? "surface"
            reason = current?.reason ?? ""
            expires = current?.until != nil
            expiry = current?.until?.date ?? Date.now.addingTimeInterval(86_400)
            problem = nil
            ready = true
        } catch {
            problem = "Could not load this review rule."
        }
    }

    private func save(_ choice: TaskStore.AttentionChoice) {
        guard !busy, ready else { return }
        busy = true
        Task {
            defer { busy = false }
            do {
                try await store.setAttention(scope: scope, id: id, expected: current?.revision ?? 0, choice: choice)
                await reload()
                dismiss()
            } catch {
                problem = "Could not save this rule. Reload to review the latest version."
            }
        }
    }
}
