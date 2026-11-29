import XCTest

final class RenderProbeTests: XCTestCase {
    @MainActor
    func testRender() throws {
        let taskline = try TestApp("render", welcomeShown: true)
        addTeardownBlock { @MainActor in taskline.finish() }
        let app = taskline.app
        app.launchEnvironment["TASKLINE_RENDER_PROBE"] = "/private/tmp/taskline-render"
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        for title in ["Renew the passport", "Prepare the quarterly talk", "Call the plumber"] {
            app.typeText(title + "\r")
            XCTAssert(app.staticTexts["capture.saved"].waitForExistence(timeout: 30))
        }
        taskline.showAllTasks()
        taskline.rows("Call the plumber").firstMatch.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        RunLoop.current.run(until: Date.now.addingTimeInterval(14))
        for screen in XCUIScreen.screens {
            let shot = screen.screenshot()
            let attachment = XCTAttachment(screenshot: shot)
            attachment.name = "screen \(shot.image.size) rep \(shot.image.representations.first.map { "\($0.pixelsWide)x\($0.pixelsHigh)" } ?? "?")"
            attachment.lifetime = .keepAlways
            add(attachment)
        }
        let window = app.windows.firstMatch.screenshot()
        let attachment = XCTAttachment(screenshot: window)
        attachment.name = "window \(window.image.size) rep \(window.image.representations.first.map { "\($0.pixelsWide)x\($0.pixelsHigh)" } ?? "?")"
        attachment.lifetime = .keepAlways
        add(attachment)
        print("render probe: screens \(XCUIScreen.screens.count)")
        taskline.quit()
    }
}
