import AppKit

print("scroller style:", NSScroller.preferredScrollerStyle == .legacy ? "legacy" : "overlay")
for screen in NSScreen.screens {
    print("screen:", screen.frame, "visible:", screen.visibleFrame, "scale:", screen.backingScaleFactor)
}
let display = CGMainDisplayID()
let options = [kCGDisplayShowDuplicateLowResolutionModes: true] as CFDictionary
if let current = CGDisplayCopyDisplayMode(display) {
    print("current mode:", current.width, "x", current.height, "pixels", current.pixelWidth, "x", current.pixelHeight)
}
for mode in (CGDisplayCopyAllDisplayModes(display, options) as? [CGDisplayMode]) ?? [] {
    print("mode:", mode.width, "x", mode.height, "pixels", mode.pixelWidth, "x", mode.pixelHeight,
        mode.isUsableForDesktopGUI() ? "" : "(not usable)")
}
