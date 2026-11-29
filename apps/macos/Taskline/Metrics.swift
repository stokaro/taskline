import AppKit
import Darwin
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
///   panel's content shown with the field focused, each time.
@MainActor
enum Metrics {
    static let subsystem = "com.stokaro.taskline"
    private static let log = Logger(subsystem: subsystem, category: "metrics")
    private static var reported: Set<String> = []
    private static var menuClick: ContinuousClock.Instant?
    private static var panelRequest: ContinuousClock.Instant?
    private static var monitor: Any?

    /// Watches for clicks on the menu bar item. A click there reaches the
    /// app as a mouse-down in its status bar window.
    static func start() {
        guard monitor == nil else { return }
        monitor = NSEvent.addLocalMonitorForEvents(matching: .leftMouseDown) { event in
            if let window = event.window, String(describing: type(of: window)).contains("StatusBar") {
                menuClick = .now
            }
            return event
        }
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
            let elapsed = click.duration(to: .now)
            guard elapsed < .seconds(5) else { return }
            let milliseconds = Double(elapsed.components.attoseconds) / 1e15 + Double(elapsed.components.seconds) * 1e3
            log.info("menu-open ms=\(milliseconds, format: .fixed(precision: 1), privacy: .public)")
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
        Task { @MainActor in
            let elapsed = request.duration(to: .now)
            guard elapsed < .seconds(5) else { return }
            let milliseconds = Double(elapsed.components.attoseconds) / 1e15 + Double(elapsed.components.seconds) * 1e3
            log.info("capture-panel ms=\(milliseconds, format: .fixed(precision: 1), privacy: .public)")
        }
    }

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
