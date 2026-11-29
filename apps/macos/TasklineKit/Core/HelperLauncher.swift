import CryptoKit
import Darwin
import Foundation

/// Why the launcher could not provide a session.
public enum LaunchFailure: Error, Equatable, Sendable {
    /// The running core speaks no protocol version this app speaks. The app
    /// refuses writes; replacing that core lets the bundled helper serve.
    case incompatible(core: IPC.VersionRange?, app: IPC.VersionRange)
    /// The app bundle has no helper at the expected path.
    case helperMissing(path: String)
    /// The helper was started the most times allowed in the window and
    /// stopped each time; its log says why.
    case helperKeepsExiting(log: URL)
    /// The runtime directory or the socket is not this user's.
    case insecure(path: String)
    /// The socket path below the runtime directory is longer than a socket
    /// address holds.
    case runtimePathTooLong(path: String)
    /// The environment names no usable location for the store.
    case misconfigured(CorePaths.Failure)
    /// The core began replacing itself and did not come back in time; it
    /// may still be migrating the store.
    case handoffTimedOut(pid: Int32?, since: Date?)
    /// A started or starting core did not accept a session in time.
    case startTimedOut
    case unavailable(String)
}

/// A session with the core, as the app's model uses it. CoreSession is the
/// real one; tests provide fakes.
public protocol CoreCalling: AnyObject, Sendable {
    var hello: IPC.HelloResult { get }
    var isBroken: Bool { get }
    func call<Params: Encodable & Sendable, Result: Decodable & Sendable>(
        _ method: IPC.Method, _ params: Params, as: Result.Type, timeout: Duration
    ) async throws -> Result
    func close()
}

extension CoreSession: CoreCalling {}

/// Provides sessions with a compatible core, starting one when needed.
public protocol CoreProviding: Sendable {
    func session() async throws(LaunchFailure) -> any CoreCalling
    /// Stops the core the app started, in this run or in an earlier one
    /// that ended without stopping it, and leaves any other core alone.
    func stopOwnedCore() async
    /// Replaces the core that serves the store when a hello sent now shows
    /// it incompatible: it asks that core to hand off, and stops it when it
    /// cannot. Any other core, and any process that does not serve the
    /// socket now, is left alone.
    func replaceIncompatibleCore() async
    /// Allows another start of a helper that kept exiting, after the user
    /// asked to try again.
    func allowRestart() async
    /// Reports the exit of a helper the app started.
    var exits: AsyncStream<Int32> { get }
}

/// Starts the bundled helper on demand and opens sessions with the core
/// that serves the store (docs/architecture.md §2, "P1: one app bundle, one
/// data owner"). It never removes a lock or socket. It signals only its own
/// child, the core that an earlier run recorded as the one it started, and
/// an incompatible core that the kernel reports as the peer of a connection
/// made just before; each only while the process still runs with the start
/// time it had when it was verified.
public actor HelperLauncher: CoreProviding {
    public struct Configuration: Sendable {
        /// The helper inside the app bundle, Contents/Helpers/taskline.
        public var helper: URL
        public var paths: CorePaths
        /// The environment the helper inherits.
        public var environment: [String: String]
        /// Where the helper's output goes.
        public var log: URL
        public var client: IPC.ClientInfo
        /// At most this many starts within startWindow.
        public var maxStarts = 3
        public var startWindow: Duration = .seconds(120)
        /// How long a started helper may take to accept a session; it can
        /// be migrating the store.
        public var startWait: Duration = .seconds(30)
        /// Where the launcher records the core it started, so that a later
        /// run, after this one ended without stopping it, stops that core
        /// and no other: app/core.json in the data directory.
        public var ownerRecord: URL

        public init(helper: URL, paths: CorePaths, environment: [String: String], log: URL, client: IPC.ClientInfo) {
            self.helper = helper
            self.paths = paths
            self.environment = environment
            self.log = log
            self.client = client
            ownerRecord = URL(fileURLWithPath: paths.dataDir).appending(path: "app/core.json")
        }
    }

    nonisolated public let configuration: Configuration
    nonisolated public let exits: AsyncStream<Int32>
    private let exitContinuation: AsyncStream<Int32>.Continuation
    private var child: Process?
    private var childIdentity: ProcessIdentity?
    private var starts: [ContinuousClock.Instant] = []
    private var bundledBuildID: String?
    /// Why the last drain was refused, for diagnostics.
    public private(set) var lastDrainRefusal: IPC.DrainRefusal?

    public init(configuration: Configuration) {
        self.configuration = configuration
        (exits, exitContinuation) = AsyncStream.makeStream(of: Int32.self)
    }

    private var connector: CoreConnector { CoreConnector(paths: configuration.paths, client: configuration.client) }

    public func session() async throws(LaunchFailure) -> any CoreCalling {
        var drained = false
        while true {
            let session = try await connectOrStart()
            // A core of another build serves the store. Ask it to hand off
            // to the binary at its launch path; it decides, and refuses when
            // that binary is the running build, as for a core started from
            // another bundle or checkout. A refused drain leaves a usable
            // core, since hello found a common version.
            if !drained, let mine = helperBuildID(), session.hello.server.buildID != mine {
                drained = true
                if let result = try? await session.call(
                    .drain, IPC.DrainParams(), as: IPC.DrainResult.self, timeout: IPC.defaultTimeout)
                {
                    if result.state == .draining, result.targetBuildID != nil {
                        session.close()
                        continue
                    }
                    lastDrainRefusal = result.refusal
                }
            }
            return session
        }
    }

    private func connectOrStart() async throws(LaunchFailure) -> CoreSession {
        let deadline = ContinuousClock.now + configuration.startWait
        var started = false
        while true {
            do {
                return try await connector.connect()
            } catch {
                switch error {
                case .noCore, .stopping:
                    break
                case .insecure(.pathTooLong(let path)):
                    throw .runtimePathTooLong(path: path)
                case .insecure(let failure):
                    throw .insecure(path: Self.path(of: failure))
                case .handoffTimedOut(let pid, let since):
                    throw .handoffTimedOut(pid: pid, since: since)
                case .startTimedOut:
                    throw .startTimedOut
                case .rejected(let rejected):
                    if rejected.error.code == .incompatibleVersion {
                        throw .incompatible(core: rejected.error.error.data?.supported, app: IPC.supported)
                    }
                    throw .unavailable(rejected.error.error.message)
                case .failed(let text):
                    throw .unavailable(text)
                }
            }
            if started, child == nil {
                throw starts.count >= configuration.maxStarts
                    ? .helperKeepsExiting(log: configuration.log) : .unavailable("the helper exited while it started")
            }
            // Start a helper only when no process holds the lock: a core that
            // stops or starts holds it, and a second one would be refused.
            if !started, !lockHeld() {
                try startHelper()
                started = true
            }
            guard ContinuousClock.now < deadline else { throw .startTimedOut }
            do {
                try await Task.sleep(for: .milliseconds(50))
            } catch {
                throw .unavailable("canceled")
            }
        }
    }

    private func lockHeld() -> Bool {
        guard let layout = try? RuntimeLayout.locate(configuration.paths) else { return false }
        return (try? layout.lockHeld()) ?? false
    }

    private func startHelper() throws(LaunchFailure) {
        let now = ContinuousClock.now
        starts.removeAll { $0.duration(to: now) > configuration.startWindow }
        guard starts.count < configuration.maxStarts else { throw .helperKeepsExiting(log: configuration.log) }
        let helper = configuration.helper
        guard FileManager.default.isExecutableFile(atPath: helper.path) else { throw .helperMissing(path: helper.path) }

        let process = Process()
        process.executableURL = helper
        process.arguments = ["core", "serve-local"]
        process.environment = configuration.paths.helperEnvironment(from: configuration.environment)
        process.standardInput = FileHandle.nullDevice
        if let output = openLog() {
            process.standardOutput = output
            process.standardError = output
        } else {
            process.standardOutput = FileHandle.nullDevice
            process.standardError = FileHandle.nullDevice
        }
        process.terminationHandler = { [weak self] process in
            let status = process.terminationStatus
            Task { await self?.childExited(process, status: status) }
        }
        do {
            try process.run()
        } catch {
            throw .unavailable("the helper did not start: \(error.localizedDescription)")
        }
        starts.append(now)
        child = process
        childIdentity = ProcessIdentity(running: process.processIdentifier)
        if let childIdentity { recordOwnership(childIdentity) }
    }

    /// Opens the log for a new start, keeping the previous one.
    private func openLog() -> FileHandle? {
        let log = configuration.log
        let manager = FileManager.default
        try? manager.createDirectory(
            at: log.deletingLastPathComponent(), withIntermediateDirectories: true,
            attributes: [.posixPermissions: 0o700])
        let previous = log.deletingPathExtension().appendingPathExtension("previous.log")
        try? manager.removeItem(at: previous)
        try? manager.moveItem(at: log, to: previous)
        guard manager.createFile(atPath: log.path, contents: nil, attributes: [.posixPermissions: 0o600]) else {
            return nil
        }
        return try? FileHandle(forWritingTo: log)
    }

    private func childExited(_ process: Process, status: Int32) {
        guard child === process else { return }
        child = nil
        if let childIdentity { clearOwnership(of: childIdentity) }
        childIdentity = nil
        exitContinuation.yield(status)
    }

    /// The build ID of the bundled helper: the SHA-256 of the file, as the
    /// core computes its own (docs/api-and-mcp.md, "Handoff").
    private func helperBuildID() -> String? {
        if let bundledBuildID { return bundledBuildID }
        guard let handle = try? FileHandle(forReadingFrom: configuration.helper) else { return nil }
        defer { try? handle.close() }
        var hasher = SHA256()
        while let chunk = try? handle.read(upToCount: 1 << 20), !chunk.isEmpty {
            hasher.update(data: chunk)
        }
        let id = "sha256:" + hasher.finalize().map { String(format: "%02x", $0) }.joined()
        bundledBuildID = id
        return id
    }

    public func stopOwnedCore() async {
        if let child, child.isRunning, let childIdentity {
            await terminate(childIdentity)
            clearOwnership(of: childIdentity)
            return
        }
        // A core that an earlier run started outlives that run, for example
        // after a crash, and its record names it. It is stopped only while
        // it still serves the store as the same process; any other core,
        // also one started from the command line with the app's own helper,
        // is left alone.
        guard let owned = ownedCore() else { return }
        guard owned.isRunning else {
            clearOwnership(of: owned)
            return
        }
        guard let layout = try? RuntimeLayout.locate(configuration.paths), (try? layout.verify()) != nil,
            let session = try? await CoreSession.open(
                socket: layout.socket, client: configuration.client, timeout: .seconds(2))
        else { return }
        let peer = ProcessIdentity(running: session.peerPID)
        session.close()
        guard peer == owned else { return }
        await terminate(owned)
        clearOwnership(of: owned)
    }

    public func allowRestart() {
        starts.removeAll()
    }

    public func replaceIncompatibleCore() async {
        // What serves the socket now, not what did when the app last
        // looked: that core may be gone, and its process ID reused.
        guard let layout = try? RuntimeLayout.locate(configuration.paths), (try? layout.verify()) != nil,
            let handshake = try? await CoreSession.handshake(
                socket: layout.socket, client: configuration.client, timeout: .seconds(2))
        else { return }
        let refused: RefusedConnection
        switch handshake {
        case .session(let session):
            // Compatible by now; the next session uses it.
            session.close()
            return
        case .refused(let connection):
            refused = connection
        }
        defer { refused.close() }
        guard refused.error.code == .incompatibleVersion, let peer = ProcessIdentity(running: refused.peerPID) else {
            return
        }
        // A core accepts drain before a successful hello and hands off to
        // the binary at its launch path, as after an update of the app. It
        // refuses when that binary is the running build; a client that
        // shares no version with it then gets incompatible_version, as does
        // a core so old that it has no drain. Only then is it stopped.
        if let result = try? await refused.drain(), result.state == .draining { return }
        await terminate(peer, patience: .seconds(15))
    }

    /// Sends one SIGTERM, which makes the core drain: running requests
    /// finish, then it exits. It never sends the second signal that would
    /// end the core at once, since a core may be migrating the store; one
    /// that takes longer than the patience finishes on its own, and the
    /// lock it holds makes the next start wait for it.
    private func terminate(_ identity: ProcessIdentity, patience: Duration = .seconds(5)) async {
        guard Self.signal(identity) else { return }
        let deadline = ContinuousClock.now + patience
        while ContinuousClock.now < deadline, identity.isRunning {
            try? await Task.sleep(for: .milliseconds(25))
        }
    }

    /// Sends SIGTERM to the process when it still runs as identity, with
    /// the same ID and start time. It never signals the app itself.
    static func signal(_ identity: ProcessIdentity) -> Bool {
        guard identity.pid != getpid(), identity.isRunning else { return false }
        return kill(identity.pid, SIGTERM) == 0
    }

    // MARK: Ownership

    private func recordOwnership(_ identity: ProcessIdentity) {
        let url = configuration.ownerRecord
        try? FileManager.default.createDirectory(
            at: url.deletingLastPathComponent(), withIntermediateDirectories: true,
            attributes: [.posixPermissions: 0o700])
        guard let data = try? JSONEncoder().encode(identity) else { return }
        try? data.write(to: url, options: [.atomic])
        chmod(url.path, 0o600)
    }

    /// The core the record names.
    private func ownedCore() -> ProcessIdentity? {
        guard let data = try? Data(contentsOf: configuration.ownerRecord) else { return nil }
        return try? JSONDecoder().decode(ProcessIdentity.self, from: data)
    }

    private func clearOwnership(of identity: ProcessIdentity) {
        guard ownedCore() == identity else { return }
        try? FileManager.default.removeItem(at: configuration.ownerRecord)
    }

    private static func path(of failure: RuntimeLayout.Failure) -> String {
        switch failure {
        case .notFound(let path), .socketMode(let path), .pathTooLong(let path): path
        case .insecure(let path, _), .system(_, let path, _): path
        }
    }
}
