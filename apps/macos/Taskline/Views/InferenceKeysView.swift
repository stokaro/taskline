import Foundation
import SwiftUI
import TasklineKit

struct InferenceKeysView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var credentials: [InferenceCredential] = []
    @State private var problem: String?
    @State private var loading = true
    @State private var editor: Editor?
    @State private var changing = false
    @State private var deleting: InferenceCredential?

    private enum Editor: Identifiable {
        case add
        case budget(InferenceCredential)
        case modify(InferenceCredential, KeyChange)

        var id: String {
            switch self {
            case .add: "add"
            case .budget(let credential), .modify(let credential, _): credential.id
            }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("AI Keys").font(.title3)
            if loading {
                ProgressView()
            } else if credentials.isEmpty && problem == nil {
                Text("No AI keys configured.")
                    .accessibilityIdentifier("inference.empty")
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 10) {
                        ForEach(credentials) { credential in
                            row(credential)
                            Divider()
                        }
                    }
                }
            }
            if let problem {
                Text(verbatim: problem).foregroundStyle(.red)
            }
            HStack {
                Button("Add AI Key…") { editor = .add }
                    .accessibilityIdentifier("inference.add")
                Button("Refresh Status") { Task { await refresh() } }
                    .disabled(changing)
                Spacer()
                Button("Close") { dismiss() }.keyboardShortcut(.cancelAction)
            }
        }
        .padding(18)
        .frame(width: 520, height: 340)
        .hostingViewLabel(String(localized: "AI Keys"))
        .accessibilityHidden(editor != nil)
        .task { await refresh() }
        .sheet(item: $editor) { editor in
            switch editor {
            case .add:
                AddInferenceKeyView { await refresh() }
            case .budget(let credential):
                InferenceBudgetView(credential: credential) { await refresh() }
            case .modify(let credential, let mode):
                ModifyInferenceKeyView(credential: credential, mode: mode) { await refresh() }
            }
        }
        .alert(
            "Delete AI Key?",
            isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }),
            presenting: deleting
        ) { credential in
            Button("Delete Key", role: .destructive) { change(credential, .delete) }
            Button("Cancel", role: .cancel) {}
        } message: { credential in
            Text("Taskline will remove the stored key for “\(credential.name)”.")
        }
    }

    private func row(_ credential: InferenceCredential) -> some View {
        let now = Date.now
        return VStack(alignment: .leading, spacing: 5) {
            HStack {
                Text(verbatim: credential.name).fontWeight(.medium)
                Text(verbatim: InferenceProvider(rawValue: credential.provider)?.title ?? credential.provider)
                    .foregroundStyle(.secondary)
                Spacer()
                actions(credential)
            }
            HStack {
                if let id = credential.organizationID {
                    Text(verbatim: store.organizationName(id) ?? id)
                } else {
                    Text("General Key")
                }
                if !credential.health.usable || credential.budget.deferral(at: now) == nil {
                    Text(status(credential))
                }
                if let paused = credential.pausedUntil, credential.state == "paused" {
                    Text(paused.date, style: .relative)
                } else if let retry = credential.health.nextRetryAt, !credential.health.usable {
                    Text(retry.date, style: .relative)
                }
            }
            .font(.caption)
            .foregroundStyle(.secondary)
            keyDetails(credential, at: now)
                .font(.caption)
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("inference.key")
    }

    @ViewBuilder private func keyDetails(_ key: InferenceCredential, at now: Date) -> some View {
        let budget = key.budget
        if let success = key.health.lastSuccessAt {
            LabeledContent("Last Successful Request", value: success.date.formatted())
        }
        if let failure = key.health.lastFailure {
            LabeledContent("Last Key Error") { Text(failureLabel(failure)) }
        }
        if let count = key.health.failureCount, count > 0 {
            LabeledContent("Consecutive Failures", value: count.formatted())
        }
        LabeledContent("Tokens Used", value: budget.currentSpent(at: now).formatted())
        if budget.reserved > 0 {
            LabeledContent("Tokens Reserved", value: budget.reserved.formatted())
        }
        if budget.windowTokens > 0 {
            LabeledContent("Token Limit", value: budget.windowTokens.formatted())
        }
        if key.health.usable, let reason = budget.deferral(at: now) {
            VStack(alignment: .leading) {
                switch reason {
                case .busy:
                    Text("New requests will wait for a running request to finish.")
                case .tokens(let reset):
                    Text("New requests will wait for available tokens.")
                    if let reset {
                        LabeledContent("Next Budget Window", value: reset.formatted())
                    }
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("inference.deferred")
        }
    }

    private func failureLabel(_ code: String) -> LocalizedStringKey {
        switch code {
        case "quota": "Provider Quota Reached"
        case "credential": "Key Rejected"
        case "rate_limit": "Rate Limited"
        case "transient": "Temporary Connection or Provider Error"
        case "uncertain": "Request Outcome Unknown"
        default: "Unknown Key Error"
        }
    }

    private func status(_ credential: InferenceCredential) -> LocalizedStringKey {
        switch credential.state {
        case "paused": return "Paused"
        case "disabled": return "Disabled"
        default: break
        }
        switch credential.health.state {
        case "healthy": return "Available"
        case "needs_attention": return "Needs Attention"
        case "backoff": return "Waiting to Retry"
        case "probe_in_flight": return "Checking…"
        default: return "Awaiting First Use"
        }
    }

    @ViewBuilder private func actions(_ credential: InferenceCredential) -> some View {
        Menu("Key Actions") {
            Button("Edit Budget…") { editor = .budget(credential) }
            Button("Replace API Key…") { editor = .modify(credential, .replace) }
            if credential.state == "paused" {
                Button("Resume Key") { change(credential, .resume) }
                Button("Resume and Retry") { change(credential, .resumeAndRetry) }
            } else if credential.state == "disabled" {
                Button("Enable Key") { change(credential, .enable) }
                Button("Enable and Retry") { change(credential, .enableAndRetry) }
            } else {
                Button("Pause Until…") { editor = .modify(credential, .pause) }
                Button("Disable Key") { change(credential, .disable) }
                if credential.health.state == "backoff" || credential.health.state == "needs_attention" {
                    Button("Clear Key Backoff") { change(credential, .retry) }
                }
            }
            Divider()
            Button("Delete Key…", role: .destructive) { deleting = credential }
        }
        .fixedSize()
        .disabled(changing)
    }

    private func change(_ credential: InferenceCredential, _ action: InferenceCredentialAction) {
        guard !changing else { return }
        changing = true
        Task {
            defer { changing = false }
            do {
                try await store.changeInferenceCredential(credential, action: action)
                await refresh()
            } catch {
                await refresh()
                problem = String(localized: "Could not change this AI key.")
            }
        }
    }

    private func refresh() async {
        do {
            credentials = try await store.inferenceCredentials().filter { $0.state != "deleted" }
            problem = nil
        } catch {
            problem = String(localized: "Could not load AI key status.")
        }
        loading = false
    }
}

private enum KeyChange {
    case pause, replace
}

private struct ModifyInferenceKeyView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var date = Date.now.addingTimeInterval(3600)
    @State private var secret = ""
    @State private var key = UUID().uuidString.lowercased()
    @State private var saving = false
    @State private var problem: String?
    let credential: InferenceCredential
    let mode: KeyChange
    let updated: () async -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(verbatim: credential.name).font(.headline)
            if mode == .pause {
                DatePicker("Pause Until", selection: $date, in: Date.now...)
                    .onChange(of: date) { key = UUID().uuidString.lowercased() }
            } else {
                SecureField("Replacement API Key", text: $secret)
                    .onChange(of: secret) { key = UUID().uuidString.lowercased() }
            }
            if let problem {
                Text(verbatim: problem).foregroundStyle(.red)
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save") { Task { await save() } }
                    .keyboardShortcut(.defaultAction)
                    .disabled(mode == .replace && secret.isEmpty)
            }
        }
        .padding(18)
        .frame(width: 390)
        .disabled(saving)
        .interactiveDismissDisabled(saving)
    }

    private func save() async {
        guard !saving else { return }
        if mode == .pause && date <= .now {
            problem = String(localized: "Choose a future pause end time.")
            return
        }
        let action: InferenceCredentialAction = mode == .pause ? .pause(until: Timestamp(date)) : .replaceSecret(secret)
        problem = nil
        saving = true
        defer { saving = false }
        do {
            try await store.changeInferenceCredential(credential, action: action, key: key)
            secret = ""
            await updated()
            dismiss()
        } catch {
            problem = String(localized: "Could not change this AI key.")
        }
    }
}

private struct InferenceBudgetView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var seconds: String
    @State private var tokens: String
    @State private var concurrent: String
    @State private var saving = false
    @State private var problem: String?
    let credential: InferenceCredential
    let updated: () async -> Void

    init(credential: InferenceCredential, updated: @escaping () async -> Void) {
        self.credential = credential
        self.updated = updated
        _seconds = State(initialValue: String(credential.budget.windowSeconds))
        _tokens = State(initialValue: String(credential.budget.windowTokens))
        _concurrent = State(initialValue: String(credential.budget.maxInFlight))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(verbatim: credential.name).font(.headline)
            Form {
                TextField("Budget Window in Seconds", text: $seconds)
                TextField("Token Limit", text: $tokens)
                TextField("Concurrent Request Limit", text: $concurrent)
                Text("Use 0 for unlimited tokens or concurrent requests.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            if let problem {
                Text(verbatim: problem).foregroundStyle(.red)
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save") { Task { await save() } }.keyboardShortcut(.defaultAction)
            }
        }
        .padding(18)
        .frame(width: 400)
        .disabled(saving)
        .interactiveDismissDisabled(saving)
    }

    private func save() async {
        guard !saving else { return }
        guard let window = Int64(seconds), (60...2_678_400).contains(window),
            let limit = Int64(tokens), limit >= 0, let count = Int(concurrent), count >= 0
        else {
            problem = String(localized: "Enter a window from 60 seconds to 31 days and nonnegative limits.")
            return
        }
        problem = nil
        saving = true
        defer { saving = false }
        do {
            try await store.setInferenceBudget(
                for: credential, windowSeconds: window, windowTokens: limit, maxInFlight: count)
            await updated()
            dismiss()
        } catch {
            problem = String(localized: "Could not save this budget. Close and refresh the key status.")
        }
    }
}

private struct AddInferenceKeyView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var provider = InferenceProvider.openai
    @State private var name = ""
    @State private var organizationID: String?
    @State private var models = ""
    @State private var endpoint = ""
    @State private var secret = ""
    @State private var idempotencyKey = UUID().uuidString.lowercased()
    @State private var submitted: InferenceCredentialConfiguration?
    @State private var problem: String?
    @State private var saving = false
    let added: () async -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Form {
                TextField("Name", text: $name)
                Picker("Provider", selection: $provider) {
                    ForEach(InferenceProvider.allCases, id: \.self) { provider in
                        Text(verbatim: provider.title).tag(provider)
                    }
                }
                Picker("Organization", selection: $organizationID) {
                    Text("General Key").tag(nil as String?)
                    ForEach(store.organizationRows) { org in
                        Text(verbatim: org.name).tag(Optional(org.id))
                    }
                }
                if organizationID == nil {
                    Text("General keys can process personal notes and notes from any organization.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                TextField("Model Names", text: $models)
                TextField("Provider Endpoint", text: $endpoint)
                SecureField("API Key", text: $secret)
                    .onChange(of: secret) { idempotencyKey = UUID().uuidString.lowercased() }
            }
            .disabled(saving)
            if let problem {
                Text(verbatim: problem).foregroundStyle(.red)
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save") { Task { await save() } }
                    .keyboardShortcut(.defaultAction)
                    .disabled(!ready)
            }
            .disabled(saving)
        }
        .padding(18)
        .frame(width: 390)
        .interactiveDismissDisabled(saving)
    }

    private var ready: Bool {
        !name.isEmpty && !models.isEmpty && !endpoint.isEmpty && !secret.isEmpty
    }

    private func save() async {
        guard !saving, ready else { return }
        let configuration = InferenceCredentialConfiguration(
            name: name, provider: provider, organizationID: organizationID,
            models: models.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }, endpoint: endpoint)
        if let submitted, submitted != configuration {
            idempotencyKey = UUID().uuidString.lowercased()
        }
        submitted = configuration
        saving = true
        problem = nil
        defer { saving = false }
        do {
            try await store.addInferenceCredential(configuration, secret: secret, key: idempotencyKey)
            secret = ""
            await added()
            dismiss()
        } catch let error as CallError where error.code == .validationFailed {
            problem = String(localized: "Check the key name, models, and provider endpoint.")
        } catch {
            problem = String(localized: "Could not save this AI key. Try again.")
        }
    }
}

extension InferenceProvider {
    fileprivate var title: String {
        switch self {
        case .anthropic: "Anthropic"
        case .openai: "OpenAI"
        }
    }
}
