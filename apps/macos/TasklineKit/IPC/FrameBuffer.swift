import Foundation

/// Splits a byte stream into frames: the bytes before each newline. A frame
/// and its newline together are at most `limit` bytes, as in
/// internal/transport/local/frame.go. A carriage return is data.
struct FrameBuffer: Sendable {
    enum Failure: Error, Equatable {
        /// The frame exceeds the limit; the session cannot continue.
        case tooLarge
        /// The stream ended inside a frame.
        case truncated
        /// An encoded message contains a newline, so it is not one frame.
        case containsNewline
    }

    let limit: Int
    private var bytes: [UInt8] = []
    /// Where the search for the next newline resumes.
    private var scanned = 0

    init(limit: Int = IPC.maxFrameBytes) { self.limit = limit }

    /// Whether bytes of an unfinished frame are buffered.
    var hasPartialFrame: Bool { !bytes.isEmpty }

    mutating func append(_ data: some Collection<UInt8>) { bytes.append(contentsOf: data) }

    /// Removes and returns the next complete frame, or nil when none is
    /// complete yet. It throws when the buffered frame cannot fit.
    mutating func nextFrame() throws(Failure) -> [UInt8]? {
        if let index = bytes[scanned...].firstIndex(of: UInt8(ascii: "\n")) {
            guard index + 1 <= limit else { throw .tooLarge }
            let frame = Array(bytes[..<index])
            bytes.removeFirst(index + 1)
            scanned = 0
            return frame
        }
        scanned = bytes.count
        // A frame that already fills the limit can no longer end in time.
        guard bytes.count < limit else { throw .tooLarge }
        return nil
    }

    /// Appends the encoded message and its newline. It refuses a message
    /// that contains a newline or that would exceed the limit.
    static func frame(_ encoded: Data, limit: Int = IPC.maxFrameBytes) throws(Failure) -> Data {
        guard !encoded.contains(UInt8(ascii: "\n")) else { throw .containsNewline }
        guard encoded.count + 1 <= limit else { throw .tooLarge }
        var out = encoded
        out.append(UInt8(ascii: "\n"))
        return out
    }
}
