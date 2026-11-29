import Darwin

/// A process as the kernel reports it: its ID and the time it started. The
/// start time tells a process from a later one that the system gave the
/// same ID, so the launcher checks right before it signals a process that
/// it is still the one it verified (ADR 0001, "Failure behavior").
public struct ProcessIdentity: Codable, Hashable, Sendable {
    public var pid: pid_t
    /// When the process started, in microseconds since 1970.
    public var startedAt: UInt64

    public init(pid: pid_t, startedAt: UInt64) {
        self.pid = pid
        self.startedAt = startedAt
    }

    /// The process with pid as it runs now; nil when no such process runs
    /// or it has exited and waits to be reaped.
    public init?(running pid: pid_t) {
        guard pid > 0 else { return nil }
        var info = proc_bsdinfo()
        let size = Int32(MemoryLayout<proc_bsdinfo>.size)
        guard proc_pidinfo(pid, PROC_PIDTBSDINFO, 0, &info, size) == size, info.pbi_status != UInt32(SZOMB) else {
            return nil
        }
        self.init(pid: pid, startedAt: info.pbi_start_tvsec * 1_000_000 + info.pbi_start_tvusec)
    }

    /// Whether this process still runs: its ID names a running process
    /// that started at the same time.
    public var isRunning: Bool { Self(running: pid) == self }

    public enum CodingKeys: String, CodingKey {
        case pid
        case startedAt = "started_at"
    }
}
