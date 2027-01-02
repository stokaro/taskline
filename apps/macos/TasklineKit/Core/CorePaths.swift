import Foundation

/// The file-system locations of one store, resolved from the environment
/// the same way internal/config resolves them on darwin. Every client of a
/// store must arrive at the same paths, or it would start a second core.
public struct CorePaths: Hashable, Sendable {
    /// The environment variables that override the defaults; tests and
    /// development builds use them to keep a store apart from the real one.
    public static let dataDirVariable = "TASKLINE_DATA_DIR"
    public static let runtimeDirVariable = "TASKLINE_RUNTIME_DIR"

    /// Holds the store; the core creates it on first use.
    public var dataDir: String
    /// The directory under which the private runtime directory is created.
    public var runtimeBase: String

    public init(dataDir: String, runtimeBase: String) {
        self.dataDir = dataDir
        self.runtimeBase = runtimeBase
    }

    public enum Failure: Error, Equatable, Sendable {
        case notAbsolute(variable: String, value: String)
        case noHome
        case missingReplica
        /// The app runs under an identifier that has no default store,
        /// such as a test build's, and the environment names no store.
        case noStoreForIdentity(bundleID: String)
    }

    /// The release app's bundle identifier (TASKLINE_BUNDLE_ID in
    /// Config/Shared.xcconfig), the only one that opens the real store
    /// without TASKLINE_DATA_DIR.
    public static let releaseBundleID = "com.stokaro.taskline"
    /// The Debug build's bundle identifier, whose default store is the
    /// development store.
    public static let developmentBundleID = releaseBundleID + ".dev"

    /// Resolves the paths from environment: TASKLINE_DATA_DIR or
    /// ~/Library/Application Support/Taskline, and TASKLINE_RUNTIME_DIR or
    /// /tmp. TMPDIR is deliberately not used: it differs between processes
    /// of the same user.
    public static func resolve(environment: [String: String]) throws(Failure) -> Self {
        let data: String
        if let value = environment[dataDirVariable] {
            data = try absolute(dataDirVariable, value)
        } else {
            guard let home = environment["HOME"], !home.isEmpty else { throw .noHome }
            data = try absolute("HOME", home) + "/Library/Application Support/Taskline"
        }
        if revoked(data) { throw .missingReplica }
        let base = try environment[runtimeDirVariable].map { value throws(Failure) in
            try absolute(runtimeDirVariable, value)
        }
        return Self(dataDir: data, runtimeBase: base ?? "/tmp")
    }

    /// The environment a helper started for these paths runs with: the
    /// given one with both variables set, so it serves this store whatever
    /// the defaults, and without the handoff descriptor, which only a core
    /// passes to its own new image.
    public func helperEnvironment(from environment: [String: String]) -> [String: String] {
        var out = environment
        out[Self.dataDirVariable] = dataDir
        out[Self.runtimeDirVariable] = runtimeBase
        out[Self.handoffLockVariable] = nil
        return out
    }

    public static let replicaPreference = "TasklineReplicaDirectory"

    private static func revoked(_ path: String) -> Bool {
        let marker = URL(fileURLWithPath: path, isDirectory: true).appending(path: "replica.revoked")
        return FileManager.default.fileExists(atPath: marker.path)
    }

    public static func isReplica(_ path: String) -> Bool {
        guard path.hasPrefix("/"), !revoked(path) else { return false }
        let root = URL(fileURLWithPath: path, isDirectory: true)
        return ["replica.json", "taskline.sqlite"].allSatisfy {
            FileManager.default.isReadableFile(atPath: root.appending(path: $0).path)
        }
    }

    static let handoffLockVariable = "TASKLINE_HANDOFF_LOCK_FD"

    /// The environment the app with the bundle identifier bundleID finds
    /// its store with. The store follows the app's identity, as its
    /// defaults, saved windows and notification permission do, not the
    /// build configuration: the release identifier opens the real store,
    /// the Debug build's the development store (developmentEnvironment),
    /// and any other identifier, such as a test build's, only the store
    /// that TASKLINE_DATA_DIR names. The system can start any build it
    /// knows, from the Finder, with `open -b` or for a notification, and
    /// without the variable; such a build then refuses to open a store
    /// instead of opening the user's.
    public static func appEnvironment(
        _ environment: [String: String], bundleID: String?, replica: String? = nil
    ) throws(Failure) -> [String: String] {
        if let replica, !replica.isEmpty, environment[dataDirVariable] == nil,
            bundleID == releaseBundleID || bundleID == developmentBundleID
        {
            guard isReplica(replica) else { throw .missingReplica }
            var bound = environment
            bound[dataDirVariable] = replica
            return bound
        }
        switch bundleID {
        case releaseBundleID: return environment
        case developmentBundleID: return developmentEnvironment(environment)
        default:
            guard environment[dataDirVariable] != nil else { throw .noStoreForIdentity(bundleID: bundleID ?? "") }
            return environment
        }
    }

    /// The environment of a development build: environment with
    /// TASKLINE_DATA_DIR set to ~/Library/Application Support/Taskline Dev
    /// when it names no store, so such a build never opens the real store.
    /// The runtime directory follows from the data directory, so its core
    /// never meets the real one either. Without HOME it is left unset, and
    /// resolving the paths reports that.
    public static func developmentEnvironment(_ environment: [String: String]) -> [String: String] {
        guard environment[dataDirVariable] == nil, let home = environment["HOME"], home.hasPrefix("/") else {
            return environment
        }
        var out = environment
        out[dataDirVariable] = cleanPath(home) + "/Library/Application Support/Taskline Dev"
        return out
    }

    private static func absolute(_ variable: String, _ value: String) throws(Failure) -> String {
        guard value.hasPrefix("/") else { throw .notAbsolute(variable: variable, value: value) }
        return cleanPath(value)
    }
}

/// Lexical path cleaning with the rules of Go's filepath.Clean for absolute
/// Unix paths: repeated slashes, "." and ".." elements are removed, and
/// ".." at the root stays at the root. Symbolic links are not resolved.
func cleanPath(_ path: String) -> String {
    var parts: [Substring] = []
    for part in path.split(separator: "/", omittingEmptySubsequences: true) {
        switch part {
        case ".": continue
        case "..": _ = parts.popLast()
        default: parts.append(part)
        }
    }
    return "/" + parts.joined(separator: "/")
}
