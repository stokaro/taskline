import Darwin
import Foundation
import Synchronization
import Testing

@testable import TasklineKit

private let client = IPC.ClientInfo(name: "Taskline tests", buildID: "test")

/// A fake core that answers hello and then hands every other request to
/// handler.
private func core(
    _ paths: CorePaths, hello: JSONValue? = nil,
    _ handler: @escaping @Sendable (FakeRequest) -> FakeReply = { _ in .close }
) throws -> FakeCoreServer {
    let hello = try hello ?? FakeCoreServer.helloResult()
    return try FakeCoreServer(paths: paths) { request in
        request.method == "hello" ? .result(hello) : handler(request)
    }
}

@Suite("Session")
struct CoreSessionTests {
    @Test func opensWithHelloAndChecksThePeer() async throws {
        let scratch = try ScratchDirectory()
        let server = try core(try scratch.corePaths())
        defer { server.stop() }
        let session = try await CoreSession.open(socket: server.layout.socket, client: client)
        defer { session.close() }
        #expect(session.peerPID == getpid())
        #expect(session.hello.state == .running)
        #expect(session.hello.workspaces.first?.kind == .local)
        let hello = try #require(server.requests.first)
        #expect(hello.id == .int(1))
        guard case .object(let params)? = hello.params, case .object(let sent)? = params["client"] else {
            Issue.record("hello carries no client")
            return
        }
        #expect(sent["name"] == .string("Taskline tests"))
        #expect(params["credential"] == nil)
    }

    @Test func sendsTheDeadlineAndMatchesTheID() async throws {
        let scratch = try ScratchDirectory()
        let server = try core(try scratch.corePaths()) { request in
            .result(.object(["tasks": .array([]), "seen": request.id]))
        }
        defer { server.stop() }
        let session = try await CoreSession.open(socket: server.layout.socket, client: client)
        defer { session.close() }
        let params = IPC.ListTasksParams(workspaceID: "w")
        let page = try await session.call(.tasksList, params, as: IPC.ListTasksResult.self, timeout: .seconds(3))
        #expect(page.tasks.isEmpty)
        let sent = try #require(server.requests.last)
        #expect(sent.method == "tasks.list")
        #expect(sent.timeoutMS == 3000)
        #expect(sent.id == .int(2))
    }

    @Test func reportsAnErrorResponse() async throws {
        let scratch = try ScratchDirectory()
        let server = try core(try scratch.corePaths()) { _ in .error(code: "not_found", message: "no such task") }
        defer { server.stop() }
        let session = try await CoreSession.open(socket: server.layout.socket, client: client)
        defer { session.close() }
        await #expect {
            try await session.call(.tasksGet, IPC.GetTaskParams(workspaceID: "w", id: "t"), as: IPC.Task.self)
        } throws: { error in
            (error as? CallError)?.code == .notFound
        }
        #expect(!session.isBroken)
    }

    /// A reply for another request, or one over the frame limit, ends the
    /// session: the stream can no longer be trusted.
    @Test func breaksOnAForeignID() async throws {
        let scratch = try ScratchDirectory()
        let server = try core(try scratch.corePaths()) { _ in
            .raw(Data(#"{"jsonrpc":"2.0","id":99,"result":{"tasks":[]}}"#.utf8 + [UInt8(ascii: "\n")]))
        }
        defer { server.stop() }
        let session = try await CoreSession.open(socket: server.layout.socket, client: client)
        await #expect(throws: SessionError.self) {
            try await session.call(.tasksList, IPC.ListTasksParams(workspaceID: "w"), as: IPC.ListTasksResult.self)
        }
        #expect(session.isBroken)
    }

    @Test func breaksOnAnOversizedFrame() async throws {
        let scratch = try ScratchDirectory()
        let server = try core(try scratch.corePaths()) { _ in
            .raw(Data(repeating: UInt8(ascii: "x"), count: IPC.maxFrameBytes + 10))
        }
        defer { server.stop() }
        let session = try await CoreSession.open(socket: server.layout.socket, client: client)
        await #expect(throws: SessionError.transport(.frameTooLarge)) {
            try await session.call(.tasksList, IPC.ListTasksParams(workspaceID: "w"), as: IPC.ListTasksResult.self)
        }
        #expect(session.isBroken)
    }

    @Test func timesOutWithoutAnAnswer() async throws {
        let scratch = try ScratchDirectory()
        let server = try core(try scratch.corePaths()) { _ in .silence }
        defer { server.stop() }
        let session = try await CoreSession.open(socket: server.layout.socket, client: client)
        let started = ContinuousClock.now
        await #expect(throws: SessionError.transport(.timedOut)) {
            try await session.call(
                .tasksList, IPC.ListTasksParams(workspaceID: "w"), as: IPC.ListTasksResult.self,
                timeout: .milliseconds(200))
        }
        // The deadline plus the grace for the server's own timeout answer.
        #expect(started.duration(to: .now) < .seconds(3))
    }

    @Test func cancellationEndsTheCall() async throws {
        let scratch = try ScratchDirectory()
        let server = try core(try scratch.corePaths()) { _ in .silence }
        defer { server.stop() }
        let session = try await CoreSession.open(socket: server.layout.socket, client: client)
        let call = Task {
            try await session.call(.tasksList, IPC.ListTasksParams(workspaceID: "w"), as: IPC.ListTasksResult.self)
        }
        try await Task.sleep(for: .milliseconds(100))
        call.cancel()
        await #expect(throws: (any Error).self) { try await call.value }
    }

    @Test func refusesARequestOverTheLimit() async throws {
        let scratch = try ScratchDirectory()
        let server = try core(try scratch.corePaths()) { _ in .close }
        defer { server.stop() }
        let session = try await CoreSession.open(socket: server.layout.socket, client: client)
        defer { session.close() }
        let params = IPC.CreateTaskParams(
            workspaceID: "w", idempotencyKey: "k", id: nil, title: String(repeating: "x", count: IPC.maxFrameBytes))
        await #expect(throws: SessionError.requestTooLarge) {
            try await session.call(.tasksCreate, params, as: IPC.MutationResult.self)
        }
        #expect(!session.isBroken)
    }

    @Test func aMissingSocketIsNotFound() async throws {
        let scratch = try ScratchDirectory()
        await #expect(throws: SessionError.transport(.notFound)) {
            try await CoreSession.open(socket: scratch.path + "/core.sock", client: client)
        }
    }
}

@Suite("Connector")
struct CoreConnectorTests {
    private func connector(_ paths: CorePaths) -> CoreConnector {
        var connector = CoreConnector(paths: paths, client: client)
        connector.wait = .seconds(5)
        connector.pollInterval = .milliseconds(10)
        return connector
    }

    @Test func noCoreWhenNothingServes() async throws {
        let scratch = try ScratchDirectory()
        let connector = connector(try scratch.corePaths())
        do {
            _ = try await connector.connect()
            Issue.record("connected")
        } catch {
            guard case .noCore = error else {
                Issue.record("expected noCore, got \(error)")
                return
            }
        }
    }

    /// A core that holds the lock and answers temporarily_unavailable is
    /// opening its store: the client waits and tries again.
    @Test func waitsForAStartingCore() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let hello = try FakeCoreServer.helloResult()
        let ready = Mutex(false)
        let server = try FakeCoreServer(paths: paths) { _ in
            ready.withLock { $0 }
                ? .result(hello) : .error(code: "temporarily_unavailable", message: "opening", retryable: true)
        }
        defer { server.stop() }
        let lock = try HeldLock(server.layout)
        defer { lock.release() }
        let opened = Task {
            try await Task.sleep(for: .milliseconds(150))
            ready.withLock { $0 = true }
        }
        let session = try await connector(paths).connect()
        session.close()
        try await opened.value
        #expect(server.requests.count > 1)
    }

    @Test func aTemporaryRefusalWithoutTheLockIsFinal() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let server = try FakeCoreServer(paths: paths) { _ in
            .error(code: "temporarily_unavailable", message: "opening", retryable: true)
        }
        defer { server.stop() }
        do {
            _ = try await connector(paths).connect()
            Issue.record("connected")
        } catch {
            guard case .rejected(let rejected) = error else {
                Issue.record("expected rejected, got \(error)")
                return
            }
            #expect(rejected.error.code == .temporarilyUnavailable)
        }
    }

    @Test func reportsAnIncompatibleCoreWithItsPID() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let supported: JSONValue = .object([
            "min": .object(["major": .int(2), "minor": .int(0)]),
            "max": .object(["major": .int(2), "minor": .int(1)]),
        ])
        let server = try FakeCoreServer(paths: paths) { _ in
            .error(code: "incompatible_version", message: "no common version", data: ["supported": supported])
        }
        defer { server.stop() }
        do {
            _ = try await connector(paths).connect()
            Issue.record("connected")
        } catch {
            guard case .rejected(let rejected) = error else {
                Issue.record("expected rejected, got \(error)")
                return
            }
            #expect(rejected.error.code == .incompatibleVersion)
            #expect(rejected.peerPID == getpid())
            #expect(rejected.error.error.data?.supported?.max == IPC.Version(major: 2, minor: 1))
        }
    }

    /// While the handoff marker lies next to the socket and the lock is
    /// held, a missing socket means the new image is still starting.
    @Test func waitsThroughAHandoff() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let layout = try RuntimeLayout.locate(paths)
        for dir in [(layout.dir as NSString).deletingLastPathComponent, layout.dir] {
            try FileManager.default.createDirectory(
                atPath: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        }
        try Data(#"{"target_build_id":"sha256:ab","pid":1}"#.utf8).write(to: URL(fileURLWithPath: layout.marker))
        let lock = try HeldLock(layout)
        let started = Mutex<FakeCoreServer?>(nil)
        let handedOff = Task {
            try await Task.sleep(for: .milliseconds(200))
            let server = try core(paths)
            try FileManager.default.removeItem(atPath: layout.marker)
            started.withLock { $0 = server }
        }
        let session = try await connector(paths).connect()
        session.close()
        try await handedOff.value
        lock.release()
        started.withLock { $0?.stop() }
    }

    @Test func aHandoffThatDoesNotFinishTimesOut() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let layout = try RuntimeLayout.locate(paths)
        for dir in [(layout.dir as NSString).deletingLastPathComponent, layout.dir] {
            try FileManager.default.createDirectory(
                atPath: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        }
        try Data(#"{"target_build_id":"sha256:ab","pid":4242}"#.utf8).write(to: URL(fileURLWithPath: layout.marker))
        let lock = try HeldLock(layout)
        defer { lock.release() }
        var connector = connector(paths)
        connector.wait = .milliseconds(200)
        do {
            _ = try await connector.connect()
            Issue.record("connected")
        } catch {
            guard case .handoffTimedOut(let pid, _) = error else {
                Issue.record("expected handoffTimedOut, got \(error)")
                return
            }
            #expect(pid == 4242)
        }
    }

    @Test func refusesARuntimeDirectoryOpenToOthers() async throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let server = try core(paths)
        defer { server.stop() }
        chmod(server.layout.dir, 0o755)
        do {
            _ = try await connector(paths).connect()
            Issue.record("connected")
        } catch {
            guard case .insecure = error else {
                Issue.record("expected insecure, got \(error)")
                return
            }
        }
        #expect(server.requests.isEmpty, "nothing is sent to an endpoint that is not the user's")
    }
}
