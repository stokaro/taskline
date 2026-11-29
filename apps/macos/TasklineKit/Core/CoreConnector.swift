import Foundation

/// The hello of a connection failed with an error response.
public struct HelloRejected: Error, Sendable {
    public var error: CallError
    /// The process the kernel reports for the peer that answered.
    public var peerPID: pid_t
}

/// Why no session could be opened.
public enum ConnectFailure: Error, Sendable {
    /// No core serves the store: the data directory, the runtime directory
    /// or the socket is missing, or nothing accepts on the socket, and no
    /// handoff or start is under way. A launcher may start one.
    case noCore
    /// The runtime directory or the socket is not this user's. Nothing is
    /// sent to it, and the launcher must not start a core over it.
    case insecure(RuntimeLayout.Failure)
    /// The core began replacing itself and did not come back in time.
    case handoffTimedOut(pid: Int32?, since: Date?)
    /// A core holds the lock but kept answering temporarily_unavailable.
    case startTimedOut
    /// The core is stopping; it drains without handing off.
    case stopping
    /// The core refused hello, for example with incompatible_version.
    case rejected(HelloRejected)
    /// The paths cannot be resolved or another failure stopped the attempt.
    case failed(String)
}

/// Opens sessions by the client rule of docs/api-and-mcp.md, "Handoff", as
/// local.Connect does for the Go clients. While the handoff marker lies next
/// to the socket and the lock is held, or while a core that holds the lock
/// answers temporarily_unavailable, a failed attempt means that the core is
/// coming back, so it tries again every 50 ms for up to 30 s.
public struct CoreConnector: Sendable {
    public var paths: CorePaths
    public var client: IPC.ClientInfo
    public var wait: Duration = .seconds(30)
    public var pollInterval: Duration = .milliseconds(50)
    public var helloTimeout: Duration = IPC.defaultTimeout

    public init(paths: CorePaths, client: IPC.ClientInfo) {
        self.paths = paths
        self.client = client
    }

    public func connect() async throws(ConnectFailure) -> CoreSession {
        let deadline = ContinuousClock.now + wait
        var waited = false
        while true {
            let attempt = await connectOnce()
            let failure: AttemptFailure
            switch attempt {
            case .success(let session) where session.hello.state != .draining:
                return session
            case .success(let session):
                session.close()
                failure = .draining
            case .failure(let error):
                failure = error
            }
            if case .insecure(let reason) = failure {
                throw .insecure(reason)
            }
            let layout = try? RuntimeLayout.locate(paths)
            let back = layout.map { comingBack($0, failure) } ?? false
            if !back {
                if waited {
                    // The marker went away, or the starting core let go of the
                    // lock, after an attempt failed: it may serve by now.
                    waited = false
                    continue
                }
                throw failure.final
            }
            waited = true
            guard ContinuousClock.now < deadline else {
                if let layout, (try? layout.handoffPending()) == true {
                    let marker = layout.readMarker()
                    throw .handoffTimedOut(pid: marker?.pid, since: marker?.time?.date)
                }
                throw .startTimedOut
            }
            do {
                try await Task.sleep(for: pollInterval)
            } catch {
                throw .failed("canceled")
            }
        }
    }

    enum AttemptFailure: Error {
        case missing
        case insecure(RuntimeLayout.Failure)
        case socketMode
        case transport(SessionError)
        case rejected(HelloRejected)
        case draining
        case other(String)

        var final: ConnectFailure {
            switch self {
            case .missing, .socketMode: .noCore
            case .insecure(let reason): .insecure(reason)
            case .transport(.transport(.notFound)), .transport(.transport(.refused)): .noCore
            case .transport(let error): .failed("\(error)")
            case .rejected(let rejected): .rejected(rejected)
            case .draining: .stopping
            case .other(let text): .failed(text)
            }
        }
    }

    private func connectOnce() async -> Result<CoreSession, AttemptFailure> {
        let layout: RuntimeLayout
        do {
            layout = try RuntimeLayout.locate(paths)
            try layout.verify()
        } catch {
            switch error {
            case .notFound: return .failure(.missing)
            case .socketMode: return .failure(.socketMode)
            case .insecure, .pathTooLong: return .failure(.insecure(error))
            case .system(let operation, let path, let code):
                return .failure(.other("\(operation) \(path): errno \(code)"))
            }
        }
        do {
            return .success(try await CoreSession.open(socket: layout.socket, client: client, timeout: helloTimeout))
        } catch let error as SessionError {
            return .failure(.transport(error))
        } catch let error as HelloRejected {
            return .failure(.rejected(error))
        } catch {
            return .failure(.other("\(error)"))
        }
    }

    /// Whether a core that the failed attempt did not reach is coming back:
    /// a handoff is pending, or a core that holds the lock answered
    /// temporarily_unavailable, as a core that opens its store does.
    private func comingBack(_ layout: RuntimeLayout, _ failure: AttemptFailure) -> Bool {
        if (try? layout.handoffPending()) == true { return true }
        guard case .rejected(let rejected) = failure, rejected.error.code == .temporarilyUnavailable else {
            return false
        }
        return (try? layout.lockHeld()) == true
    }
}
