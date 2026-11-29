import Foundation

/// The time against which the app marks a deadline as passed. A test build
/// can pin it with TASKLINE_PINNED_NOW, an ISO 8601 instant, so that the
/// README screenshots, which `make screenshots` takes of a demo store, show
/// the same overdue marks on every run (scripts/seed-store.py). Like
/// TaskStore.completedLinger, the release app and the Debug build ignore it.
public enum DisplayClock {
    public static let pinnedVariable = "TASKLINE_PINNED_NOW"

    /// The instant environment pins for the app with the identifier bundleID.
    public static func pinned(environment: [String: String], bundleID: String?) -> Date? {
        guard let bundleID, bundleID != CorePaths.releaseBundleID, bundleID != CorePaths.developmentBundleID,
            let text = environment[pinnedVariable]
        else { return nil }
        return try? Date(text, strategy: .iso8601)
    }

    private static let fixed = pinned(
        environment: ProcessInfo.processInfo.environment, bundleID: Bundle.main.bundleIdentifier)

    /// The pinned instant, or else the current one.
    public static var now: Date { fixed ?? .now }
}
