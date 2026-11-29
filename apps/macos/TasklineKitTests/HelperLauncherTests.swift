import CryptoKit
import Foundation
import Synchronization
import Testing

@testable import TasklineKit

private let client = IPC.ClientInfo(name: "Taskline tests", buildID: "test")

private func configuration(
    _ scratch: ScratchDirectory, _ paths: CorePaths, helper: String
) -> HelperLauncher.Configuration {
    var configuration = HelperLauncher.Configuration(
        helper: URL(fileURLWithPath: helper), paths: paths, environment: ["PATH": "/usr/bin:/bin"],
        log: URL(fileURLWithPath: scratch.path).appending(path: "logs/core.log"), client: client)
    configuration.startWait = .seconds(10)
    return configuration
}

private func buildID(of path: String) throws -> String {
    "sha256:"
        + SHA256.hash(data: try Data(contentsOf: URL(fileURLWithPath: path))).map { String(format: "%02x", $0) }
        .joined()
}

@Suite("Helper launcher")
struct HelperLauncherTests {
    /// A core that already serves the store is used as it is; nothing is
    /// started.
    @Test func usesTheRunningCore() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let hello = try FakeCoreServer.helloResult()
        let server = try FakeCoreServer(paths: paths) { _ in .result(hello) }
        defer { server.stop() }
        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: scratch.path + "/none"))
        let session = try await launcher.session()
        session.close()
        #expect(server.requests.map(\.method) == ["hello"], "no drain without a bundled helper to hand off to")
    }

    @Test func reportsAnIncompatibleCoreWithoutStartingOne() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let server = try FakeCoreServer(paths: paths) { _ in
            .error(code: "incompatible_version", message: "no common version")
        }
        defer { server.stop() }
        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: "/usr/bin/false"))
        await #expect(throws: LaunchFailure.incompatible(core: nil, app: IPC.supported)) {
            try await launcher.session()
        }
    }

    /// Restart Core asks the incompatible core to hand off, on the
    /// connection whose hello it refused, with the versions the app speaks.
    @Test func restartCoreAsksAnIncompatibleCoreToHandOff() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let server = try FakeCoreServer(paths: paths) { request in
            switch request.method {
            case "drain":
                .result(
                    .object([
                        "state": .string("draining"),
                        "target_build_id": .string("sha256:" + String(repeating: "b", count: 64)),
                    ]))
            default: .error(code: "incompatible_version", message: "no common version")
            }
        }
        defer { server.stop() }
        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: "/usr/bin/false"))
        await launcher.replaceIncompatibleCore()
        #expect(server.requests.map(\.method) == ["hello", "drain"])
        let api = try JSONEncoder.ipc.encode(IPC.supported)
        #expect(
            server.requests.last?.params == .object(["api": try JSONDecoder().decode(JSONValue.self, from: api)]))
    }

    /// Restart Core looks at what serves the socket when the user asks: a
    /// core that is compatible by then, or no core, is left alone.
    @Test func restartCoreChecksWhatServesTheSocketNow() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: "/usr/bin/false"))
        await launcher.replaceIncompatibleCore()

        let hello = try FakeCoreServer.helloResult()
        let server = try FakeCoreServer(paths: paths) { _ in .result(hello) }
        defer { server.stop() }
        await launcher.replaceIncompatibleCore()
        #expect(server.requests.map(\.method) == ["hello"])
    }

    /// The incompatible core in a process of its own, which refuses to hand
    /// off: Restart Core stops that process, the one the kernel reports as
    /// the peer, and no other. Asked again after that core is gone, it
    /// signals nothing: the process the store met earlier is not the one
    /// it would signal.
    @MainActor
    @Test func restartCoreStopsOnlyTheProcessThatServesTheSocket() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let bystander = try Process.run(URL(fileURLWithPath: "/bin/sleep"), arguments: ["60"])
        defer { bystander.end() }
        let foreign = try ForeignCore(paths: paths)
        defer { foreign.stop() }
        let layout = try RuntimeLayout.locate(paths)
        // Python can take more than 10 s to start on a loaded Mac. A
        // stand-in that died ends the wait at once.
        let serving = await eventually("the foreign core serves", timeout: .seconds(30)) {
            !foreign.process.isRunning || (try? layout.verify()) != nil
        }
        guard serving else { return }
        guard foreign.process.isRunning else {
            Issue.record("the foreign core exited with status \(foreign.process.terminationStatus) before it served")
            return
        }

        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: "/usr/bin/false"))
        await #expect(throws: LaunchFailure.incompatible(core: nil, app: IPC.supported)) {
            try await launcher.session()
        }
        await launcher.replaceIncompatibleCore()
        guard foreign.process.waitForExit(.seconds(10), "Restart Core did not stop the foreign core") else { return }
        #expect(foreign.process.terminationReason == .uncaughtSignal)
        #expect(foreign.process.terminationStatus == SIGTERM)

        let later = try Process.run(URL(fileURLWithPath: "/bin/sleep"), arguments: ["60"])
        defer { later.end() }
        await launcher.replaceIncompatibleCore()
        #expect(bystander.isRunning)
        #expect(later.isRunning)
    }

    /// A process ID that names another process than the one verified, as
    /// after the system reused it, is never signaled, and neither is the
    /// app itself.
    @Test func aReusedProcessIDIsNeverSignaled() throws {
        let sleeper = try Process.run(URL(fileURLWithPath: "/bin/sleep"), arguments: ["60"])
        defer { sleeper.end() }
        let identity = try #require(ProcessIdentity(running: sleeper.processIdentifier))
        let earlier = ProcessIdentity(pid: identity.pid, startedAt: identity.startedAt - 1)
        #expect(!earlier.isRunning)
        #expect(!HelperLauncher.signal(earlier))
        #expect(!HelperLauncher.signal(try #require(ProcessIdentity(running: getpid()))))
        #expect(sleeper.isRunning)
        #expect(HelperLauncher.signal(identity))
        guard sleeper.waitForExit(.seconds(10), "the signaled process did not exit") else { return }
        #expect(sleeper.terminationReason == .uncaughtSignal)
        #expect(sleeper.terminationStatus == SIGTERM)
    }

    @Test func reportsAMissingHelper() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let missing = scratch.path + "/Taskline.app/Contents/Helpers/taskline"
        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: missing))
        await #expect(throws: LaunchFailure.helperMissing(path: missing)) { try await launcher.session() }
    }

    /// A helper that exits at once is started at most three times in the
    /// window; the third exit and every later attempt report it, without
    /// another start, until the user asks to try again.
    @Test func stopsRestartingAHelperThatKeepsExiting() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: "/usr/bin/false"))
        var exits = launcher.exits.makeAsyncIterator()
        for _ in 0..<2 {
            await #expect(throws: LaunchFailure.unavailable("the helper exited while it started")) {
                try await launcher.session()
            }
            #expect(await exits.next() == 1)
        }
        let log = URL(fileURLWithPath: scratch.path).appending(path: "logs/core.log")
        await #expect(throws: LaunchFailure.helperKeepsExiting(log: log)) { try await launcher.session() }
        await #expect(throws: LaunchFailure.helperKeepsExiting(log: log)) { try await launcher.session() }
        #expect(await exits.next() == 1, "the third start exited")
        await launcher.allowRestart()
        await #expect(throws: LaunchFailure.unavailable("the helper exited while it started")) {
            try await launcher.session()
        }
        let mode = try FileManager.default.attributesOfItem(atPath: log.path)[.posixPermissions] as? Int
        #expect(mode == 0o600)
        #expect(FileManager.default.fileExists(atPath: scratch.path + "/logs/core.previous.log"))
    }

    /// A core of another build is asked to hand off; a refusal leaves it
    /// serving, and the reason is kept.
    @Test func keepsServingWhenTheDrainIsRefused() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let hello = try FakeCoreServer.helloResult(buildID: "sha256:" + String(repeating: "a", count: 64))
        let server = try FakeCoreServer(paths: paths) { request in
            switch request.method {
            case "hello": .result(hello)
            case "drain":
                .result(
                    .object([
                        "state": .string("running"),
                        "refusal": .object(["reason": .string("unchanged"), "message": .string("same build")]),
                    ]))
            default: .close
            }
        }
        defer { server.stop() }
        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: "/usr/bin/true"))
        let session = try await launcher.session()
        session.close()
        #expect(server.requests.map(\.method) == ["hello", "drain"])
        #expect(await launcher.lastDrainRefusal?.reason == .unchanged)
    }

    /// An accepted drain hands off to the new build; the launcher then
    /// connects to it and does not drain it again.
    @Test func connectsToTheNewBuildAfterAHandoff() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let target = try buildID(of: "/usr/bin/true")
        let old = try FakeCoreServer.helloResult(buildID: "sha256:" + String(repeating: "a", count: 64))
        let new = try FakeCoreServer.helloResult(buildID: target)
        let drained = Mutex(false)
        let server = try FakeCoreServer(paths: paths) { request in
            switch request.method {
            case "hello": return .result(drained.withLock { $0 } ? new : old)
            case "drain":
                drained.withLock { $0 = true }
                return .result(.object(["state": .string("draining"), "target_build_id": .string(target)]))
            default: return .close
            }
        }
        defer { server.stop() }
        let launcher = HelperLauncher(configuration: configuration(scratch, paths, helper: "/usr/bin/true"))
        let session = try await launcher.session()
        #expect(session.hello.server.buildID == target)
        session.close()
        #expect(server.requests.map(\.method) == ["hello", "drain", "hello"])
    }
}

/// The app against the real Go helper, built by `make native-helper`.
/// native-xcode.sh passes its path as TEST_RUNNER_TASKLINE_TEST_HELPER;
/// TASKLINE_REQUIRE_HELPER makes a missing helper a failure instead of a
/// skip, so the lane cannot pass without these tests.
@Suite("Real helper", .serialized, .enabled(if: RealHelper.path != nil || RealHelper.required))
struct RealHelperTests {
    let helper: String
    let scratch: ScratchDirectory
    let paths: CorePaths

    init() throws {
        helper = try #require(RealHelper.path, "TASKLINE_TEST_HELPER names no executable helper")
        scratch = try ScratchDirectory()
        paths = try scratch.corePaths()
    }

    private func launcher() -> HelperLauncher {
        HelperLauncher(configuration: configuration(scratch, paths, helper: helper))
    }

    @Test func startsServesAndRestartsTheCore() async throws {
        let launcher = launcher()
        let first = try await launcher.session()
        // The socket the helper reports is the one the app derives.
        let log = try String(contentsOf: launcher.configuration.log, encoding: .utf8)
        let layout = try RuntimeLayout.locate(paths)
        #expect(log.contains("serving \(layout.socket)"), "the helper serves another socket: \(log)")
        // The app computes the helper's build ID the way the core does, so
        // it does not ask its own helper to hand off.
        #expect(first.hello.server.buildID == (try buildID(of: helper)))
        #expect(await launcher.lastDrainRefusal == nil)
        let workspace = try #require(first.hello.workspaces.first { $0.kind == .local }).id

        let key = UUID().uuidString.lowercased()
        let id = UUID().uuidString.lowercased()
        let create = IPC.CreateTaskParams(workspaceID: workspace, idempotencyKey: key, id: id, title: "From the app")
        let created = try await first.call(
            .tasksCreate, create, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        #expect(created.task?.summary.id == id)
        let replayed = try await first.call(
            .tasksCreate, create, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        #expect(replayed.replayed == true)
        #expect(replayed.commitSeq == created.commitSeq)

        let head = try await first.call(
            .changesList, IPC.ListChangesParams(workspaceID: workspace, afterSeq: Int64(1) << 62),
            as: IPC.ListChangesResult.self, timeout: IPC.defaultTimeout)
        #expect(head.reset)
        let complete = IPC.CompleteTaskParams(
            workspaceID: workspace, idempotencyKey: UUID().uuidString.lowercased(), id: id,
            expectedRevision: try #require(created.task?.summary.revision))
        let completed = try await first.call(
            .tasksComplete, complete, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        #expect(completed.task?.summary.status == .completed)
        let feed = try await first.call(
            .changesList,
            IPC.ListChangesParams(workspaceID: workspace, epoch: head.epoch, afterSeq: head.nextSeq, afterIndex: 0),
            as: IPC.ListChangesResult.self, timeout: IPC.defaultTimeout)
        #expect(!feed.reset)
        #expect(feed.nextIndex == nil, "a page that ends at a commit")
        #expect(feed.changes.contains { $0.id == id && $0.revision == completed.task?.summary.revision })

        let reopen = IPC.ReopenTaskParams(
            workspaceID: workspace, idempotencyKey: UUID().uuidString.lowercased(), id: id,
            expectedRevision: try #require(completed.task?.summary.revision))
        let reopened = try await first.call(
            .tasksReopen, reopen, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        #expect(reopened.task?.summary.status == .open)

        // A crash of the helper: the launcher reports the exit and starts
        // a new one on the next session, which serves the same store.
        let pid = first.hello.server.pid
        #expect((first as? CoreSession)?.peerPID == pid, "the kernel reports the helper as the peer")
        var exits = launcher.exits.makeAsyncIterator()
        kill(pid, SIGKILL)
        #expect(await exits.next() != nil)
        let second = try await launcher.session()
        #expect(second.hello.server.pid != pid)
        let task = try await second.call(
            .tasksGet, IPC.GetTaskParams(workspaceID: workspace, id: id), as: IPC.Task.self, timeout: IPC.defaultTimeout
        )
        #expect(task.summary.title == "From the app")
        second.close()

        // Quit stops the core the app started and releases the store.
        await launcher.stopOwnedCore()
        #expect(try layout.lockHeld() == false)
        #expect(!FileManager.default.fileExists(atPath: launcher.configuration.ownerRecord.path))
    }

    /// A core started from the command line, even with the app's own
    /// helper, is not the app's: Quit leaves it serving.
    @Test func quitLeavesACommandLineCoreAlone() async throws {
        let core = Process()
        core.executableURL = URL(fileURLWithPath: helper)
        core.arguments = ["core", "serve-local"]
        core.environment = paths.helperEnvironment(from: ["PATH": "/usr/bin:/bin"])
        core.standardInput = FileHandle.nullDevice
        core.standardOutput = FileHandle.nullDevice
        core.standardError = FileHandle.nullDevice
        try core.run()
        defer { core.end() }
        let layout = try RuntimeLayout.locate(paths)
        await eventually("the command-line core holds the lock") { (try? layout.lockHeld()) == true }

        let launcher = launcher()
        let session = try await launcher.session()
        #expect(session.hello.server.pid == core.processIdentifier, "the app uses the running core")
        session.close()
        await launcher.stopOwnedCore()
        #expect(core.isRunning, "Quit stopped a core the app did not start")
        #expect(try layout.lockHeld())
    }

    /// A core that an earlier run started and did not stop, as after a
    /// crash, is still the app's: the next run's Quit stops it.
    @Test func quitStopsTheCoreAnEarlierRunStarted() async throws {
        let earlier = launcher()
        let first = try await earlier.session()
        let pid = first.hello.server.pid
        first.close()

        let later = launcher()
        let second = try await later.session()
        #expect(second.hello.server.pid == pid, "the later run uses the running core")
        second.close()
        await later.stopOwnedCore()
        #expect(try RuntimeLayout.locate(paths).lockHeld() == false)
        #expect(!FileManager.default.fileExists(atPath: later.configuration.ownerRecord.path))
    }

    /// The store end to end: a capture made before the core runs is saved
    /// once, and the list shows it.
    @MainActor
    @Test func capturesThroughTheStore() async throws {
        let launcher = launcher()
        let store = TaskStore(
            provider: launcher,
            stateStore: AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "state.json")))
        store.setDraft("Captured before the core ran", for: .menu)
        store.capture(from: .menu)
        store.start()
        await eventually("the capture is saved", timeout: .seconds(30)) {
            store.pendingCount == 0 && store.connection == .connected
        }
        #expect(store.rows(.all).map(\.title) == ["Captured before the core ran"])
        await store.prepareForQuit()
        #expect(try RuntimeLayout.locate(paths).lockHeld() == false)
    }
}

enum RealHelper {
    static var path: String? { executable("TASKLINE_TEST_HELPER") }

    /// Another build of the same source, for the upgrade tests.
    static var next: String? { executable("TASKLINE_TEST_HELPER_NEXT") }

    private static func executable(_ variable: String) -> String? {
        guard let path = ProcessInfo.processInfo.environment[variable], !path.isEmpty,
            FileManager.default.isExecutableFile(atPath: path)
        else { return nil }
        return path
    }

    static var required: Bool { ProcessInfo.processInfo.environment["TASKLINE_REQUIRE_HELPER"] == "1" }
}

/// A core in a process of its own that speaks no version this app speaks:
/// it answers every request, drain too, with incompatible_version, as a
/// core of another major version that cannot hand off does.
private final class ForeignCore {
    let process = Process()

    private static let script = """
        import json, os, socket, sys
        path = sys.argv[1]
        server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        server.bind(path)
        os.chmod(path, 0o600)
        server.listen(8)
        while True:
            connection, _ = server.accept()
            with connection, connection.makefile("rwb") as stream:
                for line in stream:
                    request = json.loads(line)
                    data = {"code": "incompatible_version", "retryable": False, "request_id": "foreign-1"}
                    error = {"code": -32000, "message": "no common version", "data": data}
                    reply = {"jsonrpc": "2.0", "id": request.get("id"), "error": error}
                    stream.write(json.dumps(reply).encode() + b"\\n")
                    stream.flush()
        """

    init(paths: CorePaths) throws {
        let layout = try RuntimeLayout.locate(paths)
        for dir in [(layout.dir as NSString).deletingLastPathComponent, layout.dir] {
            try FileManager.default.createDirectory(
                atPath: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
            chmod(dir, 0o700)
        }
        process.executableURL = URL(fileURLWithPath: "/usr/bin/python3")
        process.arguments = ["-I", "-c", Self.script, layout.socket]
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = FileHandle.nullDevice
        try process.run()
    }

    func stop() { process.end() }
}
