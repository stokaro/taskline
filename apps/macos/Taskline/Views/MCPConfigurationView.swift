import SwiftUI
import TasklineKit

struct MCPRegistrationView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    let created: (IPC.SourceConnection) -> Void
    @State private var organization = ""
    @State private var provider = "github"
    @State private var account = ""
    @State private var resource = ""
    @State private var saving = false
    @State private var failed = false
    @State private var request = UUID().uuidString.lowercased()

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Add Connection").font(.headline)
            Form {
                Picker("Organization", selection: $organization) {
                    Text("Personal").tag("")
                    ForEach(store.organizationRows) { item in
                        Text(verbatim: item.name).tag(item.id)
                    }
                }
                TextField("Provider", text: $provider)
                TextField("Account", text: $account)
                TextField("Resource", text: $resource)
            }
            .disabled(saving)
            .onChange(of: [organization, provider, account, resource]) { _, _ in
                request = UUID().uuidString.lowercased()
            }
            Text("Register the source first. Configure its server and credentials separately.")
                .foregroundStyle(.secondary)
            if failed {
                Text("Could not register this source. Check the provider, account and resource.")
                    .foregroundStyle(Color(.alertText))
            }
            HStack {
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction).disabled(saving)
                Spacer()
                Button("Add Connection") { save() }
                    .accessibilityIdentifier("mcp.register")
                    .keyboardShortcut(.defaultAction)
                    .disabled(saving || provider.isEmpty || account.isEmpty || resource.isEmpty)
            }
        }
        .padding()
        .frame(width: 440)
        .interactiveDismissDisabled(saving)
    }

    private func save() {
        saving = true
        Task {
            defer { saving = false }
            do {
                let source = try await store.addMCPSource(
                    provider: provider, account: account, resource: resource,
                    organizationID: organization.isEmpty ? nil : organization, requestID: request)
                created(source)
                dismiss()
            } catch {
                failed = true
            }
        }
    }
}

struct MCPConfigurationView: View {
    @Environment(\.dismiss) private var dismiss
    let supportsCollection: Bool
    let save: (String) -> Void
    @State private var http = true
    @State private var endpoint = ""
    @State private var clientID = ""
    @State private var issuer = ""
    @State private var clientSecret = ""
    @State private var redirectPort = ""
    @State private var executable = ""
    @State private var directory = ""
    @State private var arguments = ""
    @State private var environment = ""
    @State private var collect = ""
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Configure MCP").font(.headline)
            Picker("Transport", selection: $http) {
                Text(verbatim: "Streamable HTTP").tag(true)
                Text(verbatim: "stdio").tag(false)
            }
            .pickerStyle(.segmented)
            Form {
                if http {
                    TextField("HTTPS endpoint", text: $endpoint)
                    TextField("OAuth client ID (optional)", text: $clientID)
                    if !clientID.isEmpty {
                        TextField("OAuth issuer", text: $issuer)
                        SecureField("Client secret (optional)", text: $clientSecret)
                        TextField("Callback port (optional)", text: $redirectPort)
                    }
                } else {
                    TextField("Executable path", text: $executable)
                    TextField("Working directory", text: $directory)
                    TextField("Arguments as a JSON array", text: $arguments)
                    SecureField("Environment as a JSON array", text: $environment)
                }
                if supportsCollection {
                    TextField("Collection tool (optional)", text: $collect)
                }
            }
            Text("Scheduled collection needs a Slack or Jira window tool. Other connections are for model runs.")
                .fixedSize(horizontal: false, vertical: true)
            if !http {
                Text("Only run a trusted program. Pass credentials as environment entries such as NAME=value.")
            }
            Text("Saving replaces the private configuration. Stored secrets are never displayed.")
                .foregroundStyle(.secondary)
            if failed { Text("Check the settings and try again.").foregroundStyle(Color(.alertText)) }
            HStack {
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                Spacer()
                Button("Save") { submit() }.accessibilityIdentifier("mcp.save")
                    .disabled(http ? endpoint.isEmpty : executable.isEmpty || directory.isEmpty)
            }
        }
        .padding()
        .frame(width: 470)
    }

    private func strings(_ input: String) throws -> [String] {
        if input.isEmpty { return [] }
        return try JSONDecoder().decode([String].self, from: Data(input.utf8))
    }

    private func submit() {
        do {
            var profile: [String: Any] = ["collect_tool": collect]
            if http {
                profile["endpoint"] = endpoint
                if !clientID.isEmpty {
                    profile["client_id"] = clientID
                    profile["issuer"] = issuer
                    profile["client_secret"] = clientSecret
                    if !redirectPort.isEmpty {
                        guard let port = UInt16(redirectPort), port > 0 else {
                            failed = true
                            return
                        }
                        profile["redirect_port"] = port
                    }
                }
            } else {
                profile["executable"] = executable
                profile["directory"] = directory
                profile["arguments"] = try strings(arguments)
                profile["env"] = try strings(environment)
            }
            let data = try JSONSerialization.data(withJSONObject: profile)
            guard let value = String(data: data, encoding: .utf8) else {
                failed = true
                return
            }
            save(value)
            environment = ""
            clientSecret = ""
            dismiss()
        } catch {
            failed = true
        }
    }
}
