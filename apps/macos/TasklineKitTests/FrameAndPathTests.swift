import CryptoKit
import Darwin
import Foundation
import Testing

@testable import TasklineKit

@Suite("Frames")
struct FrameBufferTests {
    @Test func splitsFramesAcrossReads() throws {
        var buffer = FrameBuffer(limit: 64)
        buffer.append(Array("{\"a\":".utf8))
        #expect(try buffer.nextFrame() == nil)
        #expect(buffer.hasPartialFrame)
        buffer.append(Array("1}\n{\"b\":2}\n{".utf8))
        #expect(try buffer.nextFrame() == Array("{\"a\":1}".utf8))
        #expect(try buffer.nextFrame() == Array("{\"b\":2}".utf8))
        #expect(try buffer.nextFrame() == nil)
        #expect(buffer.hasPartialFrame)
    }

    @Test func keepsCarriageReturnsAsData() throws {
        var buffer = FrameBuffer(limit: 64)
        buffer.append(Array("x\r\n".utf8))
        #expect(try buffer.nextFrame() == Array("x\r".utf8))
    }

    /// A frame and its newline together may use the whole limit, and not
    /// one byte more (internal/transport/local/frame.go).
    @Test func enforcesTheLimitWithTheNewline() throws {
        var fits = FrameBuffer(limit: 8)
        fits.append(Array("1234567\n".utf8))
        #expect(try fits.nextFrame() == Array("1234567".utf8))

        var over = FrameBuffer(limit: 8)
        over.append(Array("12345678\n".utf8))
        #expect(throws: FrameBuffer.Failure.tooLarge) { try over.nextFrame() }

        var unfinished = FrameBuffer(limit: 8)
        unfinished.append(Array("12345678".utf8))
        #expect(throws: FrameBuffer.Failure.tooLarge) { try unfinished.nextFrame() }
    }

    @Test func framesAnEncodedMessage() throws {
        #expect(try FrameBuffer.frame(Data("{}".utf8), limit: 3) == Data("{}\n".utf8))
        #expect(throws: FrameBuffer.Failure.tooLarge) { try FrameBuffer.frame(Data("{}".utf8), limit: 2) }
        #expect(throws: FrameBuffer.Failure.containsNewline) { try FrameBuffer.frame(Data("{\n}".utf8)) }
    }
}

@Suite("Paths")
struct CorePathsTests {
    @Test func defaultsFollowTheGoConfig() throws {
        let paths = try CorePaths.resolve(environment: ["HOME": "/Users/someone"])
        #expect(paths.dataDir == "/Users/someone/Library/Application Support/Taskline")
        #expect(paths.runtimeBase == "/tmp")
    }

    @Test func variablesOverrideAndAreCleaned() throws {
        let paths = try CorePaths.resolve(environment: [
            "TASKLINE_DATA_DIR": "/srv//data/./x/../store/", "TASKLINE_RUNTIME_DIR": "/run/user/501/",
            "TMPDIR": "/var/folders/xy/T/",
        ])
        #expect(paths.dataDir == "/srv/data/store")
        #expect(paths.runtimeBase == "/run/user/501")
    }

    @Test func refusesRelativeAndEmptyValues() {
        #expect(throws: CorePaths.Failure.notAbsolute(variable: "TASKLINE_DATA_DIR", value: "data")) {
            try CorePaths.resolve(environment: ["TASKLINE_DATA_DIR": "data", "HOME": "/Users/someone"])
        }
        #expect(throws: CorePaths.Failure.notAbsolute(variable: "TASKLINE_RUNTIME_DIR", value: "")) {
            try CorePaths.resolve(environment: ["TASKLINE_RUNTIME_DIR": "", "HOME": "/Users/someone"])
        }
        #expect(throws: CorePaths.Failure.noHome) { try CorePaths.resolve(environment: [:]) }
    }

    @Test(arguments: [
        ("/", "/"), ("//", "/"), ("/a/b", "/a/b"), ("/a//b/", "/a/b"), ("/a/./b/.", "/a/b"), ("/a/../b", "/b"),
        ("/../a", "/a"), ("/a/b/../../..", "/"), ("/a/b/c/../../d", "/a/d"),
    ])
    func cleansLikeFilepathClean(_ input: String, _ expected: String) {
        #expect(cleanPath(input) == expected)
    }

    @Test func helperEnvironmentNamesTheStore() {
        let paths = CorePaths(dataDir: "/d", runtimeBase: "/r")
        let env = paths.helperEnvironment(from: ["PATH": "/usr/bin", "TASKLINE_HANDOFF_LOCK_FD": "3"])
        #expect(env == ["PATH": "/usr/bin", "TASKLINE_DATA_DIR": "/d", "TASKLINE_RUNTIME_DIR": "/r"])
    }

    /// A development build gets a store of its own unless the environment
    /// names one; the runtime directory then differs too, since the data
    /// directory selects it.
    @Test func aDevelopmentBuildKeepsAwayFromTheRealStore() throws {
        let dev = try CorePaths.resolve(environment: CorePaths.developmentEnvironment(["HOME": "/Users/u/"]))
        let real = try CorePaths.resolve(environment: ["HOME": "/Users/u"])
        #expect(dev.dataDir == "/Users/u/Library/Application Support/Taskline Dev")
        #expect(dev.dataDir != real.dataDir)
        let chosen = ["HOME": "/Users/u", "TASKLINE_DATA_DIR": "/tmp/mine"]
        #expect(CorePaths.developmentEnvironment(chosen) == chosen)
        #expect(CorePaths.developmentEnvironment(["HOME": "relative"]) == ["HOME": "relative"])
    }

    /// The store follows the app's identity, not its build configuration:
    /// a test build that the system starts without TASKLINE_DATA_DIR, from
    /// the Finder or for a notification, refuses to open a store instead
    /// of opening the real one.
    @Test func onlyTheReleaseIdentityOpensTheRealStoreByDefault() throws {
        let home = ["HOME": "/Users/u"]
        let real = try CorePaths.resolve(environment: home)
        let release = try CorePaths.appEnvironment(home, bundleID: "com.stokaro.taskline")
        #expect(try CorePaths.resolve(environment: release) == real)
        let dev = try CorePaths.appEnvironment(home, bundleID: "com.stokaro.taskline.dev")
        #expect(try CorePaths.resolve(environment: dev).dataDir == "/Users/u/Library/Application Support/Taskline Dev")

        for id in ["com.stokaro.taskline.test.ui", "com.stokaro.taskline.test.granted", "other"] {
            #expect(throws: CorePaths.Failure.noStoreForIdentity(bundleID: id)) {
                try CorePaths.appEnvironment(home, bundleID: id)
            }
        }
        #expect(throws: CorePaths.Failure.noStoreForIdentity(bundleID: "")) {
            try CorePaths.appEnvironment(home, bundleID: nil)
        }
        // With a store named, a test or Debug identity uses it.
        let named = ["HOME": "/Users/u", "TASKLINE_DATA_DIR": "/tmp/tl-ui/data"]
        for id in ["com.stokaro.taskline.test.ui", "com.stokaro.taskline.dev"] {
            let environment = try CorePaths.appEnvironment(named, bundleID: id)
            #expect(try CorePaths.resolve(environment: environment).dataDir == "/tmp/tl-ui/data")
        }
    }
}

@Suite("Runtime layout")
struct RuntimeLayoutTests {
    @Test func derivesTheDirectoryFromTheDataDirectory() throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let layout = try RuntimeLayout.locate(paths)
        var info = stat()
        #expect(stat(paths.dataDir, &info) == 0)
        let key = SHA256.hash(data: Data("\(info.st_dev):\(info.st_ino)".utf8)).prefix(8)
            .map { String(format: "%02x", $0) }.joined()
        #expect(layout.dir == "\(scratch.path)/run/taskline-\(geteuid())/\(key)")
        #expect(layout.socket == layout.dir + "/core.sock")
        #expect(layout.marker == layout.dir + "/core.handoff")
        #expect(layout.lock == paths.dataDir + "/core.lock")
    }

    @Test func needsTheDataDirectory() throws {
        let scratch = try ScratchDirectory()
        let paths = CorePaths(dataDir: scratch.path + "/missing", runtimeBase: scratch.path)
        #expect(throws: RuntimeLayout.Failure.notFound(paths.dataDir)) { try RuntimeLayout.locate(paths) }
    }

    @Test func refusesASocketPathOverTheLimit() throws {
        let scratch = try ScratchDirectory()
        let long = try scratch.directory(String(repeating: "r", count: 80))
        let paths = CorePaths(dataDir: try scratch.directory("data"), runtimeBase: long)
        #expect {
            try RuntimeLayout.locate(paths)
        } throws: { error in
            if case RuntimeLayout.Failure.pathTooLong = error { return true }
            return false
        }
    }

    @Test func verifiesTheChainTheCoreCreates() throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let server = try FakeCoreServer(paths: paths) { _ in .close }
        defer { server.stop() }
        try server.layout.verify()

        chmod(server.layout.socket, 0o666)
        #expect(throws: RuntimeLayout.Failure.socketMode(server.layout.socket)) { try server.layout.verify() }
        chmod(server.layout.socket, 0o600)

        chmod(server.layout.dir, 0o750)
        #expect(throws: RuntimeLayout.Failure.insecure(path: server.layout.dir, reason: .openToOthers)) {
            try server.layout.verify()
        }
        chmod(server.layout.dir, 0o700)

        chmod(paths.runtimeBase, 0o777)
        #expect(throws: RuntimeLayout.Failure.insecure(path: server.layout.base, reason: .writableNotSticky)) {
            try server.layout.verify()
        }
        chmod(paths.runtimeBase, 0o1777)
        try server.layout.verify()
    }

    @Test func refusesASymbolicLinkInTheChain() throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let layout = try RuntimeLayout.locate(paths)
        let elsewhere = try scratch.directory("elsewhere")
        let user = (layout.dir as NSString).deletingLastPathComponent
        try FileManager.default.createSymbolicLink(atPath: user, withDestinationPath: elsewhere)
        #expect(throws: RuntimeLayout.Failure.insecure(path: user, reason: .symbolicLink)) { try layout.verify() }
    }

    @Test func probesTheLockWithoutTakingIt() throws {
        let scratch = try ScratchDirectory()
        let layout = try RuntimeLayout.locate(try scratch.corePaths())
        #expect(try layout.lockHeld() == false)
        let lock = try HeldLock(layout)
        #expect(try layout.lockHeld() == true)
        lock.release()
        #expect(try layout.lockHeld() == false)
    }

    @Test func aMarkerCountsOnlyWhileTheLockIsHeld() throws {
        let scratch = try ScratchDirectory()
        let paths = try scratch.corePaths()
        let server = try FakeCoreServer(paths: paths) { _ in .close }
        defer { server.stop() }
        let marker = #"{"target_build_id":"sha256:ab","pid":4242,"time":"2026-11-27T10:00:00.123456789Z"}"#
        try Data(marker.utf8).write(to: URL(fileURLWithPath: server.layout.marker))
        #expect(try server.layout.handoffPending() == false)
        let lock = try HeldLock(server.layout)
        defer { lock.release() }
        #expect(try server.layout.handoffPending() == true)
        let read = try #require(server.layout.readMarker())
        #expect(read.pid == 4242)
        #expect(read.time?.text == "2026-11-27T10:00:00.123456789Z")
    }
}
