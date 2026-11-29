import CoreGraphics
import Foundation

/// The contrast of text as it is drawn: the background and text colors read
/// from the pixels of a screenshot, in sRGB. AccessibilityAuditTests measures
/// text with it where XCTest's contrast audit misreads it; TasklineKitTests
/// checks it on synthetic images.
enum RenderedContrast {
    /// What measure found, colors as 0xRRGGBB in sRGB.
    struct Measurement: Equatable, Sendable {
        /// The most common color.
        let background: UInt32
        /// Of the pixels that differ from the background, the one at the
        /// edge of the tenth that differs most: glyph strokes, which at 2x
        /// are drawn in the text's own color, not their antialiased edges.
        /// At 1x most stroke pixels are antialiased, so the ratio comes out
        /// lower than the text's own.
        let text: UInt32
        /// Their WCAG 2 contrast ratio.
        let ratio: Double

        var description: String {
            String(format: "text #%06X on #%06X, %.2f:1", text, background, ratio)
        }
    }

    /// The least ratio text needs (docs/ux.md §6).
    static let textMinimum = 4.5

    /// A pixel that differs from the background by less than this ratio is
    /// background, such as the faint edge of an antialiased stroke.
    static let inkThreshold = 1.25

    /// Whether the text in image reaches the text minimum. Without an image,
    /// or without text on one background in it, it does not.
    static func passes(_ image: CGImage?) -> Bool {
        guard let image, let measurement = measure(image) else { return false }
        return measurement.ratio >= textMinimum
    }

    /// Measures image, or returns nil unless it shows text on one
    /// background: one color covers at least 30% of it, and between 1% (at
    /// least 12 pixels) and 40% of it differ from that color.
    static func measure(_ image: CGImage) -> Measurement? {
        guard let pixels = srgbPixels(of: image), !pixels.isEmpty else { return nil }
        var counts: [UInt32: Int] = [:]
        for pixel in pixels { counts[pixel, default: 0] += 1 }
        guard let (background, share) = counts.max(by: { $0.value < $1.value }),
            Double(share) >= 0.3 * Double(pixels.count)
        else { return nil }
        let backgroundLuminance = luminance(background)
        var ink: [(ratio: Double, color: UInt32)] = []
        for pixel in pixels where pixel != background {
            let ratio = contrast(luminance(pixel), backgroundLuminance)
            if ratio >= inkThreshold { ink.append((ratio, pixel)) }
        }
        let total = Double(pixels.count)
        guard ink.count >= 12, Double(ink.count) >= 0.01 * total, Double(ink.count) <= 0.4 * total else {
            return nil
        }
        ink.sort { $0.ratio > $1.ratio }
        let edge = ink[ink.count / 10]
        return Measurement(background: background, text: edge.color, ratio: edge.ratio)
    }

    /// The pixels of image drawn into an sRGB bitmap, as 0xRRGGBB, or nil
    /// when no bitmap could be made.
    static func srgbPixels(of image: CGImage) -> [UInt32]? {
        let (width, height) = (image.width, image.height)
        guard width > 0, height > 0, let space = CGColorSpace(name: CGColorSpace.sRGB) else { return nil }
        var bytes = [UInt8](repeating: 0, count: width * height * 4)
        let drawn = bytes.withUnsafeMutableBytes { buffer -> Bool in
            guard
                let context = CGContext(
                    data: buffer.baseAddress, width: width, height: height, bitsPerComponent: 8,
                    bytesPerRow: width * 4, space: space,
                    bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue)
            else { return false }
            context.draw(image, in: CGRect(x: 0, y: 0, width: width, height: height))
            return true
        }
        guard drawn else { return nil }
        return stride(from: 0, to: bytes.count, by: 4).map { index in
            UInt32(bytes[index]) << 16 | UInt32(bytes[index + 1]) << 8 | UInt32(bytes[index + 2])
        }
    }

    /// The WCAG 2 relative luminance of an sRGB color.
    static func luminance(_ color: UInt32) -> Double {
        func linear(_ component: UInt32) -> Double {
            let value = Double(component & 0xFF) / 255
            return value <= 0.04045 ? value / 12.92 : pow((value + 0.055) / 1.055, 2.4)
        }
        return 0.2126 * linear(color >> 16) + 0.7152 * linear(color >> 8) + 0.0722 * linear(color)
    }

    /// The WCAG 2 contrast ratio of two relative luminances.
    static func contrast(_ first: Double, _ second: Double) -> Double {
        (max(first, second) + 0.05) / (min(first, second) + 0.05)
    }
}
