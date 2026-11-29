import KeyboardShortcuts
import SwiftUI

/// A global shortcut, as the welcome window and Settings show it: a
/// recorder, and while no shortcut is set the proposal with a button that
/// takes it (docs/ux.md §3). The recorder refuses a shortcut a menu item
/// uses and asks before taking one the system uses. Under it the setting
/// says what the checks found, and that no check sees every use another
/// app makes of a key. Small text has a color of its own: in a form, the
/// system's secondary label color reaches only about 3:1 (docs/ux.md §6).
struct GlobalShortcutSetting: View {
    /// Which of the two global shortcuts.
    enum Kind {
        case quickCapture, openQuickly
    }

    let kind: Kind
    @Environment(AppModel.self) private var model

    var body: some View {
        let shortcut = self.shortcut
        LabeledContent {
            VStack(alignment: .leading, spacing: 6) {
                KeyboardShortcuts.Recorder(for: shortcut.name) { _ in shortcut.refreshAll() }
                    .accessibilityIdentifier(identifiers.recorder)
                if let proposal = shortcut.proposal {
                    Button("Use \(proposal.description)") { shortcut.useProposal() }
                        .accessibilityIdentifier(identifiers.proposal)
                    caption(Self.message(.clear, proposal.description))
                } else if let finding = shortcut.finding, let set = shortcut.shortcut {
                    if finding == .clear {
                        caption(Self.message(finding, set.description))
                    } else {
                        Label(Self.message(finding, set.description), systemImage: "exclamationmark.triangle")
                            .font(.caption)
                            .foregroundStyle(Color(.secondaryText))
                            .accessibilityIdentifier(identifiers.warning)
                    }
                }
                caption(String(localized: "If another app uses the same shortcut, both respond to it."))
                caption(purpose)
            }
        } label: {
            switch kind {
            case .quickCapture: Text("Quick Capture:")
            case .openQuickly: Text("Open Quickly:")
            }
        }
    }

    private var shortcut: GlobalShortcut {
        switch kind {
        case .quickCapture: model.shortcut
        case .openQuickly: model.context.shortcut
        }
    }

    /// The identifiers of the recorder, the proposal button and the
    /// warning, as the UI tests find them.
    private struct Identifiers {
        let recorder: String
        let proposal: String
        let warning: String
    }

    private var identifiers: Identifiers {
        switch kind {
        case .quickCapture:
            Identifiers(
                recorder: "settings.quickCaptureShortcut", proposal: "settings.useProposedShortcut",
                warning: "settings.shortcutWarning")
        case .openQuickly:
            Identifiers(
                recorder: "settings.openQuicklyShortcut", proposal: "settings.useProposedOpenQuicklyShortcut",
                warning: "settings.openQuicklyShortcutWarning")
        }
    }

    private var purpose: String {
        switch kind {
        case .quickCapture: String(localized: "Opens Quick Capture from any app.")
        case .openQuickly: String(localized: "Opens Open Quickly from any app, to switch to a group or a task.")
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
