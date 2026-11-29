/// Whether the app times a menu opening from a click that another process
/// takes (Taskline/Metrics.swift). On macOS 27 the system takes the click
/// on the menu bar item and only tells the app, which then sees the click
/// only through a global monitor of mouse events. Such a monitor sees every
/// click on the screen, so the app installs it only in a test build that
/// asks for it: MenuPerformanceTests sets the variable.
public enum MenuTiming {
    /// The environment variable that asks for the monitor, with the value 1.
    public static let variable = "TASKLINE_MENU_TIMING"

    /// Whether the app with the identifier bundleID installs the monitor,
    /// in environment. The release app and the Debug build never do.
    public static func watchesClicksElsewhere(environment: [String: String], bundleID: String?) -> Bool {
        guard let bundleID, bundleID != CorePaths.releaseBundleID, bundleID != CorePaths.developmentBundleID
        else { return false }
        return environment[variable] == "1"
    }
}
