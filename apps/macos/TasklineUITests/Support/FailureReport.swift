import XCTest

/// Prints the element tree of the app at the first failure of each test, a
/// line at a time after "ui: ". CI copies those lines to its log
/// (scripts/native-xcode.sh), so a failure on a runner can be read without
/// the result bundle. TestApp installs it.
///
/// XCTest records the runtime warnings of Xcode the same way, marked
/// "[Internal]". They fail no test, and one of them would take the place of
/// the failure the report is for.
@MainActor
final class FailureReport: NSObject, XCTestObservation {
    private var reported = ""

    // XCTest records an issue of a UI test on the main thread.
    nonisolated func testCase(_ testCase: XCTestCase, didRecord issue: XCTIssue) {
        let (name, failure) = (testCase.name, issue.compactDescription)
        MainActor.assumeIsolated { report(name, failure) }
    }

    private func report(_ name: String, _ failure: String) {
        guard reported != name, !failure.hasPrefix("[Internal]") else { return }
        reported = name
        print("ui: \(name): \(failure)")
        let app = XCUIApplication()
        guard app.state == .runningForeground || app.state == .runningBackground else { return }
        for line in app.debugDescription.split(separator: "\n").prefix(1500) {
            print("ui: \(line)")
        }
    }
}
