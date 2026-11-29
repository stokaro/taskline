import AppKit
import XCTest

/// The menu bar popover over another app (docs/ux.md §2): opening it, typing
/// in it and closing it neither activates Taskline nor shows a Dock icon.
/// Only the main window switches an app without a Dock icon to the regular
/// policy, while it is open.
final class MenuBarTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testThePopoverDoesNotActivateTheApp() throws {
        let taskline = try TestApp("menu-regular", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        try popoverStaysInTheBackground(taskline, policy: .regular)
        taskline.quit()
    }

    @MainActor
    func testThePopoverShowsNoDockIcon() throws {
        let taskline = try TestApp("menu-accessory", welcomeShown: true, showsDockIcon: false)
        addTeardownBlock { @MainActor in taskline.finish() }
        try popoverStaysInTheBackground(taskline, policy: .accessory)

        // Open Taskline shows the main window with a Dock icon and the main
        // menu; closing the window takes the icon away again.
        taskline.openMenu()
        taskline.app.buttons["menu.open"].click()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 10))
        taskline.expect("the main window did not bring the Dock icon") {
            $0.activationPolicy == .regular && $0.isActive
        }
        taskline.app.typeKey("w", modifierFlags: .command)
        taskline.expect("closing the main window left the Dock icon") { $0.activationPolicy == .accessory }
        taskline.openMenu()
        taskline.app.buttons["menu.quit"].click()
        XCTAssert(taskline.app.wait(for: .notRunning, timeout: 20))
    }

    /// Launches with the main window, closes it, makes the Finder the
    /// active app and works in the popover.
    @MainActor
    private func popoverStaysInTheBackground(
        _ taskline: TestApp, policy: NSApplication.ActivationPolicy
    ) throws {
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.typeKey("w", modifierFlags: .command)
        XCTAssert(taskline.windowCapture.waitForNonExistence(timeout: 10))
        taskline.expect("the activation policy is not the one asked for") { $0.activationPolicy == policy }

        let finder = XCUIApplication(bundleIdentifier: "com.apple.finder")
        finder.activate()
        taskline.expect("Taskline stayed active") { !$0.isActive }

        taskline.openMenu(over: finder)
        XCTAssertFalse(taskline.running?.isActive ?? true, "opening the popover activated Taskline")
        XCTAssertEqual(taskline.running?.activationPolicy, policy, "opening the popover changed the Dock policy")

        // The popover takes typing without activating the app. The keys go
        // to the Finder, as the user's do: XCTest would activate Taskline
        // before it types into it. It then waits for the Finder to handle
        // them, which it never does, so the typing is slow.
        finder.typeText("Pay the rent\r")
        XCTAssertFalse(taskline.running?.isActive ?? true, "typing in the popover activated Taskline")

        taskline.closeMenu(over: finder)
        XCTAssertFalse(taskline.running?.isActive ?? true, "closing the popover activated Taskline")
        XCTAssertEqual(taskline.running?.activationPolicy, policy)
        XCTAssertEqual(finder.state, .runningForeground, "the Finder is no longer the active app")

        // Return saved one task. It is not in Next, so the main window
        // shows it, opened from the popover as an accessory app has no menu
        // bar; closing the window again restores the Dock policy.
        taskline.openMenu()
        app.buttons["menu.open"].click()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 10), "Open Taskline did not open the main window")
        taskline.showAllTasks()
        XCTAssert(taskline.rows("Pay the rent").firstMatch.waitForExistence(timeout: 30), "the capture was not saved")
        XCTAssertEqual(taskline.rows("Pay the rent").count, 1)
        app.typeKey("w", modifierFlags: .command)
        XCTAssert(taskline.windowCapture.waitForNonExistence(timeout: 10))
        taskline.expect("closing the main window left another Dock policy") { $0.activationPolicy == policy }
    }
}
