import CryptoKit
import Foundation
import Testing

@testable import TasklineKit

/// An app upgrade while a coding agent's MCP session is open, with the real
/// helper: TASKLINE_TEST_HELPER is the build the app bundles and
/// TASKLINE_TEST_HELPER_NEXT another build of the same source, which
/// native-xcode.sh makes. The helper sits at the path an installed app
/// gives it, and the upgrade replaces that file the way bundle-helper.sh
/// installs one: a new file renamed over the old.
///
/// The agent runs `taskline mcp` from the installed path, as
/// `taskline mcp register` tells it to. Two upgrades are covered:
/// replacing the app while it runs, when the upgraded app's launcher has
/// the core hand off to the new binary in place (docs/api-and-mcp.md,
/// "Handoff"), and quitting the old app before the new one starts a core.
/// In both the agent keeps its bridge: the bridge sends each call on a new
/// session with whichever core serves.
@MainActor
@Suite(
    "App upgrade with an MCP session", .serialized,
    .enabled(if: (RealHelper.path != nil && RealHelper.next != nil) || RealHelper.required))
struct AppUpgradeTests {
    let current: String
    let next: String
    let scratch: ScratchDirectory
    let paths: CorePaths
    /// The helper of the installed app.
    let installed: String

    init() throws {
        current = try #require(RealHelper.path, "TASKLINE_TEST_HELPER names no executable helper")
        next = try #require(RealHelper.next, "TASKLINE_TEST_HELPER_NEXT names no executable helper")
        scratch = try ScratchDirectory()
        paths = try scratch.corePaths()
        let helpers = try scratch.directory("Taskline.app/Contents/Helpers", mode: 0o755)
        installed = helpers + "/taskline"
        try FileManager.default.copyItem(atPath: current, toPath: installed)
    }

    private func launcher() -> HelperLauncher {
        var configuration = HelperLauncher.Configuration(
            helper: URL(fileURLWithPath: installed), paths: paths, environment: ["PATH": "/usr/bin:/bin"],
            log: URL(fileURLWithPath: scratch.path).appending(path: "logs/core.log"),
            client: IPC.ClientInfo(name: "Taskline upgrade tests", buildID: "test"))
        configuration.startWait = .seconds(30)
        return HelperLauncher(configuration: configuration)
    }

    private var environment: [String: String] { paths.helperEnvironment(from: ["PATH": "/usr/bin:/bin"]) }

    private func buildID(of path: String) throws -> String {
        let digest = SHA256.hash(data: try Data(contentsOf: URL(fileURLWithPath: path)))
        return "sha256:" + digest.map { String(format: "%02x", $0) }.joined()
    }

    /// Installs the next build at the installed path.
    private func upgrade() throws {
        let staged = installed + ".new"
        try FileManager.default.copyItem(atPath: next, toPath: staged)
        guard rename(staged, installed) == 0 else { throw POSIXError(.init(rawValue: errno) ?? .EIO) }
    }

    /// Runs the copy bundled at the installed path against the scratch store.
    private func command(_ arguments: [String]) throws {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: installed)
        process.arguments = arguments
        process.environment = environment
        process.standardOutput = FileHandle.nullDevice
        let log = URL(fileURLWithPath: scratch.path).appending(path: "helper-command.log")
        try Data().write(to: log)
        let errors = try FileHandle(forWritingTo: log)
        defer { try? errors.close() }
        process.standardError = errors
        try process.run()
        let exited = process.waitForExit(.seconds(60), "taskline \(arguments.joined(separator: " ")) did not exit")
        let stderr = try String(contentsOf: log, encoding: .utf8)
        try #require(exited && process.terminationStatus == 0, Comment(rawValue: stderr))
    }

    private func bridge(_ client: String) async throws -> MCPBridge {
        try command(["mcp", "register", client, "--json"])
        let bridge = try MCPBridge(
            helper: installed, client: client, environment: environment,
            log: URL(fileURLWithPath: scratch.path).appending(path: "mcp-\(client).log"))
        try await bridge.initialize()
        return bridge
    }

    private func titles(_ bridge: MCPBridge) async throws -> Set<String> {
        let list = try await bridge.call("tasks_list")
        let tasks = try #require(list["tasks"] as? [[String: Any]])
        return Set(tasks.compactMap { $0["title"] as? String })
    }

    private func create(_ title: String, through bridge: MCPBridge) async throws {
        let result = try await bridge.call("tasks_create", ["title": title])
        let task = try #require(result["task"] as? [String: Any])
        #expect(task["title"] as? String == title)
    }

    @Test func theSessionGoesOnThroughAnInPlaceUpgrade() async throws {
        let old = launcher()
        // Also on a failed requirement; both stops do nothing a second time.
        defer { await old.stopOwnedCore() }
        let first = try await old.session()
        let pid = first.hello.server.pid
        #expect(first.hello.server.buildID == (try buildID(of: current)))
        first.close()

        let agent = try await bridge("upgrade-agent")
        defer { await agent.stop() }
        try await create("Before the upgrade", through: agent)

        try upgrade()
        let target = try buildID(of: installed)
        #expect(target != (try buildID(of: current)), "the next build differs from the current one")
        // The upgraded app finds a core of another build and has it replace
        // itself with the binary at its launch path.
        let upgraded = try await launcher().session()
        #expect(upgraded.hello.server.buildID == target)
        #expect(upgraded.hello.server.pid == pid, "the core replaced its image in place")
        upgraded.close()

        try await create("After the upgrade", through: agent)
        #expect(try await titles(agent) == ["Before the upgrade", "After the upgrade"])
        #expect(agent.isRunning, "the agent kept its bridge")

        await agent.stop()
        await old.stopOwnedCore()
        #expect(try RuntimeLayout.locate(paths).lockHeld() == false, "the core stopped")
    }

    @Test func aBackupRestoresOriginalTaskIDsBeforeTheClientReconnects() async throws {
        let running = launcher()
        defer { await running.stopOwnedCore() }
        try await running.session().close()

        let agent = try await bridge("restore-agent")
        defer { await agent.stop() }
        let result = try await agent.call("tasks_create", ["title": "Prepare the desk guide"])
        let task = try #require(result["task"] as? [String: Any])
        let id = try #require(task["id"] as? String)
        let revision = try #require(task["revision"] as? Int64)
        let backup = scratch.path + "/before-completion.sqlite"
        try command(["store", "backup", backup, "--json"])

        let completed = try await agent.call("tasks_complete", ["id": id, "expected_revision": revision])
        #expect((completed["task"] as? [String: Any])?["status"] as? String == "completed")
        try await create("Created after the backup", through: agent)
        await running.stopOwnedCore()
        #expect(try RuntimeLayout.locate(paths).lockHeld() == false)
        try command(["store", "restore", backup, "--json"])

        let restored = launcher()
        defer { await restored.stopOwnedCore() }
        try await restored.session().close()
        let read = try await agent.call("tasks_get", ["id": id])
        let record = try #require(read["task"] as? [String: Any])
        #expect(record["id"] as? String == id)
        #expect(record["title"] as? String == "Prepare the desk guide")
        #expect(record["status"] as? String == "open")
        #expect(try await titles(agent) == ["Prepare the desk guide"])
        #expect(agent.isRunning)
    }

    @Test func theSessionReconnectsWhenTheOldAppQuitsFirst() async throws {
        let old = launcher()
        // Also on a failed requirement; the stops do nothing a second time.
        defer { await old.stopOwnedCore() }
        let first = try await old.session()
        let pid = first.hello.server.pid
        first.close()

        let agent = try await bridge("restart-agent")
        defer { await agent.stop() }
        try await create("Before quitting", through: agent)

        // Quit stops the core the app started. The core has no session
        // lease yet that would keep it for the agent (docs/architecture.md
        // §2), so the agent is without a core until the new app starts one.
        await old.stopOwnedCore()
        #expect(try RuntimeLayout.locate(paths).lockHeld() == false)
        try upgrade()
        let new = launcher()
        defer { await new.stopOwnedCore() }
        let started = try await new.session()
        #expect(started.hello.server.buildID == (try buildID(of: installed)))
        #expect(started.hello.server.pid != pid)
        started.close()

        try await create("After the restart", through: agent)
        #expect(try await titles(agent) == ["Before quitting", "After the restart"])
        #expect(agent.isRunning, "the agent kept its bridge")

        await agent.stop()
        await new.stopOwnedCore()
        #expect(try RuntimeLayout.locate(paths).lockHeld() == false, "the core stopped")
    }
}
