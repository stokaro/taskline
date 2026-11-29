import Foundation

/// When Taskline shows its Dock icon (docs/ux.md §2). It does by default.
/// With the icon hidden, the app runs as an accessory and switches to the
/// regular activation policy only while a window that needs the main menu
/// is open: the main window, and later Settings. The menu popover, the
/// welcome window and the capture panel never change the policy.
///
/// Settings offers the choice in P1-03. Until then it is the user default
/// `showsDockIcon`, which a launch argument (`-showsDockIcon NO`) can set
/// for one run.
public struct DockIconPolicy: Equatable, Sendable {
    public enum Activation: Equatable, Sendable {
        /// A Dock icon and the main menu.
        case regular
        /// No Dock icon; the app is reached through its menu bar item.
        case accessory
    }

    public static let defaultsKey = "showsDockIcon"

    public var showsDockIcon: Bool
    /// The windows open that switch the app to the regular policy.
    public private(set) var openWindows: Set<String> = []

    public init(showsDockIcon: Bool) {
        self.showsDockIcon = showsDockIcon
    }

    /// The setting in defaults, true when it was never set.
    public init(defaults: UserDefaults) {
        self.init(
            showsDockIcon: defaults.object(forKey: Self.defaultsKey) == nil || defaults.bool(forKey: Self.defaultsKey))
    }

    public var activation: Activation { showsDockIcon || !openWindows.isEmpty ? .regular : .accessory }

    public mutating func windowOpened(_ id: String) { openWindows.insert(id) }
    public mutating func windowClosed(_ id: String) { openWindows.remove(id) }
}
