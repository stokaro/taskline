import CoreGraphics
import Testing

/// The second contrast measurement of AccessibilityAuditTests
/// (TasklineUITests/Support/RenderedContrast.swift, which this bundle builds
/// too), on drawn images: it passes text that reaches 4.5:1 and fails
/// anything else, including an image that shows no text, so that it can
/// never pass a finding by default.
@Suite("Rendered contrast")
struct RenderedContrastTests {
    /// An image the size of a caption at 2x: strokes like a line of
    /// glyphs, 3 pixels wide, some at half pixels so that their edges are
    /// antialiased.
    static func text(_ ink: UInt32, on background: UInt32, width: Int = 346, height: Int = 28) -> CGImage? {
        draw(width: width, height: height, background: background) { context in
            context.setFillColor(color(ink))
            for (index, x) in stride(from: 4, to: width - 6, by: 9).enumerated() {
                let offset = index.isMultiple(of: 2) ? 0 : 0.5
                context.fill(CGRect(x: Double(x) + offset, y: 6, width: 3, height: 16))
            }
        }
    }

    /// An image the size of a caption at 1x: strokes narrower than a pixel,
    /// at offsets of a quarter pixel, so that no pixel has the text's color.
    static func thinText(_ ink: UInt32, on background: UInt32) -> CGImage? {
        draw(width: 173, height: 14, background: background) { context in
            context.setFillColor(color(ink))
            for (index, x) in stride(from: 2, to: 168, by: 4).enumerated() {
                context.fill(CGRect(x: Double(x) + 0.25 * Double(index % 4), y: 3, width: 0.8, height: 8))
            }
        }
    }

    static func draw(width: Int, height: Int, background: UInt32, _ content: (CGContext) -> Void) -> CGImage? {
        guard
            let space = CGColorSpace(name: CGColorSpace.sRGB),
            let context = CGContext(
                data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: 0, space: space,
                bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue)
        else { return nil }
        context.setFillColor(color(background))
        context.fill(CGRect(x: 0, y: 0, width: width, height: height))
        content(context)
        return context.makeImage()
    }

    static func color(_ rgb: UInt32) -> CGColor {
        CGColor(
            srgbRed: Double(rgb >> 16 & 0xFF) / 255, green: Double(rgb >> 8 & 0xFF) / 255,
            blue: Double(rgb & 0xFF) / 255, alpha: 1)
    }

    @Test("Text in the black of the label color passes")
    func blackTextPasses() throws {
        let image = try #require(Self.text(0x000000, on: 0xFFFFFF))
        let measurement = try #require(RenderedContrast.measure(image))
        #expect(measurement.background == 0xFFFFFF)
        #expect(measurement.text == 0x000000)
        #expect(measurement.ratio > 20)
        #expect(RenderedContrast.passes(image))
    }

    @Test("Antialiased edges do not lower the text's color")
    func secondaryTextPasses() throws {
        // SecondaryText in light mode, 6.7:1 on white.
        let image = try #require(Self.text(0x5C5C5C, on: 0xFFFFFF))
        let measurement = try #require(RenderedContrast.measure(image))
        #expect(measurement.text == 0x5C5C5C)
        #expect(abs(measurement.ratio - 6.69) < 0.01)
        #expect(RenderedContrast.passes(image))
    }

    /// At 1x every stroke pixel is a mix of the text and background colors,
    /// so the measurement can only come out lower than the text's own
    /// contrast: a pass holds, and text below 4.5:1 still fails.
    @Test(
        "At 1x the measured contrast is at most the text's own",
        arguments: [0x000000, 0x5C5C5C, 0x777777, 0x808080] as [UInt32])
    func antialiasedTextMeasuresAtMostItsOwn(ink: UInt32) throws {
        let image = try #require(Self.thinText(ink, on: 0xFFFFFF))
        let measurement = try #require(RenderedContrast.measure(image))
        let own = RenderedContrast.contrast(RenderedContrast.luminance(ink), RenderedContrast.luminance(0xFFFFFF))
        #expect(measurement.text != ink)
        #expect(measurement.ratio <= own)
        if own < RenderedContrast.textMinimum {
            #expect(!RenderedContrast.passes(image))
        }
    }

    /// Violet text on green is 4.49:1, below the minimum. The mixes of its
    /// antialiased edges at 1x lie outside the two colors and can read
    /// higher than the text itself, so a measurement at 1x of colors that
    /// are not gray must reach the higher minimum, which this text misses.
    @Test("At 1x colored text on a tinted background needs the margin")
    func coloredTextOnTintNeedsTheMargin() throws {
        let (ink, background): (UInt32, UInt32) = (0x8300FF, 0x03FF01)
        let own = RenderedContrast.contrast(RenderedContrast.luminance(ink), RenderedContrast.luminance(background))
        #expect(own < RenderedContrast.textMinimum)
        let image = try #require(Self.thinText(ink, on: background))
        let measurement = try #require(RenderedContrast.measure(image))
        #expect(measurement.background == background)
        // It reads 5.20:1, which the text minimum alone would pass.
        #expect(measurement.ratio > RenderedContrast.textMinimum)
        #expect(RenderedContrast.minimum(for: measurement, scale: 1) == RenderedContrast.chromaticMinimum)
        #expect(measurement.ratio < RenderedContrast.chromaticMinimum)
        #expect(RenderedContrast.minimum(for: measurement, scale: 2) == RenderedContrast.textMinimum)
    }

    @Test("At 1x grays need the text minimum and a tint the margin")
    func grayTolerance() {
        let gray = RenderedContrast.Measurement(background: 0xF0F0F0, text: 0x242424, ratio: 11)
        #expect(RenderedContrast.minimum(for: gray, scale: 1) == RenderedContrast.textMinimum)
        // A tint of 8 between channels is still gray, 9 is not.
        let faint = RenderedContrast.Measurement(background: 0xF0F0F8, text: 0x242424, ratio: 11)
        #expect(RenderedContrast.minimum(for: faint, scale: 1) == RenderedContrast.textMinimum)
        let tinted = RenderedContrast.Measurement(background: 0xF0F0F9, text: 0x242424, ratio: 11)
        #expect(RenderedContrast.minimum(for: tinted, scale: 1) == RenderedContrast.chromaticMinimum)
        let colored = RenderedContrast.Measurement(background: 0xFFFFFF, text: 0xC4001A, ratio: 6)
        #expect(RenderedContrast.minimum(for: colored, scale: 1) == RenderedContrast.chromaticMinimum)
        #expect(RenderedContrast.minimum(for: colored, scale: 2) == RenderedContrast.textMinimum)
    }

    @Test("Light text on a dark background passes")
    func lightTextOnDarkPasses() throws {
        let image = try #require(Self.text(0xE0E0E0, on: 0x1E1E1E))
        #expect(RenderedContrast.passes(image))
    }

    @Test(
        "Text below 4.5:1 fails",
        arguments: [
            // The system's secondary label color on white, 3.95:1.
            0x808080,
            // 2.6:1.
            0xA0A0A0,
            // Just under the minimum, 4.48:1.
            0x777777,
        ] as [UInt32])
    func lowContrastTextFails(ink: UInt32) throws {
        let image = try #require(Self.text(ink, on: 0xFFFFFF))
        let measurement = try #require(RenderedContrast.measure(image))
        #expect(measurement.ratio < RenderedContrast.textMinimum)
        #expect(!RenderedContrast.passes(image))
    }

    @Test("A blank image fails")
    func blankImageFails() throws {
        let image = try #require(Self.draw(width: 346, height: 28, background: 0xFFFFFF) { _ in })
        #expect(RenderedContrast.measure(image) == nil)
        #expect(!RenderedContrast.passes(image))
    }

    @Test("No image fails")
    func noImageFails() {
        #expect(!RenderedContrast.passes(nil))
    }

    @Test("A few dark pixels are not text")
    func specksFail() throws {
        let image = try #require(
            Self.draw(width: 346, height: 28, background: 0xFFFFFF) { context in
                context.setFillColor(Self.color(0x000000))
                context.fill(CGRect(x: 10, y: 10, width: 3, height: 3))
            })
        #expect(RenderedContrast.measure(image) == nil)
        #expect(!RenderedContrast.passes(image))
    }

    @Test("Two backgrounds side by side are not text")
    func twoBackgroundsFail() throws {
        let image = try #require(
            Self.draw(width: 346, height: 28, background: 0xFFFFFF) { context in
                context.setFillColor(Self.color(0x000000))
                context.fill(CGRect(x: 0, y: 0, width: 173, height: 28))
            })
        #expect(RenderedContrast.measure(image) == nil)
        #expect(!RenderedContrast.passes(image))
    }

    @Test("Without one main background there is no measurement")
    func noBackgroundFails() throws {
        // Stripes of four grays, none of which covers 30% of the image.
        let image = try #require(
            Self.draw(width: 346, height: 28, background: 0xFFFFFF) { context in
                for (index, gray) in ([0x202020, 0x606060, 0xA0A0A0, 0xE0E0E0] as [UInt32]).enumerated() {
                    context.setFillColor(Self.color(gray))
                    for x in stride(from: index * 4, to: 346, by: 16) {
                        context.fill(CGRect(x: x, y: 0, width: 4, height: 28))
                    }
                }
            })
        #expect(RenderedContrast.measure(image) == nil)
        #expect(!RenderedContrast.passes(image))
    }
}
