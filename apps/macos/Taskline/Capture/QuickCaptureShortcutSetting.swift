import KeyboardShortcuts
import SwiftUI

/// The quick capture shortcut, as the welcome window and Settings show it:
/// a recorder, and while no shortcut is set the proposal with a button that
/// takes it (docs/ux.md §3). The recorder refuses a shortcut a menu item
/// uses and asks before taking one the system uses. Under it the setting
/// says what the checks found, and that no check sees every use another
/// app makes of a key. Small text has a color of its own: in a form, the
/// system's secondary label color reaches only about 3:1 (docs/ux.md §6).
struct QuickCaptureShortcutSetting: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        LabeledContent {
            VStack(alignment: .leading, spacing: 6) {
                KeyboardShortcuts.Recorder(for: .quickCapture) { _ in model.shortcut.refresh() }
                    .accessibilityIdentifier("settings.quickCaptureShortcut")
                if let proposal = model.shortcut.proposal {
                    Button("Use \(proposal.description)") { model.shortcut.useProposal() }
                        .accessibilityIdentifier("settings.useProposedShortcut")
                    caption(Self.message(.clear, proposal.description))
                } else if let finding = model.shortcut.finding,
                    let shortcut = KeyboardShortcuts.getShortcut(for: .quickCapture)
                {
                    if finding == .clear {
                        caption(Self.message(finding, shortcut.description))
                    } else {
                        Label(Self.message(finding, shortcut.description), systemImage: "exclamationmark.triangle")
                            .font(.caption)
                            .foregroundStyle(Color(.secondaryText))
                            .accessibilityIdentifier("settings.shortcutWarning")
                    }
                }
                caption(String(localized: "If another app uses the same shortcut, both respond to it."))
                caption(String(localized: "Opens Quick Capture from any app."))
            }
        } label: {
            Text("Quick Capture:")
        }
    }

    private func caption(_ text: String) -> some View {
        Text(text)
            .font(.caption)
            .foregroundStyle(Color(.secondaryText))
            .fixedSize(horizontal: false, vertical: true)
    }

    /// What a finding means for the shortcut named key.
    static func message(_ finding: ShortcutFinding, _ key: String) -> String {
        switch finding {
        case .clear:
            String(localized: "\(key) is not a shortcut of macOS or VoiceOver here, and no other app reserved it.")
        case .voiceOverModifier:
            String(localized: "\(key) holds Control and Option, which VoiceOver takes for its commands.")
        case .voiceOverCommand:
            String(localized: "\(key) is a VoiceOver command.")
        case .standard:
            String(localized: "\(key) is a standard macOS shortcut.")
        case .app:
            String(localized: "Taskline uses \(key) for one of its commands.")
        case .system:
            String(localized: "macOS uses \(key) as one of its shortcuts on this Mac.")
        case .registeredElsewhere:
            String(localized: "Another app reserved \(key) as a global shortcut.")
        }
    }
}
