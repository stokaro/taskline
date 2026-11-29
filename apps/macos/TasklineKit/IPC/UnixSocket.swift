import Darwin
import Dispatch
import Foundation
import Synchronization

/// Why a socket operation failed.
public enum SocketError: Error, Equatable, Sendable {
    /// No socket file at the path.
    case notFound
    /// Nothing accepts connections on the socket.
    case refused
    /// The path does not fit in sockaddr_un.
    case pathTooLong
    /// The operation did not finish before its deadline.
    case timedOut
    /// The task that waited was canceled; the connection is closed.
    case canceled
    /// The peer closed the connection.
    case closed
    /// The peer closed the connection inside a frame.
    case truncated
    /// A frame from the peer exceeds the protocol's limit.
    case frameTooLarge
    /// The kernel reports that the peer runs as another user.
    case wrongPeer(uid: uid_t)
    case system(operation: String, code: Int32)
}

/// A connected Unix stream socket whose peer runs as this process's
/// effective user. Network.framework offers Unix endpoints but neither the
/// peer's credentials nor a way to adopt a connected socket, and the
/// protocol requires the client to read the peer's user from the kernel
/// (docs/api-and-mcp.md, "Local transport"), so this uses the socket API.
///
/// Blocking work runs on a private serial queue, never on the cooperative
/// thread pool; one exchange runs at a time. Canceling the waiting task
/// shuts the socket down, which ends the session.
final class UnixSocket: Sendable {
    private struct State {
        var buffer = FrameBuffer()
        var canceled = false
    }

    private let descriptor: Int32
    /// The process ID of the peer, as the kernel recorded it at connect.
    let peerPID: pid_t
    private let queue = DispatchQueue(label: "com.stokaro.taskline.ipc.socket", qos: .userInitiated)
    private let state = Mutex(State())

    private init(descriptor: Int32, peerPID: pid_t) {
        self.descriptor = descriptor
        self.peerPID = peerPID
    }

    deinit {
        Darwin.close(descriptor)
    }

    /// Connects to the socket at path and checks the peer's user.
    static func connect(to path: String, timeout: Duration) async throws -> UnixSocket {
        let queue = DispatchQueue(label: "com.stokaro.taskline.ipc.connect", qos: .userInitiated)
        return try await perform(on: queue) { () throws(SocketError) in
            try connectNow(to: path, deadline: .now + timeout)
        }
    }

    /// Runs work on queue and returns its result to the waiting task.
    ///
    /// The result goes back through a lock before the continuation
    /// resumes. The continuation alone orders the two threads, but when
    /// the work finishes before the task has suspended, the task goes on
    /// without the step that tells Thread Sanitizer about that order, and
    /// it reported the socket's initialization on the connect queue as a
    /// race with its first exchange. A lock is an order it always sees.
    private static func perform<Value: Sendable>(
        on queue: DispatchQueue, _ work: @escaping @Sendable () throws(SocketError) -> Value
    ) async throws -> Value {
        let handoff = Handoff<Value>()
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            queue.async {
                handoff.put(Result { () throws(SocketError) in try work() })
                continuation.resume()
            }
        }
        return try handoff.take().get()
    }

    private static func connectNow(to path: String, deadline: ContinuousClock.Instant) throws(SocketError) -> UnixSocket
    {
        var address = sockaddr_un()
        let pathBytes = Array(path.utf8)
        guard pathBytes.count < MemoryLayout.size(ofValue: address.sun_path) else { throw .pathTooLong }
        address.sun_family = sa_family_t(AF_UNIX)
        address.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        withUnsafeMutableBytes(of: &address.sun_path) { raw in
            raw.copyBytes(from: pathBytes)
        }

        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw .system(operation: "socket", code: errno) }
        var keep = false
        defer { if !keep { Darwin.close(fd) } }
        var on: Int32 = 1
        guard fcntl(fd, F_SETFD, FD_CLOEXEC) == 0,
            fcntl(fd, F_SETFL, fcntl(fd, F_GETFL) | O_NONBLOCK) == 0,
            setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size)) == 0
        else { throw .system(operation: "configure the socket", code: errno) }

        let result = withUnsafePointer(to: &address) { pointer in
            pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        if result != 0 {
            switch errno {
            case ENOENT: throw .notFound
            case ECONNREFUSED: throw .refused
            case EINPROGRESS, EAGAIN, EINTR:
                try wait(fd, for: Int16(POLLOUT), until: deadline, canceled: { false })
                var failure: Int32 = 0
                var length = socklen_t(MemoryLayout<Int32>.size)
                guard getsockopt(fd, SOL_SOCKET, SO_ERROR, &failure, &length) == 0 else {
                    throw .system(operation: "connect", code: errno)
                }
                switch failure {
                case 0: break
                case ENOENT: throw .notFound
                case ECONNREFUSED: throw .refused
                default: throw .system(operation: "connect", code: failure)
                }
            case let code: throw .system(operation: "connect", code: code)
            }
        }

        var credentials = xucred()
        var length = socklen_t(MemoryLayout<xucred>.size)
        guard getsockopt(fd, SOL_LOCAL, LOCAL_PEERCRED, &credentials, &length) == 0 else {
            throw .system(operation: "read the peer credentials", code: errno)
        }
        guard credentials.cr_version == XUCRED_VERSION, credentials.cr_uid == geteuid() else {
            throw .wrongPeer(uid: credentials.cr_uid)
        }
        var pid: pid_t = 0
        length = socklen_t(MemoryLayout<pid_t>.size)
        guard getsockopt(fd, SOL_LOCAL, LOCAL_PEERPID, &pid, &length) == 0 else {
            throw .system(operation: "read the peer process", code: errno)
        }
        keep = true
        return UnixSocket(descriptor: fd, peerPID: pid)
    }

    /// Writes frame and returns the next frame the peer sends, within
    /// timeout. When the write fails because the peer already closed its
    /// side, a frame it sent before closing is still returned: a core that
    /// turns a connection away answers without reading the request.
    func exchange(_ frame: Data, timeout: Duration) async throws -> [UInt8] {
        try await withTaskCancellationHandler {
            try await Self.perform(on: queue) { () throws(SocketError) in
                try self.exchangeNow(frame, deadline: .now + timeout)
            }
        } onCancel: {
            self.cancel()
        }
    }

    /// Shuts the connection down. Work in progress fails at once; the
    /// descriptor itself closes when the last reference goes.
    func close() {
        cancel()
    }

    private func cancel() {
        state.withLock { $0.canceled = true }
        shutdown(descriptor, SHUT_RDWR)
    }

    private var isCanceled: Bool { state.withLock { $0.canceled } }

    private func exchangeNow(_ frame: Data, deadline: ContinuousClock.Instant) throws(SocketError) -> [UInt8] {
        do {
            try write(frame, deadline: deadline)
        } catch {
            if error != .canceled, error != .timedOut, let answer = try? readFrame(deadline: deadline) {
                return answer
            }
            throw error
        }
        return try readFrame(deadline: deadline)
    }

    private func write(_ data: Data, deadline: ContinuousClock.Instant) throws(SocketError) {
        var offset = 0
        while offset < data.count {
            try Self.wait(descriptor, for: Int16(POLLOUT), until: deadline, canceled: { self.isCanceled })
            let written = data.withUnsafeBytes { raw in
                Darwin.write(descriptor, raw.baseAddress! + offset, raw.count - offset)
            }
            if written < 0 {
                if errno == EAGAIN || errno == EINTR { continue }
                if isCanceled { throw .canceled }
                if errno == EPIPE || errno == ECONNRESET { throw .closed }
                throw .system(operation: "write", code: errno)
            }
            offset += written
        }
    }

    private func readFrame(deadline: ContinuousClock.Instant) throws(SocketError) -> [UInt8] {
        var chunk = [UInt8](repeating: 0, count: 64 << 10)
        while true {
            let next: [UInt8]?
            do {
                next = try state.withLock { state throws(FrameBuffer.Failure) in try state.buffer.nextFrame() }
            } catch {
                throw .frameTooLarge
            }
            if let next { return next }
            try Self.wait(descriptor, for: Int16(POLLIN), until: deadline, canceled: { self.isCanceled })
            let count = chunk.withUnsafeMutableBytes { Darwin.read(descriptor, $0.baseAddress, $0.count) }
            if count < 0 {
                if errno == EAGAIN || errno == EINTR { continue }
                if isCanceled { throw .canceled }
                if errno == ECONNRESET { throw .closed }
                throw .system(operation: "read", code: errno)
            }
            if count == 0 {
                if isCanceled { throw .canceled }
                throw state.withLock { $0.buffer.hasPartialFrame } ? .truncated : .closed
            }
            state.withLock { $0.buffer.append(chunk[0..<count]) }
        }
    }

    /// Waits until fd is ready for events, the deadline passes or canceled
    /// returns true.
    private static func wait(
        _ fd: Int32, for events: Int16, until deadline: ContinuousClock.Instant, canceled: () -> Bool
    ) throws(SocketError) {
        while true {
            if canceled() { throw .canceled }
            let remaining = ContinuousClock.now.duration(to: deadline)
            guard remaining > .zero else { throw .timedOut }
            let (seconds, attoseconds) = remaining.components
            let milliseconds = min(
                Int64(Int32.max), seconds * 1000 + (attoseconds + 999_999_999_999_999) / 1_000_000_000_000_000)
            var poller = pollfd(fd: fd, events: events, revents: 0)
            let ready = poll(&poller, 1, Int32(milliseconds))
            if ready < 0 {
                if errno == EINTR { continue }
                throw .system(operation: "poll", code: errno)
            }
            if ready > 0 {
                if canceled() { throw .canceled }
                return
            }
        }
    }
}

/// The result of work on a socket queue, on its way to the waiting task.
private final class Handoff<Value: Sendable>: Sendable {
    private let slot = Mutex<Result<Value, SocketError>>(.failure(.canceled))

    func put(_ result: Result<Value, SocketError>) {
        slot.withLock { $0 = result }
    }

    func take() -> Result<Value, SocketError> {
        slot.withLock { $0 }
    }
}
