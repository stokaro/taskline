import CryptoKit
import Darwin
import Foundation

/// The runtime paths of one store, derived as internal/platform/runtime
/// derives them: <base>/taskline-<uid>/<key>/core.sock, where key comes from
/// the device and inode of the data directory, and the single-instance lock
/// next to the store.
public struct RuntimeLayout: Hashable, Sendable {
    public var base: String
    public var dir: String
    public var socket: String
    public var marker: String
    public var lock: String

    /// The longest socket path: sockaddr_un.sun_path minus its NUL.
    public static let maxSocketPath = 103

    public enum Failure: Error, Equatable, Sendable {
        /// The data directory or a runtime entry does not exist, so no core
        /// can serve the store.
        case notFound(String)
        /// A path other users could modify, or an entry Taskline did not
        /// create. A client must not talk to such a socket.
        case insecure(path: String, reason: Reason)
        /// The socket exists but is not yet restricted to its owner, as for
        /// an instant while a core starts.
        case socketMode(String)
        case pathTooLong(String)
        case system(operation: String, path: String, code: Int32)
    }

    public enum Reason: String, Equatable, Sendable {
        case notDirectory, symbolicLink, otherOwner, openToOthers, writableNotSticky, notSocket, notRegularFile
    }

    /// The layout of the store in dataDir under base. The data directory
    /// must exist: its identity selects the runtime directory.
    public static func locate(_ paths: CorePaths) throws(Failure) -> Self {
        var info = stat()
        guard stat(paths.dataDir, &info) == 0 else {
            if errno == ENOENT { throw .notFound(paths.dataDir) }
            throw .system(operation: "stat", path: paths.dataDir, code: errno)
        }
        guard info.st_mode & S_IFMT == S_IFDIR else { throw .insecure(path: paths.dataDir, reason: .notDirectory) }
        let dataDir = try resolved(paths.dataDir)
        let base = (try? resolved(paths.runtimeBase)) ?? cleanPath(paths.runtimeBase)
        let digest = SHA256.hash(data: Data("\(info.st_dev):\(info.st_ino)".utf8))
        let key = digest.prefix(8).map { String(format: "%02x", $0) }.joined()
        let dir = "\(base)/taskline-\(geteuid())/\(key)"
        let layout = Self(
            base: base, dir: dir, socket: dir + "/core.sock", marker: dir + "/core.handoff",
            lock: dataDir + "/core.lock")
        guard layout.socket.utf8.count <= maxSocketPath else { throw .pathTooLong(layout.socket) }
        return layout
    }

    /// Checks the runtime directory chain and the socket the way the core
    /// creates them, without creating anything: the base, the per-user
    /// directory, the store's directory and the socket.
    public func verify() throws(Failure) {
        let info = try Self.lstatPath(base)
        guard info.st_mode & S_IFMT == S_IFDIR else { throw .insecure(path: base, reason: .notDirectory) }
        guard info.st_uid == 0 || info.st_uid == geteuid() else { throw .insecure(path: base, reason: .otherOwner) }
        if info.st_mode & 0o022 != 0, info.st_mode & S_ISVTX == 0 {
            throw .insecure(path: base, reason: .writableNotSticky)
        }
        for path in [(dir as NSString).deletingLastPathComponent, dir] {
            let entry = try Self.lstatPath(path)
            switch entry.st_mode & S_IFMT {
            case S_IFLNK: throw .insecure(path: path, reason: .symbolicLink)
            case S_IFDIR: break
            default: throw .insecure(path: path, reason: .notDirectory)
            }
            guard entry.st_uid == geteuid() else { throw .insecure(path: path, reason: .otherOwner) }
            guard entry.st_mode & 0o077 == 0 else { throw .insecure(path: path, reason: .openToOthers) }
        }
        let sock = try Self.lstatPath(socket)
        guard sock.st_mode & S_IFMT == S_IFSOCK else { throw .insecure(path: socket, reason: .notSocket) }
        guard sock.st_uid == geteuid() else { throw .insecure(path: socket, reason: .otherOwner) }
        guard sock.st_mode & 0o777 == 0o600 else { throw .socketMode(socket) }
    }

    /// Whether a process holds the single-instance lock. It takes the lock
    /// shared without waiting and lets go at once, which a starting core
    /// tolerates; it unlocks before it closes, as the Go clients do.
    public func lockHeld() throws(Failure) -> Bool {
        let fd = open(lock, O_RDONLY | O_NOFOLLOW | O_CLOEXEC)
        guard fd >= 0 else {
            if errno == ENOENT { return false }
            throw .system(operation: "open", path: lock, code: errno)
        }
        defer {
            flock(fd, LOCK_UN)
            close(fd)
        }
        var info = stat()
        guard fstat(fd, &info) == 0 else { throw .system(operation: "fstat", path: lock, code: errno) }
        guard info.st_mode & S_IFMT == S_IFREG, info.st_uid == geteuid() else {
            throw .insecure(path: lock, reason: .notRegularFile)
        }
        if flock(fd, LOCK_SH | LOCK_NB) == 0 { return false }
        if errno == EWOULDBLOCK { return true }
        throw .system(operation: "flock", path: lock, code: errno)
    }

    /// Whether a core of the store is replacing itself: the handoff marker
    /// lies next to the socket and the lock is held. A marker without a
    /// held lock is stale.
    public func handoffPending() throws(Failure) -> Bool {
        var info = stat()
        guard lstat(marker, &info) == 0 else {
            if errno == ENOENT { return false }
            throw .system(operation: "lstat", path: marker, code: errno)
        }
        return try lockHeld()
    }

    /// The handoff marker: the core with pid replaces itself with the build
    /// target since time.
    public struct Marker: Decodable, Hashable, Sendable {
        public var targetBuildID: String
        public var pid: Int32
        public var time: Timestamp?

        enum CodingKeys: String, CodingKey {
            case targetBuildID = "target_build_id"
            case pid, time
        }
    }

    public func readMarker() -> Marker? {
        guard let handle = FileHandle(forReadingAtPath: marker),
            let data = try? handle.read(upToCount: 4 << 10)
        else { return nil }
        try? handle.close()
        return try? JSONDecoder().decode(Marker.self, from: data)
    }

    private static func lstatPath(_ path: String) throws(Failure) -> stat {
        var info = stat()
        guard lstat(path, &info) == 0 else {
            if errno == ENOENT { throw .notFound(path) }
            throw .system(operation: "lstat", path: path, code: errno)
        }
        return info
    }

    private static func resolved(_ path: String) throws(Failure) -> String {
        guard let pointer = realpath(path, nil) else {
            if errno == ENOENT { throw .notFound(path) }
            throw .system(operation: "realpath", path: path, code: errno)
        }
        defer { free(pointer) }
        return String(cString: pointer)
    }
}
