import AppKit
import Darwin
import TasklineKit
import os

/// The timings of docs/measurements/p1-01.md. They go to the unified log at
/// the info level, which the system keeps in memory only, so they cost
/// nothing on disk unless a `log stream` collects them, as the
/// performance and UI lanes do.
///
/// - cold start: from the start of the process to the first window shown
///   and to the first list loaded, once per run;
/// - menu open: from the click on the menu bar item to the popover's
///   content shown, each time;
/// - capture panel: from the global shortcut or the menu command to the
///   panel's content shown with the field focused, each time;
/// - capture edit: from a title keystroke through the synchronous draft
///   save callback in the Quick Capture performance test;
/// - search: from the key typed in the main window's search field to the
///   list of its results laid out, each time the search has a word, in a
///   test build that SearchPerformanceTests starts;
/// - open quickly: the same for Open Quickly's search field, in a test
///   build that ContextPerformanceTests starts;
/// - context card: from the key that asked for a context card to the card
///   laid out with what the core returned, in the same test build.
@MainActor
enum Metrics {
    static let subsystem = "com.stokaro.taskline"
    private static let log = Logger(subsystem: subsystem, category: "metrics")
    private static var reported: Set<String> = []
    /// The time of the last click on the menu bar item, in seconds of
    /// system uptime, the clock of an event's timestamp.
    private static var menuClick: TimeInterval?
    private static var panelRequest: ContinuousClock.Instant?
    /// The time of the key that asked for a context card, in seconds of
    /// system uptime.
    private static var cardRequest: TimeInterval?
    private static var monitors: [Any] = []

    /// Watches for clicks on the menu bar item. A click there reaches the
    /// app as a mouse-down in its status bar window. On macOS 27 a process
    /// of the system takes the click and only tells the app; only a global
    /// monitor of mouse events sees it then, at the item's place on the
    /// screen. That monitor sees every click on the screen, so the app
    /// installs it only when clicksElsewhere is set, in a test build that
    /// asks for it (MenuTiming). The timing starts at the event's own
    /// time, so a busy main thread that sees the event late still counts.
    static func start(clicksElsewhere: Bool) {
        guard monitors.isEmpty else { return }
        let local = NSEvent.addLocalMonitorForEvents(matching: .leftMouseDown) { event in
            if let window = event.window, isStatusBar(window) {
                menuClick = event.timestamp
            }
            return event
        }
        monitors = [local].compactMap(\.self)
        guard clicksElsewhere else { return }
        let global = NSEvent.addGlobalMonitorForEvents(matching: .leftMouseDown) { event in
            // Another app's event: its location is on the screen.
            let location = event.locationInWindow
            let timestamp = event.timestamp
            MainActor.assumeIsolated {
                if NSApp.windows.contains(where: { isStatusBar($0) && $0.frame.contains(location) }) {
                    menuClick = timestamp
                }
            }
        }
        monitors += [global].compactMap(\.self)
    }

    private static func isStatusBar(_ window: NSWindow) -> Bool {
        String(describing: type(of: window)).contains("StatusBar")
    }

    /// Records the first time event ("window" or "list") happened in this run.
    static func coldStart(_ event: String) {
        guard reported.insert(event).inserted, let elapsed = millisecondsSinceProcessStart() else { return }
        log.info("cold-start \(event, privacy: .public) ms=\(elapsed, format: .fixed(precision: 1), privacy: .public)")
    }

    /// Records that the popover's content appeared. Called from its
    /// onAppear, it takes the time one main-actor turn later, after the
    /// current pass of the run loop has laid the content out, but before
    /// the window server commits the frame.
    static func menuShown() {
        guard let click = menuClick else { return }
        menuClick = nil
        Task { @MainActor in
            let elapsed = ProcessInfo.processInfo.systemUptime - click
            guard elapsed >= 0, elapsed < 5 else { return }
            log.info("menu-open ms=\(elapsed * 1e3, format: .fixed(precision: 1), privacy: .public)")
        }
    }

    /// Records that the capture panel was asked for.
    static func capturePanelRequested() {
        panelRequest = .now
    }

    /// Records that the panel's content is shown, one main-actor turn after
    /// it was laid out, as menuShown does.
    static func capturePanelShown() {
        guard let request = panelRequest else { return }
        panelRequest = nil
        InteractionTrace.confirm(.panel, task: "panel", afterLayout: true)
        Task { @MainActor in
            let elapsed = request.duration(to: .now)
            guard elapsed < .seconds(5) else { return }
            let milliseconds = Double(elapsed.components.attoseconds) / 1e15 + Double(elapsed.components.seconds) * 1e3
            log.info("capture-panel ms=\(milliseconds, format: .fixed(precision: 1), privacy: .public)")
        }
    }

    /// The field calls this just after setDraft returns. Include time waiting
    /// on the main thread. The event and the draft text stay out of the log.
    static func captureDraftChanged() {
        guard measuresCapture, let event = NSApp.currentEvent, event.type == .keyDown else { return }
        let elapsed = ProcessInfo.processInfo.systemUptime - event.timestamp
        guard elapsed >= 0 else { return }
        log.info("capture-edit ms=\(elapsed * 1e3, format: .fixed(precision: 1), privacy: .public)")
    }

    /// Records how long the search typed in the main window took to show
    /// its results. Called when the search text changed, it takes the
    /// time from the key event one main-actor turn later, after the list
    /// of results was laid out, as menuShown does.
    ///
    /// It also logs how many tasks the search found, counted after the time
    /// is taken, so the UI lane can tell a search that found nothing without
    /// asking XCTest about thousands of rows, and how much of the time had
    /// passed when the app got to the new text, so a slow search tells
    /// whether the app was busy before or took long to show the results.
    static func searchChanged(_ query: String, found: @escaping @MainActor () -> Int) {
        guard measuresSearch, !TaskSearch(query).isEmpty, let event = NSApp.currentEvent, event.type == .keyDown
        else { return }
        let typed = event.timestamp
        let seen = (ProcessInfo.processInfo.systemUptime - typed) * 1e3
        Task { @MainActor in
            let elapsed = ProcessInfo.processInfo.systemUptime - typed
            guard elapsed >= 0, elapsed < 5 else { return }
            let ms = elapsed * 1e3
            let count = found()
            log.info(
                """
                search ms=\(ms, format: .fixed(precision: 1), privacy: .public) found=\(count, privacy: .public) \
                seen=\(seen, format: .fixed(precision: 1), privacy: .public)
                """)
        }
    }

    /// Records how long the search typed in Open Quickly took to show its
    /// rows, as searchChanged does for the main window.
    static func openQuicklyChanged(_ query: String, found: @escaping @MainActor () -> Int) {
        guard measuresSearch, !TaskSearch(query).isEmpty, let event = NSApp.currentEvent, event.type == .keyDown
        else { return }
        let typed = event.timestamp
        Task { @MainActor in
            let elapsed = ProcessInfo.processInfo.systemUptime - typed
            guard elapsed >= 0, elapsed < 5 else { return }
            let ms = elapsed * 1e3
            let count = found()
            log.info(
                "open-quickly ms=\(ms, format: .fixed(precision: 1), privacy: .public) found=\(count, privacy: .public)"
            )
        }
    }

    /// Records that a context card was asked for, at the time of the key
    /// that asked, or now without one.
    static func contextCardRequested() {
        guard measuresSearch else { return }
        let event = NSApp.currentEvent
        cardRequest = event?.type == .keyDown ? event?.timestamp : ProcessInfo.processInfo.systemUptime
    }

    /// Records that the card is shown, one main-actor turn after it was laid
    /// out, as menuShown does.
    static func contextCardShown() {
        guard let request = cardRequest else { return }
        cardRequest = nil
        Task { @MainActor in
            let elapsed = ProcessInfo.processInfo.systemUptime - request
            guard elapsed >= 0, elapsed < 5 else { return }
            log.info("context-card ms=\(elapsed * 1e3, format: .fixed(precision: 1), privacy: .public)")
        }
    }

    /// Whether this launch measures its searches and cards: a test build
    /// started with TASKLINE_MEASURE_SEARCH=1, as SearchPerformanceTests and
    /// ContextPerformanceTests do. Other tests use a small store, which
    /// would only blur the numbers.
    private static let measuresSearch: Bool = {
        guard let id = Bundle.main.bundleIdentifier, id != CorePaths.releaseBundleID,
            id != CorePaths.developmentBundleID
        else { return false }
        return ProcessInfo.processInfo.environment["TASKLINE_MEASURE_SEARCH"] == "1"
    }()

    private static let measuresCapture =
        Bundle.main.bundleIdentifier == "com.stokaro.taskline.test.ui"
        && ProcessInfo.processInfo.environment["TASKLINE_MEASURE_CAPTURE"] == "1"

    /// The time since the kernel started this process.
    private static func millisecondsSinceProcessStart() -> Double? {
        var info = kinfo_proc()
        var size = MemoryLayout<kinfo_proc>.stride
        var mib: [Int32] = [CTL_KERN, KERN_PROC, KERN_PROC_PID, getpid()]
        guard sysctl(&mib, u_int(mib.count), &info, &size, nil, 0) == 0 else { return nil }
        let start = info.kp_proc.p_un.__p_starttime
        var now = timeval()
        gettimeofday(&now, nil)
        let seconds = Double(now.tv_sec - start.tv_sec) + Double(now.tv_usec - start.tv_usec) / 1e6
        return seconds * 1e3
    }
}
