import Foundation
import Synchronization
import Testing

/// The lines a process wrote to a pipe, collected as they arrive.
final class LineBuffer: Sendable {
    private struct State {
        var pending = Data()
        var lines: [String] = []
        var closed = false
    }

    private let state = Mutex(State())

    func append(_ data: Data) {
        state.withLock { state in
            state.pending.append(data)
            while let newline = state.pending.firstIndex(of: 0x0A) {
                let line = state.pending[state.pending.startIndex..<newline]
                // The bridge writes UTF-8 JSON; anything else is no message.
                if let text = String(bytes: line, encoding: .utf8) { state.lines.append(text) }
                state.pending.removeSubrange(state.pending.startIndex...newline)
            }
        }
    }

    func close() { state.withLock { $0.closed = true } }

    var isClosed: Bool { state.withLock { $0.closed } }

    /// Removes and returns the first line that matches.
    func take(where matches: (String) -> Bool) -> String? {
        state.withLock { state in
            guard let index = state.lines.firstIndex(where: matches) else { return nil }
            return state.lines.remove(at: index)
        }
    }
}

struct MCPFailure: Error, CustomStringConvertible {
    var description: String
}

/// A coding agent's end of `taskline mcp`: JSON-RPC over the bridge's
/// standard input and output, one message per line (MCP stdio transport).
@MainActor
final class MCPBridge {
    private let process = Process()
    private let input: FileHandle
    private let output = LineBuffer()
    private var nextID = 1
    let log: URL

    init(helper: String, client: String, environment: [String: String], log: URL) throws {
        self.log = log
        let stdin = Pipe()
        let stdout = Pipe()
        process.executableURL = URL(fileURLWithPath: helper)
        process.arguments = ["mcp", "--client", client]
        process.environment = environment
        process.standardInput = stdin
        process.standardOutput = stdout
        FileManager.default.createFile(atPath: log.path, contents: nil)
        process.standardError = try FileHandle(forWritingTo: log)
        let output = output
        stdout.fileHandleForReading.readabilityHandler = { handle in
            let data = handle.availableData
            if data.isEmpty {
                output.close()
                handle.readabilityHandler = nil
            } else {
                output.append(data)
            }
        }
        try process.run()
        input = stdin.fileHandleForWriting
    }

    var isRunning: Bool { process.isRunning }

    private func send(_ message: [String: Any]) throws {
        var data = try JSONSerialization.data(withJSONObject: message)
        data.append(0x0A)
        try input.write(contentsOf: data)
    }

    /// Sends a request and waits for its answer, skipping notifications.
    func request(
        _ method: String, _ params: [String: Any], timeout: Duration = .seconds(60)
    ) async throws -> [String: Any] {
        let id = nextID
        nextID += 1
        try send(["jsonrpc": "2.0", "id": id, "method": method, "params": params])
        let deadline = ContinuousClock.now + timeout
        while ContinuousClock.now < deadline {
            if let line = output.take(where: { Self.id(of: $0) == id }) {
                let message = try #require(try JSONSerialization.jsonObject(with: Data(line.utf8)) as? [String: Any])
                if let error = message["error"] {
                    throw MCPFailure(description: "\(method) failed: \(error)")
                }
                return message["result"] as? [String: Any] ?? [:]
            }
            if output.isClosed { throw MCPFailure(description: "the bridge closed its output; see \(log.path)") }
            try await Task.sleep(for: .milliseconds(10))
        }
        throw MCPFailure(description: "no answer to \(method) in \(timeout); see \(log.path)")
    }

    private static func id(of line: String) -> Int? {
        guard let message = try? JSONSerialization.jsonObject(with: Data(line.utf8)) as? [String: Any] else {
            return nil
        }
        return message["id"] as? Int
    }

    func initialize() async throws {
        let result = try await request(
            "initialize",
            [
                "protocolVersion": "2025-11-25", "capabilities": [String: Any](),
                "clientInfo": ["name": "taskline-upgrade-test", "version": "1"],
            ])
        #expect(result["protocolVersion"] as? String == "2025-11-25")
        try send(["jsonrpc": "2.0", "method": "notifications/initialized"])
    }

    /// Calls a tool and returns its structured result, or fails the test
    /// with the tool's error text.
    func call(_ tool: String, _ arguments: [String: Any] = [:]) async throws -> [String: Any] {
        let result = try await request("tools/call", ["name": tool, "arguments": arguments])
        if result["isError"] as? Bool == true {
            throw MCPFailure(description: "\(tool) failed: \(result["content"] ?? "")")
        }
        return try #require(result["structuredContent"] as? [String: Any], "\(tool) returned no structured content")
    }

    /// Closes the bridge's input, which ends it, and waits for it to exit.
    func stop() async {
        try? input.close()
        let deadline = ContinuousClock.now + .seconds(10)
        while process.isRunning, ContinuousClock.now < deadline {
            try? await Task.sleep(for: .milliseconds(20))
        }
        if process.isRunning {
            Issue.record("the MCP bridge did not exit when its input closed")
            process.end()
        }
    }
}
