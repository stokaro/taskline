import AppKit
import XCTest

/// Drag and drop and the Services item (docs/ux.md §10). A task dragged out
/// of a list is its title as text; text dropped on the list becomes the
/// window's capture draft; New Task from Selection makes the selection the
/// capture panel's draft.
final class DragAndServicesTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testDraggingTasksOutAndTextIn() throws {
        let taskline = try TestApp("drag", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let plumber = taskline.rows("Call the plumber").firstMatch
        let plants = taskline.rows("Water the plants").firstMatch
        XCTAssert(plumber.waitForExistence(timeout: 30), "the store did not load")

        // A task dropped back on the list adds nothing.
        plumber.drag(to: plants)
        RunLoop.current.run(until: Date.now.addingTimeInterval(1))
        XCTAssertEqual(taskline.windowCapture.value as? String, "", "a task dropped on its list became a draft")

        // Text from the inspector's details, dropped on the list, becomes
        // the title of the window's draft.
        plants.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let details = app.textViews["inspector.details"]
        XCTAssert(details.waitForExistence(timeout: 10), "the inspector did not open")
        taskline.reveal(details, in: app.descendants(matching: .any)["inspector"].firstMatch)
        let editor = details.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: 24, dy: 9))
        XCTAssert(app.windows["main"].frame.contains(editor.screenPoint), "the selection must start inside the window")
        details.click()
        details.typeText("Check the soil first")
        app.typeKey("a", modifierFlags: .command)
        editor.drag(to: plumber.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)), holding: 1)
        XCTAssert(
            taskline.waitForValue(taskline.windowCapture, "Check the soil first"),
            "text dropped on the list did not become the draft; the drag held \(taskline.dragged)")

        // A task dropped on the capture panel is its title. The panel opens
        // over the first rows of the list, so the drag starts further down.
        app.typeKey("j", modifierFlags: [.control, .shift, .command])
        XCTAssert(taskline.panelCapture.waitForExistence(timeout: 10), "the shortcut did not open the panel")
        let middle = app.windows["capture.panel"].frame.midX
        XCTAssert(NSScreen.screens.contains { abs($0.frame.midX - middle) <= 2 }, "the panel opened off center")
        plants.drag(to: taskline.panelCapture)
        XCTAssert(
            taskline.waitForValue(taskline.panelCapture, "Water the plants"),
            "the task dropped on the panel did not become its title; the drag held \(taskline.dragged)")
        app.typeKey(.escape, modifierFlags: [])
        taskline.quit()
    }

    /// The test runner asks for the service as the Services menu of another
    /// app does, with the selection on a pasteboard of its own. The system
    /// learns of the service once the app launched, so the test asks again
    /// for a while.
    @MainActor
    func testNewTaskFromSelection() throws {
        let taskline = try TestApp("service", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        let selection = NSPasteboard.withUniqueName()
        defer { selection.releaseGlobally() }
        selection.clearContents()
        XCTAssert(selection.setString("Pick up the dry cleaning\nTicket 42", forType: .string))
        let deadline = Date.now.addingTimeInterval(20)
        var performed = NSPerformService("New Task from Selection", selection)
        while !performed, Date.now < deadline {
            RunLoop.current.run(until: Date.now.addingTimeInterval(1))
            performed = NSPerformService("New Task from Selection", selection)
        }
        XCTAssert(performed, "the service is not registered")
        XCTAssert(
            taskline.waitForValue(taskline.panelCapture, "Pick up the dry cleaning"),
            "the service did not open the panel with the first line as the title")
        XCTAssert(
            taskline.app.descendants(matching: .any)["capture.panel.details"].waitForExistence(timeout: 5),
            "the second line did not go to the details")
        taskline.app.typeKey(.escape, modifierFlags: [])
        taskline.quit()
    }
}
