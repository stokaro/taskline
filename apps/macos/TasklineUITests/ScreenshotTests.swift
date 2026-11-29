import AppKit
import ImageIO
import UniformTypeIdentifiers
import XCTest

/// The README screenshots, which `make screenshots` takes
/// (scripts/native-xcode.sh screenshots). The lane switches the system
/// appearance and runs this class once in light and once in dark mode, with
/// TASKLINE_SCREENSHOTS naming the appearance; the normal UI run skips it.
///
/// Each test shows the demo store of one language (scripts/seed-store.py
/// demo), with the app's clock pinned to the instant the store's deadlines
/// are laid around, on a 2x virtual display whose desktop a plain gradient
/// covers (VirtualDisplay). It writes PNG files to screenshots/ in the UI
/// scratch tree; the lane optimizes them, turns each frame sequence into an
/// animated PNG and copies them to docs/screenshots.
final class ScreenshotTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    func testEnglish() throws {
        try shootSurfaces(.english)
    }

    @MainActor
    func testRussian() throws {
        try shootSurfaces(.russian)
    }

    /// Quick capture over the Finder, with the main window in the
    /// background: a frame before the shortcut, one with the empty panel,
    /// one after each key and one after Return, when the task has appeared
    /// in the window's list. XCTest waits about ten seconds after each key
    /// typed through the Finder (TestApp.type), so the text is short.
    @MainActor
    func testQuickCaptureAnimation() throws {
        let stage = try Stage.prepare()
        let demo = Demo.english
        let taskline = try TestApp("shots-animation", welcomeShown: true, seed: .demo(demo.language))
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.show(demo)
        taskline.useQuickCaptureShortcut()
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        let window = app.windows.containing(.textField, identifier: "capture.window").firstMatch
        Stage.resize(window, to: Stage.windowSize)
        taskline.showAllTasks()
        XCTAssert(taskline.rows(demo.selected).firstMatch.waitForExistence(timeout: 30), "the demo store did not load")
        let finder = Stage.finderWithoutWindows(taskline)
        Stage.moveThePointerAway(from: window)

        var frames: [(image: CGImage, milliseconds: Int)] = []
        func frame(_ milliseconds: Int) throws {
            Stage.settle()
            frames.append((try Stage.screen(), milliseconds))
        }
        try frame(900)
        taskline.openPanel(from: finder)
        let panel = try Stage.container(of: taskline.panelCapture, in: app)
        try frame(600)
        let text = Demo.typed
        for (index, character) in text.enumerated() {
            taskline.type(String(character), in: finder)
            try frame(index == text.count - 1 ? 1_000 : 110)
        }
        taskline.type("\r", in: finder)
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10), "Return did not close the panel")
        XCTAssert(taskline.rows(text).firstMatch.waitForExistence(timeout: 10), "the task did not appear in the list")
        try frame(2_400)

        let crop = Stage.around(window.frame.union(panel))
        let directory = stage.output.appending(path: "quick-capture-\(demo.language)-\(stage.appearance).frames")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        for (index, frame) in frames.enumerated() {
            let name = String(format: "%02d-%d.png", index, frame.milliseconds)
            try Stage.write(frame.image, crop: crop, to: directory.appending(path: name))
        }
        taskline.quit()
    }

    /// The main window, the inspector, the menu popover, Settings and the
    /// quick capture panel with a draft, in that order.
    @MainActor
    private func shootSurfaces(_ demo: Demo) throws {
        let stage = try Stage.prepare()
        let taskline = try TestApp("shots-\(demo.language)", welcomeShown: true, seed: .demo(demo.language))
        addTeardownBlock { @MainActor in taskline.finish() }
        taskline.show(demo)
        try taskline.keepDraft(demo.draft)
        taskline.useQuickCaptureShortcut()
        let app = taskline.app
        app.launch()
        XCTAssert(taskline.windowCapture.waitForExistence(timeout: 15))
        func save(_ surface: String, _ crop: CGRect) throws {
            Stage.settle()
            let url = stage.output.appending(path: "\(surface)-\(demo.language)-\(stage.appearance).png")
            try Stage.write(try Stage.screen(), crop: crop, to: url)
        }

        let window = app.windows.containing(.textField, identifier: "capture.window").firstMatch
        Stage.resize(window, to: Stage.windowSize)
        taskline.showAllTasks()
        let selected = taskline.rows(demo.selected).firstMatch
        XCTAssert(selected.waitForExistence(timeout: 30), "the demo store did not load")
        selected.click()
        Stage.moveThePointerAway(from: window)
        try save("main", Stage.around(window.frame))

        taskline.rows(demo.inspected).firstMatch.click()
        app.typeKey("i", modifierFlags: [.option, .command])
        XCTAssert(app.textFields["inspector.title"].waitForExistence(timeout: 10), "the inspector did not open")
        XCTAssert(app.textViews["inspector.details"].waitForExistence(timeout: 10), "the details did not load")
        Stage.moveThePointerAway(from: window)
        try save("inspector", Stage.around(window.frame))
        app.typeKey("i", modifierFlags: [.option, .command])

        app.typeKey("w", modifierFlags: .command)
        taskline.openMenu()
        let menu = try Stage.container(of: taskline.menuCapture, in: app)
        try save("menu", Stage.around(menu))
        taskline.closeMenu()

        app.typeKey(",", modifierFlags: .command)
        let dockIcon = app.descendants(matching: .any)["settings.dockIcon"]
        XCTAssert(dockIcon.waitForExistence(timeout: 10), "Settings did not open")
        try save("settings", Stage.around(try Stage.container(of: dockIcon, in: app)))
        app.typeKey("w", modifierFlags: .command)

        let finder = Stage.finderWithoutWindows(taskline)
        taskline.openPanel(from: finder)
        XCTAssert(taskline.waitForValue(taskline.panelCapture, demo.draft), "the panel did not show the draft")
        let panel = try Stage.container(of: taskline.panelCapture, in: app)
        try save("capture", Stage.around(panel, horizontal: 120, top: 60, bottom: 90))
        finder.typeKey(.escape, modifierFlags: [])
        XCTAssert(taskline.panelCapture.waitForNonExistence(timeout: 10), "Escape did not close the panel")
        taskline.quit()
    }
}

/// The demo store of one language and the texts the tests pick from it
/// (scripts/seed-store.py, DEMO).
struct Demo {
    let language: String
    let locale: String
    /// The task selected in the main window's screenshot.
    let selected: String
    /// The task the inspector shows: in progress, with a time and a zone.
    let inspected: String
    /// The draft the capture panel shows.
    let draft: String

    /// The text typed into the panel in the animation, which is in English.
    static let typed = "Buy stamps"

    static let english = Self(
        language: "en", locale: "en_US", selected: "Send the venue deposit",
        inspected: "Prepare slides for the Thursday review", draft: "Book a table for Friday")
    static let russian = Self(
        language: "ru", locale: "ru_RU", selected: "Внести залог за зал",
        inspected: "Подготовить слайды к обзору в четверг", draft: "Забронировать столик на пятницу")
}

extension TestApp {
    /// The instant the demo store's deadlines are laid around: "Renew the
    /// domain name" is overdue, the others are not (DisplayClock).
    static let demoNow = "2026-12-10T09:30:00Z"

    /// Shows the app in the demo's language with the clock pinned and a
    /// caret that stays on, so that a commit gives the same images.
    func show(_ demo: Demo) {
        var arguments = app.launchArguments
        if let index = arguments.firstIndex(of: "-AppleLanguages") { arguments[index + 1] = "(\(demo.language))" }
        if let index = arguments.firstIndex(of: "-AppleLocale") { arguments[index + 1] = demo.locale }
        arguments += ["-NSTextInsertionPointBlinkPeriodOn", "3600000", "-NSTextInsertionPointBlinkPeriodOff", "1"]
        app.launchArguments = arguments
        app.launchEnvironment["TASKLINE_PINNED_NOW"] = Self.demoNow
    }

    /// Starts with text as the capture panel's draft.
    func keepDraft(_ text: String) throws {
        let state: [String: Any] = [
            "version": 1, "welcomeShown": true, "outbox": [],
            "drafts": ["panel": ["text": text, "key": UUID().uuidString.lowercased(), "details": ""]],
        ]
        let data = try JSONSerialization.data(withJSONObject: state)
        try data.write(to: URL(fileURLWithPath: self.data + "/app/state.json"))
    }
}

/// The display, the desktop and the pixels of the screenshots.
@MainActor
enum Stage {
    private static var display: VirtualDisplay?
    private static var backdrop: NSWindow?
    /// The size of the virtual display in points; at 2x it has the pixels
    /// of a 13-inch MacBook Air.
    static let size = CGSize(width: 1440, height: 900)
    /// The main window's size in the screenshots, larger than its default
    /// so that the list keeps room next to the inspector in Russian too.
    static let windowSize = CGSize(width: 1000, height: 620)

    struct Run {
        let appearance: String
        let output: URL
    }

    /// Skips the test outside `make screenshots`. Otherwise makes the
    /// virtual display the main one and covers its desktop, once per run,
    /// and returns where the PNG files go.
    static func prepare() throws -> Run {
        let environment = ProcessInfo.processInfo.environment
        guard let appearance = environment["TASKLINE_SCREENSHOTS"], ["light", "dark"].contains(appearance) else {
            throw XCTSkip("make screenshots runs these tests, with TASKLINE_SCREENSHOTS set to light or dark")
        }
        let scratch = try XCTUnwrap(environment["TASKLINE_UI_SCRATCH"], "no TASKLINE_UI_SCRATCH")
        let output = URL(fileURLWithPath: scratch).appending(path: "screenshots")
        try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
        if display == nil {
            let made = try XCTUnwrap(
                VirtualDisplay(width: Int(size.width), height: Int(size.height)), "no virtual display")
            display = made
            XCTAssert(made.makeMain(), "the virtual display did not become the main one")
            let deadline = Date.now.addingTimeInterval(10)
            while !(main.frame.size == size && main.backingScaleFactor == 2), Date.now < deadline {
                RunLoop.current.run(until: Date.now.addingTimeInterval(0.1))
            }
            XCTAssertEqual(main.frame.size, size, "the main screen is not the virtual display")
            XCTAssertEqual(main.backingScaleFactor, 2, "the main screen is not at 2x")
            coverDesktop(appearance: appearance)
        }
        return Run(appearance: appearance, output: output)
    }

    /// The screen with the menu bar.
    static var main: NSScreen { NSScreen.screens[0] }

    /// Covers the main screen's desktop with a soft gradient for the
    /// appearance: a window of the test runner just below the windows of
    /// apps. Desktop icons, widgets and the desktop picture stay out of the
    /// screenshots, and the desktop picture is left as it was.
    private static func coverDesktop(appearance: String) {
        let dark = appearance == "dark"
        let bottom =
            dark
            ? NSColor(srgbRed: 0.10, green: 0.13, blue: 0.22, alpha: 1)
            : NSColor(srgbRed: 0.78, green: 0.85, blue: 0.95, alpha: 1)
        let top =
            dark
            ? NSColor(srgbRed: 0.20, green: 0.15, blue: 0.27, alpha: 1)
            : NSColor(srgbRed: 0.93, green: 0.88, blue: 0.95, alpha: 1)
        let image = NSImage(size: main.frame.size, flipped: false) { rect in
            NSGradient(starting: bottom, ending: top)?.draw(in: rect, angle: 90)
            return true
        }
        let window = NSWindow(contentRect: main.frame, styleMask: .borderless, backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.level = NSWindow.Level(rawValue: NSWindow.Level.normal.rawValue - 1)
        window.collectionBehavior = [.canJoinAllSpaces, .stationary, .ignoresCycle]
        window.ignoresMouseEvents = true
        window.hasShadow = false
        window.contentView = NSImageView(image: image)
        window.setFrame(main.frame, display: true)
        window.orderFrontRegardless()
        backdrop = window
        RunLoop.current.run(until: Date.now.addingTimeInterval(1))
    }

    /// Drags the bottom right corner of window until it has size, unless it
    /// has it already.
    static func resize(_ window: XCUIElement, to size: CGSize) {
        XCTAssert(window.waitForExistence(timeout: 10), "no main window")
        let frame = window.frame
        guard abs(frame.width - size.width) > 1 || abs(frame.height - size.height) > 1 else { return }
        let corner = window.coordinate(withNormalizedOffset: CGVector(dx: 1, dy: 1))
            .withOffset(CGVector(dx: -2, dy: -2))
        let target = corner.withOffset(CGVector(dx: size.width - frame.width, dy: size.height - frame.height))
        corner.press(forDuration: 0.3, thenDragTo: target)
        XCTAssertEqual(window.frame.width, size.width, accuracy: 2, "the main window did not take the width")
        XCTAssertEqual(window.frame.height, size.height, accuracy: 2, "the main window did not take the height")
    }

    /// Activates the Finder with all its windows closed, so the capture
    /// panel shows over the desktop and no folder of the runner.
    static func finderWithoutWindows(_ taskline: TestApp) -> XCUIApplication {
        let finder = taskline.bringFinderToFront()
        finder.typeKey("w", modifierFlags: [.option, .command])
        return finder
    }

    /// Lets animations end and the window server draw.
    static func settle() {
        RunLoop.current.run(until: Date.now.addingTimeInterval(1.2))
    }

    /// Moves the pointer to the desktop left of window, so no row shows a
    /// hover state and no help tag appears.
    static func moveThePointerAway(from window: XCUIElement) {
        window.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: -200, dy: 40)).hover()
    }

    /// The frame of the smallest window, popover or sheet of app that holds
    /// element. The menu bar popover is a window of its own.
    static func container(of element: XCUIElement, in app: XCUIApplication) throws -> CGRect {
        let frame = element.frame
        var best: CGRect?
        for type in [XCUIElement.ElementType.window, .popover, .sheet, .dialog] {
            for candidate in app.descendants(matching: type).allElementsBoundByIndex {
                let box = candidate.frame
                guard box.contains(frame), box.width < size.width else { continue }
                if best.map({ box.width * box.height < $0.width * $0.height }) ?? true { best = box }
            }
        }
        guard let best else {
            print(app.debugDescription)
            throw XCTSkip("no window holds \(element); the hierarchy is in the log")
        }
        return best
    }

    /// The area around frame that a screenshot shows: room for the shadow,
    /// within the screen below the menu bar.
    static func around(_ frame: CGRect, horizontal: CGFloat = 44, top: CGFloat = 30, bottom: CGFloat = 56) -> CGRect {
        let menuBar = main.frame.maxY - main.visibleFrame.maxY
        let visible = CGRect(x: 0, y: menuBar, width: size.width, height: size.height - menuBar)
        let wanted = CGRect(
            x: frame.minX - horizontal, y: frame.minY - top, width: frame.width + 2 * horizontal,
            height: frame.height + top + bottom)
        return wanted.intersection(visible).integral
    }

    /// The main screen at 2x.
    static func screen() throws -> CGImage {
        let image = try XCTUnwrap(
            XCUIScreen.main.screenshot().image.cgImage(forProposedRect: nil, context: nil, hints: nil))
        XCTAssertEqual(image.width, Int(size.width) * 2, "the screenshot is not at 2x")
        return image
    }

    /// Writes the part crop, in points, of a 2x screen image as a PNG.
    static func write(_ image: CGImage, crop: CGRect, to url: URL) throws {
        let pixels = CGRect(x: crop.minX * 2, y: crop.minY * 2, width: crop.width * 2, height: crop.height * 2)
        let part = try XCTUnwrap(image.cropping(to: pixels), "cannot crop \(crop)")
        let destination = try XCTUnwrap(
            CGImageDestinationCreateWithURL(url as CFURL, UTType.png.identifier as CFString, 1, nil))
        CGImageDestinationAddImage(destination, part, nil)
        XCTAssert(CGImageDestinationFinalize(destination), "cannot write \(url.lastPathComponent)")
    }
}
