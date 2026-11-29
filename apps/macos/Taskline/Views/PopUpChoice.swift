import AppKit
import SwiftUI

/// A choice among a few values as an AppKit pop-up button. In a form
/// SwiftUI draws a pop-up of its own, which offers assistive apps no press
/// action (the accessibility audit's "Action is missing"); AppKit's opens
/// with a VoiceOver press, Space or a click like any pop-up button.
struct PopUpChoice<Value: Hashable>: NSViewRepresentable {
    /// What VoiceOver reads for the button.
    let label: String
    let options: [Value]
    let title: (Value) -> String
    @Binding var selection: Value
    let identifier: String

    func makeNSView(context: Context) -> NSPopUpButton {
        let button = NSPopUpButton(frame: .zero, pullsDown: false)
        button.target = context.coordinator
        button.action = #selector(Coordinator.chose(_:))
        button.setAccessibilityIdentifier(identifier)
        return button
    }

    func updateNSView(_ button: NSPopUpButton, context: Context) {
        context.coordinator.parent = self
        let titles = options.map(title)
        if button.itemTitles != titles {
            button.removeAllItems()
            button.addItems(withTitles: titles)
        }
        if let index = options.firstIndex(of: selection), button.indexOfSelectedItem != index {
            button.selectItem(at: index)
        }
        button.setAccessibilityLabel(label)
        button.isEnabled = context.environment.isEnabled
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    @MainActor
    final class Coordinator: NSObject {
        var parent: PopUpChoice

        init(_ parent: PopUpChoice) {
            self.parent = parent
        }

        @objc func chose(_ button: NSPopUpButton) {
            let index = button.indexOfSelectedItem
            guard parent.options.indices.contains(index) else { return }
            parent.selection = parent.options[index]
        }
    }
}
