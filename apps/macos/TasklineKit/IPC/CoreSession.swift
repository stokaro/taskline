import Foundation
import Synchronization

/// An error response from the core.
public struct CallError: Error, Hashable, Sendable {
    public var method: String
    public var error: IPC.RPCError

    /// The machine code, or nil when the core sent none.
    public var code: IPC.ErrorCode? { error.data?.code }
    public var isRetryable: Bool { error.data?.retryable ?? false }
}

/// A failure that leaves the session unusable.
public enum SessionError: Error, Equatable, Sendable {
    case transport(SocketError)
    /// The core sent something that is not a response to the request.
    case malformed(String)
    /// The request does not fit in one frame. Nothing was sent, and the
    /// session stays usable.
    case requestTooLarge
}

/// One session with a local core: a connection that completed hello. Calls
/// run one at a time, in the order they were made.
public final class CoreSession: Sendable {
    /// The core's answer to hello.
    public let hello: IPC.HelloResult
    /// The process ID the kernel reports for the peer of the connection.
    public let peerPID: pid_t
    private let socket: UnixSocket
    private let nextID = Mutex<Int64>(0)
    private let broken = Mutex(false)

    /// How much longer than the request deadline the client waits, so the
    /// core's own deadline error arrives first.
    static let responseGrace: Duration = .seconds(1)

    private init(socket: UnixSocket, hello: IPC.HelloResult) {
        self.socket = socket
        self.hello = hello
        self.peerPID = socket.peerPID
    }

    /// Connects to the socket at path and opens a session with hello.
    public static func open(
        socket path: String, client: IPC.ClientInfo, timeout: Duration = IPC.defaultTimeout
    ) async throws -> CoreSession {
        switch try await handshake(socket: path, client: client, timeout: timeout) {
        case .session(let session):
            return session
        case .refused(let connection):
            connection.close()
            throw HelloRejected(error: connection.error, peerPID: connection.peerPID)
        }
    }

    /// What hello on a new connection led to.
    public enum Handshake: Sendable {
        case session(CoreSession)
        /// The core answered hello with an error; the connection stays open.
        case refused(RefusedConnection)
    }

    /// Connects to the socket at path and sends hello. Unlike open, a
    /// refused hello leaves the connection open, because the core accepts
    /// drain on a connection that has not completed hello
    /// (docs/api-and-mcp.md, "drain").
    public static func handshake(
        socket path: String, client: IPC.ClientInfo, timeout: Duration = IPC.defaultTimeout
    ) async throws -> Handshake {
        let socket: UnixSocket
        do {
            socket = try await UnixSocket.connect(to: path, timeout: timeout)
        } catch let error as SocketError {
            throw SessionError.transport(error)
        }
        let hello: IPC.HelloResult
        do {
            hello = try await call(
                socket, id: 1, method: IPC.Method.hello.rawValue, params: IPC.HelloParams(client: client),
                timeout: timeout)
        } catch let error as CallError {
            return .refused(RefusedConnection(socket: socket, error: error))
        } catch {
            socket.close()
            throw error
        }
        let session = CoreSession(socket: socket, hello: hello)
        session.nextID.withLock { $0 = 1 }
        return .session(session)
    }

    /// Whether a failure ended the session.
    public var isBroken: Bool { broken.withLock { $0 } }

    /// Sends one request and decodes its result. A CallError leaves the
    /// session usable; a SessionError other than requestTooLarge ends it.
    public func call<Params: Encodable & Sendable, Result: Decodable & Sendable>(
        _ method: IPC.Method, _ params: Params, as _: Result.Type = Result.self, timeout: Duration = IPC.defaultTimeout
    ) async throws -> Result {
        let id = nextID.withLock { value in
            value += 1
            return value
        }
        do {
            return try await Self.call(socket, id: id, method: method.rawValue, params: params, timeout: timeout)
        } catch let error as SessionError where error != .requestTooLarge {
            broken.withLock { $0 = true }
            socket.close()
            throw error
        }
    }

    /// Ends the session.
    public func close() {
        broken.withLock { $0 = true }
        socket.close()
    }

    fileprivate static func call<Params: Encodable & Sendable, Result: Decodable & Sendable>(
        _ socket: UnixSocket, id: Int64, method: String, params: Params, timeout: Duration
    ) async throws -> Result {
        let deadline = min(timeout, IPC.maxTimeout)
        guard deadline >= .milliseconds(1) else { throw SessionError.transport(.timedOut) }
        let request = IPC.Request(
            id: .number(id), method: method, params: params,
            timeoutMS: Int64(deadline.components.seconds * 1000)
                + deadline.components.attoseconds / 1_000_000_000_000_000)
        let frame: Data
        do {
            frame = try FrameBuffer.frame(try Self.encoder.encode(request))
        } catch FrameBuffer.Failure.tooLarge {
            throw SessionError.requestTooLarge
        }
        let answer: [UInt8]
        do {
            answer = try await socket.exchange(frame, timeout: deadline + responseGrace)
        } catch let error as SocketError {
            throw SessionError.transport(error)
        }
        let response: IPC.Response<Result>
        do {
            response = try JSONDecoder().decode(IPC.Response<Result>.self, from: Data(answer))
        } catch {
            throw SessionError.malformed("the response to \(method) does not decode: \(error)")
        }
        // An error with a null id answers a frame the core could not tie to
        // a request, such as a connection it turns away.
        guard response.id == .number(id) || (response.error != nil && response.id == .null) else {
            throw SessionError.malformed("the response id \(response.id) does not match the request id \(id)")
        }
        if let error = response.error {
            throw CallError(method: method, error: error)
        }
        guard let result = response.result else {
            throw SessionError.malformed("the response to \(method) has no result")
        }
        return result
    }

    static var encoder: JSONEncoder {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.withoutEscapingSlashes]
        return encoder
    }
}

/// A connection whose hello the core refused. The only request it can still
/// send is drain, which asks the core to hand off to the binary at its
/// launch path.
public final class RefusedConnection: Sendable {
    /// The core's answer to hello.
    public let error: CallError
    /// The process ID the kernel reports for the peer of the connection.
    public let peerPID: pid_t
    private let socket: UnixSocket

    fileprivate init(socket: UnixSocket, error: CallError) {
        self.socket = socket
        self.error = error
        peerPID = socket.peerPID
    }

    /// Sends drain with the protocol versions this client speaks, so a core
    /// that refuses it answers incompatible_version with a restart
    /// instruction instead of a refusal this client could not use.
    public func drain(timeout: Duration = IPC.defaultTimeout) async throws -> IPC.DrainResult {
        try await CoreSession.call(
            socket, id: 2, method: IPC.Method.drain.rawValue, params: IPC.DrainParams(api: IPC.supported),
            timeout: timeout)
    }

    public func close() { socket.close() }
}
