import Foundation
import Testing

@testable import TasklineKit

/// Marks the test bundle for Bundle(for:).
final class BundleToken {}

enum TestBundle {
    static var bundle: Bundle { Bundle(for: BundleToken.self) }

    static func url(_ name: String) throws -> URL {
        try #require(bundle.url(forResource: name, withExtension: nil), "\(name) is not in the test bundle")
    }
}

/// A scratch directory under /tmp with a short name, so that socket paths
/// below it stay within the 104-byte limit. It is removed when released.
final class ScratchDirectory: Sendable {
    let path: String

    init() throws {
        var template = Array("/tmp/tl-XXXXXX".utf8CString)
        guard let made = mkdtemp(&template) else { throw POSIXError(.init(rawValue: errno) ?? .EIO) }
        // /tmp is a link to /private/tmp, and the core reports resolved paths.
        guard let real = realpath(made, nil) else { throw POSIXError(.init(rawValue: errno) ?? .EIO) }
        defer { free(real) }
        path = String(cString: real)
    }

    deinit {
        try? FileManager.default.removeItem(atPath: path)
    }

    func directory(_ name: String, mode: Int = 0o700) throws -> String {
        let dir = path + "/" + name
        try FileManager.default.createDirectory(
            atPath: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: mode])
        return dir
    }

    /// Paths of a store of its own: data and runtime base below this
    /// directory, never the user's.
    func corePaths() throws -> CorePaths {
        CorePaths(dataDir: try directory("data"), runtimeBase: try directory("run"))
    }
}

/// Waits until condition holds, checking every 10 ms, or fails the test
/// after timeout. It returns whether the condition held, so that a test can
/// stop at a step that did not happen instead of waiting on the next one.
@MainActor
@discardableResult
func eventually(
    _ comment: Comment? = nil, timeout: Duration = .seconds(10), sourceLocation: SourceLocation = #_sourceLocation,
    _ condition: () async throws -> Bool
) async rethrows -> Bool {
    let deadline = ContinuousClock.now + timeout
    while ContinuousClock.now < deadline {
        if try await condition() { return true }
        try? await Task.sleep(for: .milliseconds(10))
    }
    Issue.record(comment ?? "the condition did not hold in time", sourceLocation: sourceLocation)
    return false
}

extension AppStateStore {
    /// The state on disk once the draft debounce wrote the draft of surface.
    /// A runner under the Thread Sanitizer can write it well after the
    /// debounce, so the file is read again until it holds the draft, for up
    /// to timeout, instead of once after a fixed wait.
    @MainActor
    func loadAfterDebounce(
        draftOf surface: TaskStore.Surface, timeout: Duration = .seconds(10),
        sourceLocation: SourceLocation = #_sourceLocation
    ) async -> AppState? {
        var state: AppState?
        await eventually("the draft was not written", timeout: timeout, sourceLocation: sourceLocation) {
            state = load()
            return state?.drafts[surface.rawValue] != nil
        }
        return state
    }
}

extension Process {
    /// Waits up to timeout for the process to exit. A process that is still
    /// running then fails the test with comment and is ended, so a wait for
    /// an exit that does not come fails the test instead of hanging the run.
    /// It returns whether the process exited by itself; read how it ended
    /// only when it did.
    @discardableResult
    func waitForExit(
        _ timeout: Duration, _ comment: Comment, sourceLocation: SourceLocation = #_sourceLocation
    ) -> Bool {
        if exits(within: timeout) { return true }
        Issue.record(comment, sourceLocation: sourceLocation)
        end(sourceLocation: sourceLocation)
        return false
    }

    /// Ends the process if it is running: SIGTERM, and SIGKILL if it is
    /// still running 5 seconds later.
    func end(sourceLocation: SourceLocation = #_sourceLocation) {
        guard isRunning else { return }
        terminate()
        if exits(within: .seconds(5)) { return }
        // Checked again just before the signal: a process that still shows
        // as running has not been reaped, so the ID is still its own.
        if isRunning { kill(processIdentifier, SIGKILL) }
        if !exits(within: .seconds(5)) {
            Issue.record("process \(processIdentifier) is still running after SIGKILL", sourceLocation: sourceLocation)
        }
    }

    /// Checks every 10 ms whether the process exited, until timeout.
    private func exits(within timeout: Duration) -> Bool {
        let deadline = ContinuousClock.now + timeout
        while isRunning {
            if ContinuousClock.now >= deadline { return false }
            Thread.sleep(forTimeInterval: 0.01)
        }
        return true
    }
}

/// The JSON text of data with sorted keys, for comparing two encodings of
/// the same value. Booleans stay distinct from numbers.
func canonicalJSON(_ data: Data) throws -> String {
    let object = try JSONSerialization.jsonObject(with: data, options: [.fragmentsAllowed])
    let out = try JSONSerialization.data(
        withJSONObject: object, options: [.sortedKeys, .withoutEscapingSlashes, .fragmentsAllowed])
    return try #require(String(bytes: out, encoding: .utf8))
}

/// Any JSON value, for the members whose type depends on the method.
enum JSONValue: Codable, Hashable, Sendable {
    case null
    case bool(Bool)
    case int(Int64)
    case double(Double)
    case string(String)
    case array([Self])
    case object([String: Self])

    init(from decoder: any Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            self = .null
        } else if let value = try? container.decode(Bool.self) {
            self = .bool(value)
        } else if let value = try? container.decode(Int64.self) {
            self = .int(value)
        } else if let value = try? container.decode(Double.self) {
            self = .double(value)
        } else if let value = try? container.decode(String.self) {
            self = .string(value)
        } else if let value = try? container.decode([Self].self) {
            self = .array(value)
        } else {
            self = .object(try container.decode([String: Self].self))
        }
    }

    func encode(to encoder: any Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .null: try container.encodeNil()
        case .bool(let value): try container.encode(value)
        case .int(let value): try container.encode(value)
        case .double(let value): try container.encode(value)
        case .string(let value): try container.encode(value)
        case .array(let value): try container.encode(value)
        case .object(let value): try container.encode(value)
        }
    }
}

extension JSONEncoder {
    /// The encoder settings of CoreSession.
    static var ipc: JSONEncoder {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.withoutEscapingSlashes]
        return encoder
    }
}
