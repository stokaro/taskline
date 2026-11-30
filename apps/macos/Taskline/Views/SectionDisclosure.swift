import SwiftUI

/// A section heading that reports its state and exposes a press action.
struct SectionDisclosure<Content: View>: View {
    let title: LocalizedStringKey
    let identifier: String
    @Binding var expanded: Bool
    @ViewBuilder let content: () -> Content

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Button {
                expanded.toggle()
            } label: {
                HStack(spacing: 5) {
                    Image(systemName: expanded ? "chevron.down" : "chevron.right")
                        .imageScale(.small)
                        .accessibilityHidden(true)
                    Text(title)
                }
            }
            .buttonStyle(.plain)
            .accessibilityValue(Text(expanded ? "Expanded" : "Collapsed"))
            .accessibilityIdentifier(identifier)
            if expanded { content() }
        }
    }
}
