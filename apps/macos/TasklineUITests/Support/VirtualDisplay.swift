import AppKit
import CoreGraphics
import ObjectiveC

/// A HiDPI display that exists while this object lives, made the main
/// display, so the README screenshots come out at 2x on a CI runner whose
/// only screen is 1x (scripts/native-xcode.sh screenshots).
///
/// It uses CGVirtualDisplay, a private CoreGraphics API, the way display
/// emulators do. Only the UI tests use it, and only this file names it:
/// the lane fails when the app or the helper references it. The classes
/// are looked up at run time, so the test bundle links nothing private.
@MainActor
final class VirtualDisplay {
    let id: CGDirectDisplayID
    private let display: NSObject

    init?(width: Int, height: Int) {
        guard let descriptorClass = NSClassFromString("CGVirtualDisplayDescriptor") as? NSObject.Type,
            let settingsClass = NSClassFromString("CGVirtualDisplaySettings") as? NSObject.Type,
            let modeClass = NSClassFromString("CGVirtualDisplayMode"),
            let displayClass = NSClassFromString("CGVirtualDisplay")
        else { return nil }
        let descriptor = descriptorClass.init()
        descriptor.setValue(DispatchQueue.main, forKey: "queue")
        descriptor.setValue("Taskline Screenshots", forKey: "name")
        descriptor.setValue(width * 2, forKey: "maxPixelsWide")
        descriptor.setValue(height * 2, forKey: "maxPixelsHigh")
        descriptor.setValue(NSValue(size: CGSize(width: 330, height: 206)), forKey: "sizeInMillimeters")
        descriptor.setValue(1, forKey: "serialNum")
        descriptor.setValue(0x7A51, forKey: "productID")
        descriptor.setValue(0x7A51, forKey: "vendorID")

        typealias ModeInit = @convention(c) (AnyObject, Selector, UInt32, UInt32, Double) -> Unmanaged<AnyObject>?
        typealias DisplayInit = @convention(c) (AnyObject, Selector, AnyObject) -> Unmanaged<AnyObject>?
        typealias Apply = @convention(c) (AnyObject, Selector, AnyObject) -> Bool
        let modeSelector = NSSelectorFromString("initWithWidth:height:refreshRate:")
        let displaySelector = NSSelectorFromString("initWithDescriptor:")
        let applySelector = NSSelectorFromString("applySettings:")
        // alloc returns an object the init consumes; what init returns is
        // kept for the life of the process, so nothing is released twice.
        guard let modeIMP = class_getMethodImplementation(modeClass, modeSelector),
            let displayIMP = class_getMethodImplementation(displayClass, displaySelector),
            let applyIMP = class_getMethodImplementation(displayClass, applySelector),
            let rawMode = (modeClass as AnyObject).perform(NSSelectorFromString("alloc"))?.takeUnretainedValue(),
            let mode = unsafeBitCast(modeIMP, to: ModeInit.self)(
                rawMode, modeSelector, UInt32(width), UInt32(height), 60)?.takeUnretainedValue(),
            let rawDisplay = (displayClass as AnyObject).perform(NSSelectorFromString("alloc"))?
                .takeUnretainedValue(),
            let display = unsafeBitCast(displayIMP, to: DisplayInit.self)(rawDisplay, displaySelector, descriptor)?
                .takeUnretainedValue() as? NSObject
        else { return nil }
        let settings = settingsClass.init()
        settings.setValue(1, forKey: "hiDPI")
        settings.setValue([mode], forKey: "modes")
        guard unsafeBitCast(applyIMP, to: Apply.self)(display, applySelector, settings),
            let id = (display.value(forKey: "displayID") as? NSNumber)?.uint32Value, id != 0
        else { return nil }
        self.display = display
        self.id = id
    }

    /// Makes this display the main one: the menu bar, the Dock and new
    /// windows move to it. The other displays go to its right.
    func makeMain() -> Bool {
        var config: CGDisplayConfigRef?
        guard CGBeginDisplayConfiguration(&config) == .success else { return false }
        var x = Int32(CGDisplayPixelsWide(id))
        var count: UInt32 = 0
        var displays = [CGDirectDisplayID](repeating: 0, count: 8)
        CGGetOnlineDisplayList(8, &displays, &count)
        CGConfigureDisplayOrigin(config, id, 0, 0)
        for other in displays.prefix(Int(count)) where other != id {
            CGConfigureDisplayOrigin(config, other, x, 0)
            x += Int32(CGDisplayPixelsWide(other))
        }
        return CGCompleteDisplayConfiguration(config, .forSession) == .success
    }
}
