import CoreTransferable
import SwiftUI
import TasklineKit

/// The content of the quick capture panel: the capture field, the details
/// that dropped content added, and a drop target for text and links. The
/// assistance control (docs/ux.md §5) comes later, below the field.
struct CapturePanelView: View {
    let controller: CapturePanelController
    @Environment(TaskStore.self) private var store
    @State private var dropTargeted = false

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            CaptureField(
                surface: .panel, focusRequest: controller.opens,
                onCapture: { id in controller.captured(id, show: false) })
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
        .frame(width: 520)
        .fixedSize(horizontal: false, vertical: true)
        .hostingViewLabel(String(localized: "Quick Capture"))
        // A drop is reported as taken only when it added something.
        .dropDestination(for: CaptureDrop.self) { items, _ in
            var added = false
            for item in items where store.addToDraft(item.content, for: .panel) == .added { added = true }
            return added
        } isTargeted: {
            dropTargeted = $0
        }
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

/// Text or a link dropped on the panel. A link is taken first, so a link
/// dragged from a browser stays a URL rather than its title.
struct CaptureDrop: Transferable {
    let content: CaptureContent

    static var transferRepresentation: some TransferRepresentation {
        ProxyRepresentation(importing: { (url: URL) in Self(content: .url(url)) })
        ProxyRepresentation(importing: { (text: String) in Self(content: .text(text)) })
    }
}
