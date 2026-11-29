import Darwin
import Foundation
import Synchronization

@testable import TasklineKit

/// A request as the fake core received it.
struct FakeRequest: Sendable {
    var method: String
    var id: JSONValue
    var params: JSONValue?
    var timeoutMS: Int64?
}

/// What the fake core does with a request.
enum FakeReply: Sendable {
    case result(JSONValue)
    case error(code: String, message: String = "refused", retryable: Bool = false, data: [String: JSONValue] = [:])
    /// These bytes, as they are; no newline is added.
    case raw(Data)
    /// No answer; the connection stays open.
    case silence
    /// The connection closes without an answer.
    case close
}

/// A stand-in for the core on a real Unix socket at the store's runtime
/// path, with the modes the core gives its directories and socket. Each
/// request goes to the handler on a thread of its connection. Call stop
/// before the test ends.
final class FakeCoreServer: Sendable {
    let layout: RuntimeLayout
    private let listener: Int32
    private let handler: @Sendable (FakeRequest) -> FakeReply
    private let state = Mutex(State())

    private struct State {
        var stopped = false
        var clients: [Int32] = []
        var requests: [FakeRequest] = []
    }

    init(paths: CorePaths, handler: @escaping @Sendable (FakeRequest) -> FakeReply) throws {
        self.handler = handler
        layout = try RuntimeLayout.locate(paths)
        for dir in [(layout.dir as NSString).deletingLastPathComponent, layout.dir] {
            try FileManager.default.createDirectory(
                atPath: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
            chmod(dir, 0o700)
        }
        listener = socket(AF_UNIX, SOCK_STREAM, 0)
        guard listener >= 0 else { throw POSIXError(.init(rawValue: errno) ?? .EIO) }
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        let path = Array(layout.socket.utf8)
        withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: path) }
        let bound = withUnsafePointer(to: address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                bind(listener, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bound == 0, chmod(layout.socket, 0o600) == 0, listen(listener, 16) == 0 else {
            let code = errno
            close(listener)
            throw POSIXError(.init(rawValue: code) ?? .EIO)
        }
        Thread.detachNewThread { [self] in acceptLoop() }
    }

    /// The requests received so far.
    var requests: [FakeRequest] { state.withLock { $0.requests } }

    func stop() {
        let clients = state.withLock { state in
            state.stopped = true
            return state.clients
        }
        for client in clients { shutdown(client, SHUT_RDWR) }
        close(listener)
        unlink(layout.socket)
    }

    private var isStopped: Bool { state.withLock { $0.stopped } }

    private func acceptLoop() {
        while !isStopped {
            var ready = pollfd(fd: listener, events: Int16(POLLIN), revents: 0)
            guard poll(&ready, 1, 20) > 0 else { continue }
            let client = accept(listener, nil, nil)
            guard client >= 0 else { continue }
            var on: Int32 = 1
            setsockopt(client, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
            state.withLock { $0.clients.append(client) }
            Thread.detachNewThread { [self] in serve(client) }
        }
    }

    private func serve(_ client: Int32) {
        defer {
            state.withLock { $0.clients.removeAll { $0 == client } }
            close(client)
        }
        var buffer = FrameBuffer()
        var chunk = [UInt8](repeating: 0, count: 64 * 1024)
        while !isStopped {
            var ready = pollfd(fd: client, events: Int16(POLLIN), revents: 0)
            guard poll(&ready, 1, 20) > 0 else { continue }
            let count = read(client, &chunk, chunk.count)
            guard count > 0 else { return }
            buffer.append(chunk[..<count])
            while let frame = try? buffer.nextFrame() {
                guard let request = Self.parse(frame) else { return }
                state.withLock { $0.requests.append(request) }
                switch handler(request) {
                case .result(let value):
                    send(client, .object(["jsonrpc": .string("2.0"), "id": request.id, "result": value]))
                case .error(let code, let message, let retryable, let extra):
                    var data: [String: JSONValue] = [
                        "code": .string(code), "retryable": .bool(retryable), "request_id": .string("fake-1"),
                    ]
                    data.merge(extra) { _, new in new }
                    let error: JSONValue = .object([
                        "code": .int(-32000), "message": .string(message), "data": .object(data),
                    ])
                    send(client, .object(["jsonrpc": .string("2.0"), "id": request.id, "error": error]))
                case .raw(let data):
                    write(client, Array(data))
                case .silence:
                    continue
                case .close:
                    return
                }
            }
        }
    }

    private func send(_ client: Int32, _ value: JSONValue) {
        guard let data = try? JSONEncoder.ipc.encode(value) else { return }
        write(client, Array(data) + [UInt8(ascii: "\n")])
    }

    private func write(_ client: Int32, _ bytes: [UInt8]) {
        var offset = 0
        while offset < bytes.count {
            let written = bytes[offset...].withUnsafeBytes { Darwin.write(client, $0.baseAddress, $0.count) }
            guard written > 0 else { return }
            offset += written
        }
    }

    private static func parse(_ frame: [UInt8]) -> FakeRequest? {
        guard case .object(let object)? = try? JSONDecoder().decode(JSONValue.self, from: Data(frame)),
            case .string(let method)? = object["method"]
        else { return nil }
        var timeout: Int64?
        if case .int(let value)? = object["timeout_ms"] { timeout = value }
        return FakeRequest(method: method, id: object["id"] ?? .null, params: object["params"], timeoutMS: timeout)
    }
}

extension FakeCoreServer {
    /// A hello result from the golden fixture, with the given members.
    static func helloResult(
        buildID: String = "sha256:" + String(repeating: "0", count: 64), pid: Int32 = getpid(),
        state: String = "running"
    ) throws -> JSONValue {
        let data = try Data(contentsOf: TestBundle.url("fixtures").appending(path: "HelloResult/owner.json"))
        guard case .object(var hello) = try JSONDecoder().decode(JSONValue.self, from: data) else {
            throw CocoaError(.coderReadCorrupt)
        }
        hello["server"] = .object(["build_id": .string(buildID), "pid": .int(Int64(pid))])
        hello["state"] = .string(state)
        return .object(hello)
    }
}

/// Holds the store's single-instance lock as a starting or running core
/// does, until released.
final class HeldLock {
    private let fd: Int32

    init(_ layout: RuntimeLayout) throws {
        fd = open(layout.lock, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
        guard fd >= 0, flock(fd, LOCK_EX | LOCK_NB) == 0 else { throw POSIXError(.init(rawValue: errno) ?? .EIO) }
    }

    func release() {
        flock(fd, LOCK_UN)
        close(fd)
    }
}
