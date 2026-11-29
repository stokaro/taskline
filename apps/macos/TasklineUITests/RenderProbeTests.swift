import AppKit
import XCTest

final class RenderProbeTests: XCTestCase {
    @MainActor static var display: VirtualDisplay?

    @MainActor
    private func attach(_ shot: XCUIScreenshot, _ name: String) {
        let attachment = XCTAttachment(screenshot: shot)
        let rep = shot.image.representations.first.map { "\($0.pixelsWide)x\($0.pixelsHigh)" } ?? "?"
        attachment.name = "\(name) \(shot.image.size) rep \(rep)"
        attachment.lifetime = .keepAlways
        add(attachment)
    }

    @MainActor
    private func describeScreens(_ when: String) {
        for screen in NSScreen.screens {
            print("probe \(when): screen \(screen.frame) scale \(screen.backingScaleFactor) main \(screen == NSScreen.main)")
        }
        print("probe \(when): CGMainDisplayID \(CGMainDisplayID()) XCUIScreen.screens \(XCUIScreen.screens.count)")
    }

    @MainActor
    func testRender() throws {
        describeScreens("before")
        let display = VirtualDisplay(width: 1440, height: 900)
        print("probe: virtual display \(display.map { "\($0.id)" } ?? "nil")")
        Self.display = display
        RunLoop.current.run(until: Date.now.addingTimeInterval(3))
        print("probe: makeMain \(display?.makeMain() ?? false)")
        RunLoop.current.run(until: Date.now.addingTimeInterval(3))
        describeScreens("after")

        // A backdrop drawn here and set as the desktop picture.
        let url = URL(fileURLWithPath: "/private/tmp/taskline-ui/backdrop.png")
        let size = NSSize(width: 64, height: 40)
        let image = NSImage(size: size, flipped: false) { rect in
            NSGradient(starting: NSColor(srgbRed: 0.80, green: 0.86, blue: 0.95, alpha: 1),
                ending: NSColor(srgbRed: 0.93, green: 0.88, blue: 0.95, alpha: 1))?.draw(in: rect, angle: 90)
            return true
        }
        if let tiff = image.tiffRepresentation, let rep = NSBitmapImageRep(data: tiff),
            let png = rep.representation(using: .png, properties: [:])
        {
            do { try png.write(to: url); print("probe: backdrop written") } catch { print("probe: backdrop write \(error)") }
        }
        for screen in NSScreen.screens {
            do {
                try NSWorkspace.shared.setDesktopImageURL(url, for: screen, options: [.imageScaling: NSImageScaling.scaleAxesIndependently.rawValue, .allowClipping: true])
                print("probe: desktop set for \(screen.frame)")
            } catch {
                print("probe: desktop failed for \(screen.frame): \(error)")
            }
        }
        RunLoop.current.run(until: Date.now.addingTimeInterval(3))

        for style in ["Light", "Dark"] {
            let taskline = try TestApp("render-\(style)", welcomeShown: true, seed: .states)
            let app = taskline.app
            if style == "Dark" { app.launchArguments += ["-AppleInterfaceStyle", "Dark"] }
            app.launch()
            XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
            taskline.showAllTasks()
            taskline.rows("Call the plumber").firstMatch.click()
            app.typeKey("i", modifierFlags: [.option, .command])
            RunLoop.current.run(until: Date.now.addingTimeInterval(3))
            let window = app.windows.firstMatch
            print("probe \(style): window frame \(window.frame)")
            attach(window.screenshot(), "window \(style)")
            attach(XCUIScreen.main.screenshot(), "main screen \(style)")
            taskline.openMenu()
            RunLoop.current.run(until: Date.now.addingTimeInterval(2))
            print("probe \(style): popover frame \(app.popovers.firstMatch.frame) status item \(taskline.statusItem.frame)")
            attach(XCUIScreen.main.screenshot(), "menu \(style)")
            taskline.closeMenu()
            let finder = XCUIApplication(bundleIdentifier: "com.apple.finder")
            finder.activate()
            RunLoop.current.run(until: Date.now.addingTimeInterval(2))
            attach(XCUIScreen.main.screenshot(), "finder \(style)")
            taskline.quit()
            taskline.finish()
        }
    }
}
