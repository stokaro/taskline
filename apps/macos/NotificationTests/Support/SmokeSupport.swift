import Foundation
import TasklineKit
import Testing

/// A store of its own below /tmp and the real helper serving it, started
/// through HelperLauncher as the app starts it. native-xcode.sh passes the
/// helper build/helper holds, the binary the app bundles, as
/// TEST_RUNNER_TASKLINE_TEST_HELPER.
@MainActor
final class SmokeCore {
    let scratch: String
    let paths: CorePaths
    let launcher: HelperLauncher
    let store: TaskStore

    init() throws {
        let environment = ProcessInfo.processInfo.environment
        let helper = try #require(
            environment["TASKLINE_TEST_HELPER"].flatMap { $0.isEmpty ? nil : $0 },
            "TASKLINE_TEST_HELPER names no helper; run the tests through scripts/native-xcode.sh notifications")
        var template = Array("/tmp/tl-n-XXXXXX".utf8CString)
        let made = try #require(mkdtemp(&template), "no scratch directory")
        let real = try #require(realpath(made, nil))
        defer { free(real) }
        scratch = String(cString: real)
        for name in ["data", "run"] {
            try FileManager.default.createDirectory(
                atPath: scratch + "/" + name, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        }
        paths = CorePaths(dataDir: scratch + "/data", runtimeBase: scratch + "/run")
        var configuration = HelperLauncher.Configuration(
            helper: URL(fileURLWithPath: helper), paths: paths, environment: ["PATH": "/usr/bin:/bin"],
            log: URL(fileURLWithPath: scratch).appending(path: "logs/core.log"),
            client: IPC.ClientInfo(name: "Taskline notification tests", buildID: "test"))
        configuration.startWait = .seconds(30)
        launcher = HelperLauncher(configuration: configuration)
        store = TaskStore(
            provider: launcher,
            stateStore: AppStateStore(url: URL(fileURLWithPath: scratch).appending(path: "state.json")))
    }

    /// The adapter's texts; the tests do not read them.
    static let texts = TaskNotifications.Texts(
        complete: "Complete", snooze: { "Snooze \($0.rawValue)" }, reminder: "Reminder",
        missedTitle: { _ in "Missed Reminders" }, missedBody: { titles, _ in titles.joined(separator: ", ") })

    /// Captures title through the store, as the menu does, and returns the
    /// task once the core has it.
    func capture(_ title: String) async throws -> IPC.TaskSummary {
        store.start()
        store.setDraft(title, for: .menu)
        guard case .queued(let id) = store.capture(from: .menu) else {
            Issue.record("the capture was not queued")
            throw CancellationError()
        }
        await eventually("the capture is saved", timeout: .seconds(30)) {
            store.pendingCount == 0 && store.task(id) != nil
        }
        return try #require(store.task(id))
    }

    /// The task as the core has it now, read on a session of its own.
    func stored(_ id: String) async throws -> IPC.TaskSummary {
        let session = try await launcher.session()
        defer { session.close() }
        let workspace = try #require(session.hello.workspaces.first { $0.kind == .local }).id
        let task = try await session.call(
            .tasksGet, IPC.GetTaskParams(workspaceID: workspace, id: id), as: IPC.Task.self, timeout: .seconds(10))
        return task.summary
    }

    /// Reopens the task as another client would.
    func reopenElsewhere(_ task: IPC.TaskSummary) async throws {
        let session = try await launcher.session()
        defer { session.close() }
        let params = IPC.ReopenTaskParams(
            workspaceID: task.workspaceID, idempotencyKey: UUID().uuidString.lowercased(), id: task.id,
            expectedRevision: task.revision)
        _ = try await session.call(.tasksReopen, params, as: IPC.MutationResult.self, timeout: .seconds(10))
    }

    /// Stops the core and removes the store.
    func finish() async {
        await store.prepareForQuit()
        try? FileManager.default.removeItem(atPath: scratch)
    }

    /// Runs body with a new core and store, then stops the core and removes
    /// the store, also when body throws or a requirement in it fails, so no
    /// run leaves a helper behind.
    static func run(_ body: (SmokeCore) async throws -> Void) async throws {
        let core = try SmokeCore()
        do {
            try await body(core)
        } catch {
            await core.finish()
            throw error
        }
        await core.finish()
    }
}

/// Waits until condition holds, checking every 50 ms, or records an issue
/// after timeout.
@MainActor
func eventually(
    _ comment: Comment? = nil, timeout: Duration = .seconds(10), sourceLocation: SourceLocation = #_sourceLocation,
    _ condition: () async throws -> Bool
) async rethrows {
    let deadline = ContinuousClock.now + timeout
    while ContinuousClock.now < deadline {
        if try await condition() { return }
        try? await Task.sleep(for: .milliseconds(50))
    }
    Issue.record(comment ?? "the condition did not hold in time", sourceLocation: sourceLocation)
}
