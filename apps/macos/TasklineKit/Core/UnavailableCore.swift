/// A provider for an app that cannot reach any core, for example because
/// TASKLINE_DATA_DIR is not an absolute path. Every session fails with
/// failure.
public struct UnavailableCore: CoreProviding {
    public let failure: LaunchFailure
    public let exits: AsyncStream<Int32>

    public init(failure: LaunchFailure) {
        self.failure = failure
        exits = AsyncStream { $0.finish() }
    }

    public func session() async throws(LaunchFailure) -> any CoreCalling {
        throw failure
    }

    public func stopOwnedCore() async {}
    public func replaceIncompatibleCore() async {}
    public func allowRestart() async {}
}
