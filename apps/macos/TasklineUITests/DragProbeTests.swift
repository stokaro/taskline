import AppKit
import XCTest

/// Temporary: prints what a drag of a task carries and where a drop of it
/// is taken. It asserts nothing.
final class DragProbeTests: XCTestCase {
    @MainActor
    func testProbeDragsOfTasks() throws {
        let taskline = try TestApp("probe", welcomeShown: true, seed: .states)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        app.menuBars.menuBarItems["File"].click()
        app.menuItems["New Group…"].click()
        XCTAssert(app.textFields["group.name"].waitForExistence(timeout: 10))
        app.typeText("Home\r")
        let home = taskline.groupRow("Home")
        XCTAssert(home.waitForExistence(timeout: 10))
        let inbox = app.descendants(matching: .any)["sidebar.inbox"]
        inbox.click()
        XCTAssert(taskline.rows("Call the plumber").firstMatch.waitForExistence(timeout: 30))

        let title = CGVector(dx: 40, dy: 12)
        let name = CGVector(dx: 30, dy: 9)
        func at(_ element: XCUIElement, _ offset: CGVector?) -> XCUICoordinate {
            guard let offset else { return element.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)) }
            return element.coordinate(withNormalizedOffset: .zero).withOffset(offset)
        }
        func report(_ probe: String) {
            RunLoop.current.run(until: Date.now.addingTimeInterval(2.5))
            let panel = taskline.panelCapture
            let draft = panel.exists ? String(describing: panel.value ?? "-") : "no panel"
            print(
                "ui: probe \(probe): inbox \(String(describing: inbox.value ?? "-")), draft \(draft), "
                    + "window \(app.windows["main"].frame), drag \(taskline.dragged)")
        }
        report("before")
        let rows = ["Water the plants", "Pay the electricity bill", "Book the dentist", "Call the plumber"]
            .map { taskline.rows($0).firstMatch }
        at(rows[0], title).drag(to: at(home, name))
        report("title to name")
        at(rows[1], nil).drag(to: at(home, nil))
        report("middle to middle")
        at(rows[2], title).click(
            forDuration: 1.2, thenDragTo: at(home, name), withVelocity: .default, thenHoldForDuration: 1.5)
        report("title to name, held longer")
        at(rows[3], title).press(
            forDuration: 1.2, thenDragTo: at(home, name), withVelocity: .slow, thenHoldForDuration: 1.5)
        report("title to name, pressed")
        taskline.showAllTasks()
        let plants = taskline.rows("Water the plants").firstMatch
        XCTAssert(plants.waitForExistence(timeout: 10))
        let passport = taskline.rows("Renew the passport").firstMatch
        at(passport, title).drag(to: at(home, name))
        report("All Tasks, title to name")

        app.menuBars.menuBarItems["File"].click()
        app.menuItems["Quick Capture"].click()
        XCTAssert(taskline.panelCapture.waitForExistence(timeout: 10))
        let panel = app.windows["capture.panel"]
        print("ui: probe panel \(panel.frame), row \(plants.frame)")
        for (probe, target) in [
            ("to the field", at(taskline.panelCapture, nil)),
            ("to the margin", panel.coordinate(withNormalizedOffset: CGVector(dx: 0.8, dy: 0.8))),
        ] {
            at(plants, title).drag(to: target)
            report("All Tasks, title \(probe)")
        }
        taskline.quit()
    }
}
