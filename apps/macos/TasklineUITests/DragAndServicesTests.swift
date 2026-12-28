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

    /// A task dropped back on its list adds nothing. Text from the
    /// inspector's details, dropped on the list, becomes the title of the
    /// window's draft.
    @MainActor
    func testTextDroppedOnTheListIsTheDraft() throws {
        let taskline = try TestApp("drag-text", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let plumber = taskline.rows("Call the plumber").firstMatch
        let plants = taskline.rows("Water the plants").firstMatch
        XCTAssert(plumber.waitForExistence(timeout: 30), "the store did not load")
        plumber.drag(to: plants)
        RunLoop.current.run(until: Date.now.addingTimeInterval(1))
        XCTAssertEqual(taskline.windowCapture.value as? String, "", "a task dropped on its list became a draft")

        plants.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        let details = app.textViews["inspector.details"]
        XCTAssert(details.waitForExistence(timeout: 10), "the inspector did not open")
        taskline.reveal(details, in: app.descendants(matching: .any)["inspector"].firstMatch)
        details.click()
        details.typeText("Check the soil first")
        dragText(of: details, in: taskline, to: plumber)
        XCTAssert(
            taskline.waitForValue(taskline.windowCapture, "Check the soil first"),
            "text dropped on the list did not become the draft; the drag held \(taskline.dragged)")
        taskline.quit()
    }

    /// Selects the text of the view and drags it to the target. A text view
    /// begins a drag only when the pointer rests on the selection before it
    /// moves; one that is busy takes the press and the move at once and
    /// selects anew. The drag pasteboard tells the two apart, so a gesture
    /// that began no drag is made again, with a longer rest. A drag that
    /// began is never repeated: what became of it is what the test checks.
    @MainActor
    private func dragText(of view: XCUIElement, in taskline: TestApp, to target: XCUIElement) {
        let start = view.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: 24, dy: 9))
        let end = target.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5))
        XCTAssert(
            taskline.app.windows["main"].frame.contains(start.screenPoint),
            "the selection must start inside the window")
        let board = NSPasteboard(name: .drag)
        for rest in [1.0, 2, 3] {
            let before = board.changeCount
            view.click()
            taskline.app.typeKey("a", modifierFlags: .command)
            start.drag(to: end, holding: rest)
            if board.changeCount != before { return }
        }
        XCTFail("no drag of the selected text began")
    }

    /// A task dropped on the capture panel is its title. The panel opens
    /// over the first rows of the list, so the drag starts further down.
    @MainActor
    func testATaskDroppedOnThePanelIsItsTitle() throws {
        let taskline = try TestApp("drag-panel", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.useQuickCaptureShortcut()
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        taskline.showAllTasks()
        let expected = "Water the plants"
        let plants = taskline.rows(expected).firstMatch
        XCTAssert(plants.waitForExistence(timeout: 30), "the store did not load")
        app.typeKey("j", modifierFlags: [.control, .shift, .command])
        XCTAssert(taskline.panelCapture.waitForExistence(timeout: 10), "the shortcut did not open the panel")
        let panel = app.windows["capture.panel"].frame
        XCTAssert(NSScreen.screens.contains { abs($0.frame.midX - panel.midX) <= 2 }, "the panel opened off center")
        XCTAssertEqual(taskline.panelCapture.value as? String, "")

        // Start on the visible title and travel diagonally so the first
        // movement stays within the source row before crossing other rows.
        let title = taskline.titles(expected).firstMatch
        let start = title.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5))
        let end = taskline.panelCapture.coordinate(withNormalizedOffset: CGVector(dx: 0.9, dy: 0.5))
        XCTAssert(plants.frame.contains(start.screenPoint), "the title is outside its row")
        XCTAssertFalse(panel.contains(start.screenPoint), "the panel covers the drag source")
        XCTAssert(panel.contains(end.screenPoint), "the drop is outside the panel")

        let board = NSPasteboard(name: .drag)
        let before = board.changeCount
        start.drag(to: end, holding: 1.5)
        XCTAssertNotEqual(board.changeCount, before, "no task drag began")
        // The source may have released its promised text at mouse-up.
        // Check the actual drop even when that text is unavailable.
        let offered = board.string(forType: .string)
        let received = taskline.waitForValue(taskline.panelCapture, expected)
        if let offered {
            XCTAssertEqual(offered, expected, "the drag supplied the wrong task title")
        }
        XCTAssert(received, "the task dropped on the panel did not become its title. The drag held \(taskline.dragged)")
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
