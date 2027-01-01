import CoreTransferable
import SwiftUI
import TasklineKit
import UniformTypeIdentifiers

/// The content of the quick capture panel: the capture field, the details
/// that dropped content added, and a drop target for text and links.
struct CapturePanelView: View {
    let controller: CapturePanelController
    @Environment(TaskStore.self) private var store
    @State private var dropTargeted = false

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            CaptureField(
                surface: .panel, focusRequest: controller.opens,
                onDraftEdit: { Metrics.captureDraftChanged() },
                onCapture: { id in
                    // Still inside AppKit's Return callback. Use the event
                    // timestamp so the synchronous draft save counts too.
                    InteractionTrace.start(.capture)?.wait(for: id)
                    controller.captured(id, show: false)
                })
            CaptureDestinationView()
            Picker(
                "Assistance",
                selection: Binding(
                    get: { store.captureAssistance }, set: store.setCaptureAssistance)
            ) {
                Text("Off").tag(TaskStore.Assistance.off)
                Text("Remind").tag(TaskStore.Assistance.remind)
                Text("Gather").tag(TaskStore.Assistance.gather)
            }
            .pickerStyle(.segmented)
            .fixedSize()
            .help(Text("Quick Capture remembers this choice for the destination."))
            .accessibilityHint(Text("Both modes may send this note to an eligible model. Gather also checks sources."))
            .accessibilityIdentifier("capture.panel.assistance")
            if store.captureAssistance != .off {
                Text("Both modes may send this note to an eligible model. Gather also checks sources.").font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            let details = store.draftDetails(.panel)
            if !details.isEmpty {
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    Image(systemName: "text.alignleft")
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    Text(details)
                        .font(.callout)
                        .lineLimit(2)
                        .truncationMode(.middle)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .accessibilityLabel(Text("Details: \(store.draftDetailsSummary(.panel))"))
                    Button {
                        store.clearDraftDetails(.panel)
                    } label: {
                        Image(systemName: "xmark.circle.fill")
                            .foregroundStyle(.secondary)
                    }
                    .buttonStyle(.borderless)
                    .accessibilityLabel(Text("Remove Details"))
                    .accessibilityIdentifier("capture.panel.removeDetails")
                    .help(Text("Remove Details"))
                }
                .accessibilityElement(children: .contain)
                .accessibilityIdentifier("capture.panel.details")
            }
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 12)
        .frame(width: CapturePanel.contentWidth)
        .fixedSize(horizontal: false, vertical: true)
        .hostingViewLabel(String(localized: "Quick Capture"))
        .onDrop(of: PanelDrop.types, delegate: PanelDrop(store: store, targeted: $dropTargeted))
        .overlay {
            if dropTargeted {
                RoundedRectangle(cornerRadius: 8)
                    .strokeBorder(.tint, lineWidth: 2)
                    .padding(4)
                    .accessibilityHidden(true)
            }
        }
        .onAppear { Metrics.capturePanelShown() }
        .onChange(of: controller.opens) { Metrics.capturePanelShown() }
    }
}

private struct CaptureDestinationView: View {
    @Environment(TaskStore.self) private var store

    var body: some View {
        let groups = store.groupRows
        if !groups.isEmpty || store.captureGroup != nil || !store.organizationRows.isEmpty
            || store.captureOrganization != .inherited
        {
            HStack(spacing: 8) {
                if !groups.isEmpty || store.captureGroup != nil {
                    Picker("Save To", selection: group) {
                        Text("Inbox").tag(nil as String?)
                        ForEach(groups) { row in
                            Text(verbatim: path(row)).tag(Optional(row.id))
                        }
                        if let id = store.captureGroup, !groups.contains(where: { $0.id == id }) {
                            Text("Unavailable Group").tag(Optional(id))
                        }
                    }
                    .frame(maxWidth: 225, alignment: .leading)
                    .accessibilityIdentifier("capture.panel.destination")
                }
                organizationToken
                if !store.organizationRows.isEmpty || store.captureOrganization != .inherited {
                    organizationMenu
                }
            }
            .controlSize(.small)
        }
    }

    private var group: Binding<String?> {
        Binding(get: { store.captureGroup }, set: { store.setCaptureGroup($0) })
    }

    private func path(_ row: GroupRow) -> String {
        if let parent = row.parentID.flatMap(store.groupName) {
            return parent + " / " + row.name
        }
        return row.name
    }

    @ViewBuilder private var organizationToken: some View {
        let inherited = store.captureGroup.flatMap(store.groupOrganization)
        let selected: String? =
            switch store.captureOrganization {
            case .inherited: inherited
            case .organization(let id): id
            case .personal: nil
            }
        if let selected {
            HStack(spacing: 4) {
                Text(verbatim: store.organizationName(selected) ?? String(localized: "Unknown Organization"))
                    .lineLimit(1)
                Button {
                    store.setCaptureOrganization(.personal)
                } label: {
                    Image(systemName: "xmark.circle.fill")
                }
                .buttonStyle(.borderless)
                .accessibilityLabel(Text("Make Personal"))
                .accessibilityIdentifier("capture.panel.makePersonal")
                .onKeyPress(.delete) {
                    store.setCaptureOrganization(.personal)
                    return .handled
                }
            }
            .padding(.horizontal, 6)
            .padding(.vertical, 3)
            .background(.quaternary, in: Capsule())
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("capture.panel.organizationToken")
        } else if store.captureOrganization == .personal {
            Text("Personal")
                .accessibilityIdentifier("capture.panel.personal")
        }
    }

    private var organizationMenu: some View {
        Menu {
            Button("Inherit from Group") { store.setCaptureOrganization(.inherited) }
            Button("Personal") { store.setCaptureOrganization(.personal) }
            if !store.organizationRows.isEmpty {
                Divider()
                ForEach(store.organizationRows) { organization in
                    Button {
                        store.setCaptureOrganization(.organization(organization.id))
                    } label: {
                        Text(verbatim: organization.name)
                    }
                }
            }
        } label: {
            Image(systemName: "building.2")
        }
        .fixedSize()
        .accessibilityLabel(Text("Change Organization"))
        .accessibilityIdentifier("capture.panel.organization")
    }
}

/// Text or a link dropped on the panel. A link is taken first, so a link
/// dragged from a browser stays a URL rather than its title.
struct CaptureDrop: Transferable {
    let content: CaptureContent

    static var transferRepresentation: some TransferRepresentation {
        ProxyRepresentation(importing: { (url: URL) in Self(content: .url(url)) })
        ProxyRepresentation(importing: { (text: String) in Self(content: .text(text)) })
    }
}

/// Text or a link dropped on the panel becomes part of its draft by the
/// rules of docs/ux.md §3, "Drops and pastes"; content the draft refuses
/// shows its message under the field.
///
/// A task of Taskline's lists is its title. The drag of a list row is a
/// file promise that carries the title and the task's identifier, and its
/// title does not load as text or a link here, so the store gives it.
private struct PanelDrop: DropDelegate {
    static let types: [UTType] = [.tasklineTask, .url, .plainText]

    let store: TaskStore
    @Binding var targeted: Bool

    func validateDrop(info: DropInfo) -> Bool { info.hasItemsConforming(to: Self.types) }

    func dropEntered(info: DropInfo) { targeted = true }

    func dropExited(info: DropInfo) { targeted = false }

    func performDrop(info: DropInfo) -> Bool {
        targeted = false
        let store = store
        if info.hasItemsConforming(to: [.tasklineTask]) {
            return TaskDrag.take(info.itemProviders(for: [.tasklineTask])) { id in
                guard let title = store.title(of: id) else { return }
                store.addToDraft(.text(title), for: .panel)
            }
        }
        let providers = info.itemProviders(for: [.url, .plainText])
        for provider in providers {
            _ = provider.loadTransferable(type: CaptureDrop.self) { result in
                guard case .success(let drop) = result else { return }
                Task { @MainActor in store.addToDraft(drop.content, for: .panel) }
            }
        }
        return !providers.isEmpty
    }
}
