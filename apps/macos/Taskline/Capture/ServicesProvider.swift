import AppKit
import TasklineKit

/// The Services item New Task from Selection (docs/ux.md §10,
/// Config/App-Info.plist): the text or link selected in any app becomes
/// part of the capture panel's draft, as a drop on the panel does, and the
/// panel opens for the title.
@MainActor
final class ServicesProvider: NSObject {
    private unowned let model: AppModel

    init(model: AppModel) {
        self.model = model
    }

    /// The message NSServices names. A link is taken first, so a link
    /// selected in a browser stays a URL.
    @objc func newTaskFromSelection(
        _ pasteboard: NSPasteboard, userData: String?, error: AutoreleasingUnsafeMutablePointer<NSString?>
    ) {
        let url = (pasteboard.readObjects(forClasses: [NSURL.self]) as? [URL])?.first { $0.scheme != nil }
        let content: CaptureContent
        if let url {
            content = .url(url)
        } else if let text = pasteboard.string(forType: .string), !text.isEmpty {
            content = .text(text)
        } else {
            error.pointee = String(localized: "The selection holds no text or link.") as NSString
            return
        }
        model.store.addToDraft(content, for: .panel)
        model.capturePanel.show()
    }
}
