import AppKit
import SwiftUI

/// A native pull-down menu with a press action for assistive apps. The name
/// must not be CommandMenu: that would hide SwiftUI's menu bar command type.
struct PullDownMenu: NSViewRepresentable {
    struct Action {
        let title: String
        let perform: () -> Void

        init(_ title: String, perform: @escaping () -> Void) {
            self.title = title
            self.perform = perform
        }
    }

    let title: String
    let identifier: String
    let sections: [[Action]]

    func makeNSView(context: Context) -> NSPopUpButton {
        let button = NSPopUpButton(title: title, image: nil, pullDownMenu: NSMenu())
        button.setAccessibilityIdentifier(identifier)
        button.setAccessibilityLabel(title)
        return button
    }

    func updateNSView(_ button: NSPopUpButton, context: Context) {
        let coordinator = context.coordinator
        coordinator.actions = sections.flatMap { $0 }
        button.title = title
        button.setAccessibilityLabel(title)
        button.isEnabled = context.environment.isEnabled
        let titles = sections.map { $0.map(\.title) }
        guard coordinator.titles != titles else { return }
        coordinator.titles = titles
        let menu = NSMenu()
        var index = 0
        for (sectionIndex, section) in sections.enumerated() {
            if sectionIndex > 0 { menu.addItem(.separator()) }
            for entry in section {
                let item = NSMenuItem(title: entry.title, action: #selector(Coordinator.choose(_:)), keyEquivalent: "")
                item.target = coordinator
                item.tag = index
                menu.addItem(item)
                index += 1
            }
        }
        button.menu = menu
        button.title = title
    }

    func makeCoordinator() -> Coordinator { Coordinator() }

    @MainActor
    final class Coordinator: NSObject {
        var titles: [[String]] = []
        var actions: [Action] = []

        @objc func choose(_ item: NSMenuItem) {
            guard actions.indices.contains(item.tag) else { return }
            actions[item.tag].perform()
        }
    }
}
