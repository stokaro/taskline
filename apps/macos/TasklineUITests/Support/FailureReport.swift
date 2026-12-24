import XCTest

/// Prints the element tree of the app at the first failure of each test, a
/// line at a time after "ui: ". CI copies those lines to its log
/// (scripts/native-xcode.sh), so a failure on a runner can be read without
/// the result bundle.
@MainActor
final class FailureReport: NSObject, XCTestObservation {
    private static let shared = FailureReport()
    private static var installed = false
    private var reported = ""

    /// Starts reporting; every test makes a TestApp, which calls this.
    static func install() {
        guard !installed else { return }
        installed = true
        XCTestObservationCenter.shared.addTestObserver(shared)
    }

    // XCTest records an issue of a UI test on the main thread.
    nonisolated func testCase(_ testCase: XCTestCase, didRecord issue: XCTIssue) {
        let (name, failure) = (testCase.name, issue.compactDescription)
        MainActor.assumeIsolated { report(name, failure) }
    }

    private func report(_ name: String, _ failure: String) {
        guard reported != name else { return }
        reported = name
        print("ui: \(name): \(failure)")
        for line in XCUIApplication().debugDescription.split(separator: "\n") {
            print("ui: \(line)")
        }
    }
}
