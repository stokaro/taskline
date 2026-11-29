import Testing

@testable import TasklineKit

/// The global monitor of mouse events that times menu openings sees every
/// click on the screen, so only a test build that asks for it installs it.
@Suite("Menu timing")
struct MenuTimingTests {
    @Test func noBuildWatchesClicksElsewhereByDefault() {
        for id in [CorePaths.releaseBundleID, CorePaths.developmentBundleID, "com.stokaro.taskline.test.ui", nil] {
            #expect(!MenuTiming.watchesClicksElsewhere(environment: [:], bundleID: id))
        }
    }

    @Test func onlyATestBuildThatAsksWatchesThem() {
        let asked = [MenuTiming.variable: "1"]
        let test = "com.stokaro.taskline.test.ui"
        #expect(MenuTiming.watchesClicksElsewhere(environment: asked, bundleID: test))
        for id in [CorePaths.releaseBundleID, CorePaths.developmentBundleID, nil] {
            #expect(!MenuTiming.watchesClicksElsewhere(environment: asked, bundleID: id))
        }
        for value in ["", "0", "yes", "true"] {
            #expect(!MenuTiming.watchesClicksElsewhere(environment: [MenuTiming.variable: value], bundleID: test))
        }
    }
}
