import AppKit
import TasklineKit
import os

/// One measured operation in a UI-test launch. No identifiers, titles,
/// evidence or keystrokes leave the process. Correlate by task in memory
/// so a delayed acknowledgement cannot finish the next operation.
@MainActor
final class InteractionTrace {
    enum Kind: String {
        case panel, capture, complete, undo, park, seen, conflicts
    }

    private static let enabled =
        Bundle.main.bundleIdentifier == "com.stokaro.taskline.test.ui"
        && ProcessInfo.processInfo.environment["TASKLINE_MEASURE_ACTIONS"] == "1"
    private static let logger = Logger(subsystem: Metrics.subsystem, category: "metrics")
    private static let signposter = OSSignposter(logger: logger)
    private static var pending: [Kind: (task: String, trace: InteractionTrace)] = [:]

    private let kind: Kind
    private let startTime: TimeInterval
    private let interval: OSSignpostIntervalState
    private var finished = false

    private init(_ kind: Kind, at time: TimeInterval) {
        self.kind = kind
        startTime = time
        interval = Self.signposter.beginInterval(
            "Interaction", id: Self.signposter.makeSignpostID(),
            "\(kind.rawValue, privacy: .public)")
    }

    static func observeCaptures(in store: TaskStore) {
        guard enabled else { return }
        store.onCaptureAcknowledged = { id in confirm(.capture, task: id) }
    }

    static func start(_ kind: Kind) -> InteractionTrace? {
        guard enabled else { return nil }
        // A system-wide shortcut can arrive while another app owns the
        // keyboard. Use the shortcut callback instead of a stale local event.
        let now = ProcessInfo.processInfo.systemUptime
        if kind != .panel, let event = NSApp.currentEvent,
            [.keyDown, .keyUp, .leftMouseDown, .leftMouseUp].contains(event.type)
        {
            return InteractionTrace(kind, at: event.timestamp)
        }
        // The panel reports the queued ID after its synchronous save.
        // Without an input event, timing from here would miss that work.
        guard kind != .capture else { return nil }
        return InteractionTrace(kind, at: now)
    }

    func wait(for task: String) {
        Self.pending[kind] = (task, self)
    }

    static func confirm(_ kind: Kind, task: String, afterLayout: Bool = false) {
        guard enabled, let request = pending[kind], request.task == task else { return }
        pending[kind] = nil
        if afterLayout { request.trace.rendered() } else { request.trace.finish() }
    }

    /// The main-actor turn after SwiftUI laid out the changed view, matching
    /// the existing context-card and search measurements.
    func rendered() {
        Task { @MainActor in finish() }
    }

    func finish() {
        guard !finished else { return }
        let elapsed = ProcessInfo.processInfo.systemUptime - startTime
        finished = true
        Self.signposter.endInterval("Interaction", interval)
        let name = kind.rawValue
        Self.logger.info(
            "action-\(name, privacy: .public) ms=\(elapsed * 1e3, format: .fixed(precision: 2), privacy: .public)"
        )
    }
}
