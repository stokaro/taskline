import XCTest

/// The audit findings that are not the app's: four that come from what
/// AppKit and SwiftUI make, contrast that the audit misreads, and contrast
/// of text that a popover covers or that is scrolled out of view.
///
/// While a text field has the keyboard focus, AppKit's field editor
/// edits it, and the audit finds an element that is not among its
/// parent's children, without naming it. A plain SwiftUI text field in
/// a test window gives it once the field has the focus and not before,
/// and each surface here gives it exactly while one of its fields has
/// the focus. There is one field editor, so only one such finding is
/// skipped; a second fails the test.
///
/// The title of a window with a toolbar is AppKit's text, which spans
/// the toolbar from the sidebar button to the inspector button. With
/// the inspector shown, that frame lies over two backgrounds, and the
/// audit compares the two backgrounds with each other instead of the
/// text with either; the title itself is the system's color on them.
///
/// While a window shows a sheet, AppKit dims the window's title: #8A8A8A on
/// #CCCCCC in light mode, 2.2:1. The window takes no input then, and the
/// app draws neither color.
///
/// SwiftUI puts the header of a sidebar section into a group that it gives
/// no name. The header's own text is the only element in it, and VoiceOver
/// reads that text as the heading.
///
/// The contrast audit misreads small text whose frame starts between
/// two points (Xcode 27.2, macOS 27). In a probe window, "Opens Quick
/// Capture from any app." in the caption style, #5C5C5C on white
/// (6.7:1), passed with its frame on a whole point and failed with it
/// .25, .5 and .75 points lower; in the primary label color (about
/// 15:1) it failed the same way. A text of a whole-point width passed
/// at every offset. In the subheadline style, three of seven strings
/// failed at .75 points. For a static text of one or two such lines
/// whose frame starts between two points, the test therefore measures
/// the contrast from the element's own screenshot at 2x
/// (RenderedContrast, checked by RenderedContrastTests) and fails it
/// below 4.5:1; any other contrast finding fails as before. This goes
/// once Xcode measures such text correctly (docs/quality-and-testing.md
/// §5.1).
///
/// On a display at 1x, such as a CI runner's, the audit misreads text
/// of any size: it failed "Renew the lease" in a selected row, whose
/// own pixels show #242424 on #DCDCDC (11:1), and "Due", black on
/// #F0F0F0. There the test measures every static text's contrast
/// finding from its screenshot at 1x. Most of a stroke is antialiased
/// at 1x, a mix of the text and background colors. Between grays the
/// measured ratio is then at most the real one, and a pass holds; when
/// the text or the background is colored, a mix can read higher, so
/// such text needs 5.5:1 (RenderedContrast.chromaticMinimum).
///
/// A popover can cover text of the window below, as the time zone list
/// covers the inspector on a 1024x768 screen. The audit then reads the
/// popover's pixels within that text's frame. A text that cannot be hit,
/// lies within a popover and is not one of its texts is skipped; the
/// surface without the popover audits it.
///
/// The audit also takes the texts of a scroll view that lie outside what it
/// shows, and reads the pixels at their frames: the welcome window's button
/// below the scroll view, or the desktop under a window. Such a text is
/// skipped; on a surface whose texts do not fit a small screen, the test
/// scrolls and audits the rest.
@MainActor
final class KnownFindings {
    enum Verdict {
        case appKit
        case covered
        case scrolledOut
        case measured(RenderedContrast.Measurement)
        case fails(RenderedContrast.Measurement?)
    }

    /// The line heights of one and two lines of the caption (10 pt)
    /// and subheadline (11 pt) styles.
    static let smallTextHeights: Set<CGFloat> = [13, 14, 26, 28]
    /// The height of the title bar of a window without a toolbar.
    static let titleBarHeight: CGFloat = 32

    private let app: XCUIApplication
    private let editing: Bool
    /// The title of each window that has a toolbar with the toolbar's frame,
    /// and of each window that shows a sheet with its title bar's frame.
    private let titles: [(String, CGRect)]
    /// The frame of each popover and the frames of its texts, from one
    /// snapshot each rather than a query per text. They are taken at the
    /// first text that cannot be hit, after the audit read the frames it
    /// reports: taken before it, a popover still in its open animation,
    /// or a list in it that scrolled since, would hold its texts at other
    /// frames, and none of them would be recognized as the popover's.
    private lazy var popovers: [(frame: CGRect, texts: [CGRect])] = app.popovers.allElementsBoundByIndex
        .compactMap { popover in
            // A popover without a snapshot covers nothing: its findings fail.
            guard let snapshot = try? popover.snapshot() else { return nil }
            return (snapshot.frame, Self.textFrames(in: snapshot))
        }
    /// The frames of the texts that a scroll view does not show whole, read
    /// at the first contrast finding.
    private lazy var scrolledOut: [CGRect] = {
        guard let snapshot = try? app.snapshot() else { return [] }
        return Self.scrolledOut(in: snapshot, viewport: .infinite)
    }()
    private var fieldEditorSkipped = false

    init(_ app: XCUIApplication) {
        self.app = app
        let focused = NSPredicate(format: "hasKeyboardFocus == true")
        editing =
            app.textFields.matching(focused).firstMatch.exists
            || app.searchFields.matching(focused)["openQuickly.field"].exists
        titles = app.windows.allElementsBoundByIndex.flatMap { window in
            var titles: [(String, CGRect)] = []
            let toolbar = window.toolbars.firstMatch
            if toolbar.exists { titles.append((window.title, toolbar.frame)) }
            if window.sheets.firstMatch.exists {
                let bar = window.frame.divided(atDistance: Self.titleBarHeight, from: .minYEdge).slice
                titles.append((window.title, bar))
            }
            return titles
        }
    }

    private static func textFrames(in snapshot: any XCUIElementSnapshot) -> [CGRect] {
        snapshot.children.flatMap { child in
            (child.elementType == .staticText ? [child.frame] : []) + textFrames(in: child)
        }
    }

    /// The frames of the texts in snapshot that lie outside viewport, the
    /// part of the screen that the scroll views around it show. A frame may
    /// start between two points, so a point beyond the edge does not count.
    private static func scrolledOut(in snapshot: any XCUIElementSnapshot, viewport: CGRect) -> [CGRect] {
        let shown =
            switch snapshot.elementType {
            case .window, .dialog, .sheet, .popover: CGRect.infinite
            case .scrollView: viewport.intersection(snapshot.frame.insetBy(dx: -1, dy: -1))
            default: viewport
            }
        let hidden = snapshot.elementType == .staticText && !shown.contains(snapshot.frame)
        return (hidden ? [snapshot.frame] : [])
            + snapshot.children.flatMap { scrolledOut(in: $0, viewport: shown) }
    }

    func verdict(on issue: XCUIAccessibilityAuditIssue) -> Verdict {
        switch issue.auditType {
        case .parentChild:
            guard editing, issue.element == nil, !fieldEditorSkipped else { return .fails(nil) }
            fieldEditorSkipped = true
            return .appKit
        case .sufficientElementDescription:
            return isSectionHeader(issue.element) ? .appKit : .fails(nil)
        case .contrast:
            guard let element = issue.element, element.elementType == .staticText else { return .fails(nil) }
            let frame = element.frame
            if element.identifier.isEmpty, let text = element.value as? String,
                titles.contains(where: { title, toolbar in title == text && toolbar.contains(frame) })
            {
                return .appKit
            }
            if covered(element, frame) {
                return .covered
            }
            if scrolledOut.contains(frame) {
                return .scrolledOut
            }
            let shot = element.screenshot().image.cgImage(forProposedRect: nil, context: nil, hints: nil)
            guard let shot, frame.width >= 1 else { return .fails(nil) }
            // The screenshot has the pixels of the display the text is on.
            let scale = (Double(shot.width) / frame.width).rounded()
            let misread =
                scale == 1
                || scale == 2 && Self.smallTextHeights.contains(frame.height)
                    && frame.minY != frame.minY.rounded(.down)
            guard misread, abs(Double(shot.width) - scale * frame.width) <= 2,
                let measurement = RenderedContrast.measure(shot)
            else { return .fails(nil) }
            let minimum = RenderedContrast.minimum(for: measurement, scale: scale)
            return measurement.ratio >= minimum ? .measured(measurement) : .fails(measurement)
        default:
            return .fails(nil)
        }
    }

    /// Whether element is the group around the header of a sidebar section:
    /// it has no name, and the header's text is all it holds.
    private func isSectionHeader(_ element: XCUIElement?) -> Bool {
        guard let element, element.elementType == .group, element.identifier.isEmpty, element.label.isEmpty,
            app.outlines["Sidebar"].firstMatch.frame.contains(element.frame),
            let group = try? element.snapshot(), group.children.count == 1, let header = group.children.first
        else { return false }
        return header.elementType == .staticText && header.children.isEmpty
            && !(header.label.isEmpty && (header.value as? String ?? "").isEmpty)
    }

    /// Whether a popover covers the text at frame: the text cannot be
    /// hit, lies within the popover and is none of the popover's texts.
    /// A text of the popover is recognized by its frame alone, so a
    /// covered text never passes for one by having the same words.
    private func covered(_ element: XCUIElement, _ frame: CGRect) -> Bool {
        guard !element.isHittable, !popovers.isEmpty else { return false }
        return popovers.contains { popover in
            popover.frame.contains(frame) && !popover.texts.contains(frame)
        }
    }
}
