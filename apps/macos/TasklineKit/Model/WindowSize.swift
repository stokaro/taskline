import CoreGraphics
import Foundation

/// The size the main window opens at the first time. A test build can set
/// another one with TASKLINE_WINDOW_SIZE, such as "1000x620", so that the
/// README screenshots show more of the window. Dragging a corner of the
/// window from a UI test missed the resize area on the CI runner. Like
/// DisplayClock, the release app and the Debug build ignore the variable.
public enum WindowSize {
    public static let variable = "TASKLINE_WINDOW_SIZE"
    public static let standard = CGSize(width: 720, height: 520)

    /// The size for the app with the identifier bundleID.
    public static func main(environment: [String: String], bundleID: String?) -> CGSize {
        guard let bundleID, bundleID != CorePaths.releaseBundleID, bundleID != CorePaths.developmentBundleID,
            let text = environment[variable]
        else { return standard }
        let parts = text.split(separator: "x", omittingEmptySubsequences: false)
        guard parts.count == 2, let width = Int(parts[0]), let height = Int(parts[1]), width > 0, height > 0
        else { return standard }
        return CGSize(width: width, height: height)
    }

    /// The size for this app.
    public static let current = main(
        environment: ProcessInfo.processInfo.environment, bundleID: Bundle.main.bundleIdentifier)
}
