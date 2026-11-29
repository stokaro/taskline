import AppKit
import DeveloperToolsSupport
import ObjectiveC
import Testing

/// The app's own colors (Taskline/Assets.xcassets, which this bundle builds
/// too), and the system colors it picks where the default fails, meet
/// docs/ux.md §6 on the backgrounds they are drawn on, in each variant: light
/// and dark, with Increase Contrast off and on. Text needs a WCAG contrast
/// ratio of 4.5:1 and an essential icon 3:1.
@Suite("Color contrast")
struct ColorContrastTests {
    struct CheckedColor: Sendable, CustomTestStringConvertible {
        let name: String
        let color: @Sendable () -> NSColor
        /// The least contrast ratio it needs: 4.5 for text, 3 for an icon.
        let minimum: Double
        let backgrounds: [Background]

        var testDescription: String { name }
    }

    /// A background the app draws its colors on. The menu popover has none
    /// to check: its material takes its tint from what lies behind it. In
    /// light mode it measured #F9FCFF to #FDFEFF over a light window, lighter
    /// than a grouped section.
    enum Background: String, Sendable {
        /// The window, its lists and text fields.
        case window
        /// A section of a grouped form, as in the inspector and Settings.
        /// No system color names it; macOS 27 draws it #F9F9F9 in light and
        /// #313131 in dark, with Increase Contrast off and on (measured by
        /// rendering a form).
        case groupedSection

        func color() -> NSColor {
            switch self {
            case .window:
                return .windowBackgroundColor
            case .groupedSection:
                return NSColor(name: nil) { appearance in
                    let gray: CGFloat = appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua ? 0x31 : 0xF9
                    return NSColor(srgbRed: gray / 255, green: gray / 255, blue: gray / 255, alpha: 1)
                }
            }
        }
    }

    static let colors = [
        CheckedColor(
            name: "AlertText", color: { NSColor(resource: .alertText) }, minimum: 4.5,
            backgrounds: [.window, .groupedSection]),
        CheckedColor(
            name: "DoneTitle", color: { NSColor(resource: .doneTitle) }, minimum: 4.5, backgrounds: [.window]),
        CheckedColor(
            name: "SecondaryText", color: { NSColor(resource: .secondaryText) }, minimum: 4.5,
            backgrounds: [.window, .groupedSection]),
        CheckedColor(
            name: "HighUrgencyIcon", color: { NSColor(resource: .highUrgencyIcon) }, minimum: 3,
            backgrounds: [.window]),
    ]

    /// A completed row's Undo, which the accent color of a borderless
    /// button would draw at 3.5:1 in light mode.
    static let systemColors = [
        CheckedColor(name: "linkColor", color: { .linkColor }, minimum: 4.5, backgrounds: [.window])
    ]

    enum Variant: String, CaseIterable, Sendable, CustomTestStringConvertible {
        case light, dark, increasedContrastLight, increasedContrastDark

        var testDescription: String { rawValue }

        /// The name of the appearance AppKit draws this variant with.
        var appearanceName: NSAppearance.Name {
            switch self {
            case .light: .aqua
            case .dark: .darkAqua
            case .increasedContrastLight: .accessibilityHighContrastAqua
            case .increasedContrastDark: .accessibilityHighContrastDarkAqua
            }
        }

        func appearance() -> NSAppearance? {
            switch self {
            case .light: NSAppearance(named: .aqua)
            case .dark: NSAppearance(named: .darkAqua)
            case .increasedContrastLight: Self.increasedContrast(dark: false)
            case .increasedContrastDark: Self.increasedContrast(dark: true)
            }
        }

        /// The appearance AppKit draws with while Increase Contrast is on.
        /// No public API makes one: NSAppearance(named:) answers the
        /// accessibility names with the plain appearance (macOS 27), which
        /// would check the plain variants twice. AppKit's own factory makes
        /// it; should that go away, the test fails rather than passing
        /// without looking at the increased-contrast variants.
        private static func increasedContrast(dark: Bool) -> NSAppearance? {
            let selector = NSSelectorFromString(
                dark ? "_darkAquaAppearanceWithAccessibility:" : "_aquaAppearanceWithAccessibility:")
            guard let method = class_getClassMethod(NSAppearance.self, selector) else { return nil }
            typealias Factory = @convention(c) (AnyClass, Selector, Bool) -> NSAppearance?
            let make = unsafeBitCast(method_getImplementation(method), to: Factory.self)
            return make(NSAppearance.self, selector, true)
        }
    }

    @Test(arguments: colors + systemColors, Variant.allCases)
    @MainActor
    func meetsTheMinimum(_ color: CheckedColor, _ variant: Variant) throws {
        let appearance = try #require(variant.appearance(), "AppKit made no appearance for \(variant.rawValue)")
        try #require(appearance.name == variant.appearanceName, "\(variant.rawValue) is drawn as \(appearance.name)")
        for background in color.backgrounds {
            let ratio = try #require(Self.contrast(of: color.color(), on: background.color(), in: appearance))
            let place = "\(color.name) on \(background.rawValue), \(variant.rawValue)"
            #expect(
                ratio >= color.minimum,
                "\(place): \(Self.format(ratio)):1, needs \(Self.format(color.minimum)):1")
        }
    }

    /// Increase Contrast raises the contrast of each color, so its variants
    /// are not copies of the plain ones.
    @Test(arguments: colors)
    @MainActor
    func increasedContrastRaisesIt(_ color: CheckedColor) throws {
        let pairs: [(Variant, Variant)] = [(.light, .increasedContrastLight), (.dark, .increasedContrastDark)]
        for (plain, increased) in pairs {
            let plainAppearance = try #require(plain.appearance())
            let increasedAppearance = try #require(increased.appearance())
            try #require(increasedAppearance.name == increased.appearanceName)
            let window = Background.window.color()
            let before = try #require(Self.contrast(of: color.color(), on: window, in: plainAppearance))
            let after = try #require(Self.contrast(of: color.color(), on: window, in: increasedAppearance))
            #expect(
                after > before,
                "\(color.name): \(Self.format(after)):1 with Increase Contrast, \(Self.format(before)):1 without")
        }
    }

    /// The contrast ratio of color on background, both as appearance draws
    /// them.
    static func contrast(of color: NSColor, on background: NSColor, in appearance: NSAppearance) -> Double? {
        var ratio: Double?
        appearance.performAsCurrentDrawingAppearance {
            guard let back = background.usingColorSpace(.sRGB), let fore = color.usingColorSpace(.sRGB) else { return }
            ratio = contrast(composite(fore, over: back), back)
        }
        return ratio
    }

    /// The WCAG 2 contrast ratio of two opaque sRGB colors.
    static func contrast(_ first: NSColor, _ second: NSColor) -> Double {
        let (a, b) = (luminance(first), luminance(second))
        return (max(a, b) + 0.05) / (min(a, b) + 0.05)
    }

    /// The WCAG 2 relative luminance of an sRGB color.
    static func luminance(_ color: NSColor) -> Double {
        func linear(_ component: CGFloat) -> Double {
            let value = Double(component)
            return value <= 0.04045 ? value / 12.92 : pow((value + 0.055) / 1.055, 2.4)
        }
        return 0.2126 * linear(color.redComponent) + 0.7152 * linear(color.greenComponent)
            + 0.0722 * linear(color.blueComponent)
    }

    /// color drawn over an opaque background, as the eye sees it.
    static func composite(_ color: NSColor, over background: NSColor) -> NSColor {
        let alpha = color.alphaComponent
        return NSColor(
            srgbRed: color.redComponent * alpha + background.redComponent * (1 - alpha),
            green: color.greenComponent * alpha + background.greenComponent * (1 - alpha),
            blue: color.blueComponent * alpha + background.blueComponent * (1 - alpha), alpha: 1)
    }

    static func format(_ ratio: Double) -> String { String(format: "%.2f", ratio) }
}
