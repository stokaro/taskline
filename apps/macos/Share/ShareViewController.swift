import AppKit
import UniformTypeIdentifiers

/// The sandboxed extension has no database, network or Keychain access
/// to the app. Send one page directly to the containing app, never to a
/// handler chosen by its scheme alone.
@MainActor
final class ShareViewController: NSViewController {
    private var started = false

    override func loadView() {
        let spinner = NSProgressIndicator(frame: NSRect(x: 0, y: 0, width: 48, height: 48))
        spinner.style = .spinning
        spinner.startAnimation(nil)
        view = spinner
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        guard !started else { return }
        started = true
        let items = extensionContext?.inputItems.compactMap { $0 as? NSExtensionItem } ?? []
        let pages = items.flatMap { $0.attachments ?? [] }.filter {
            $0.hasItemConformingToTypeIdentifier(UTType.url.identifier)
        }
        guard pages.count == 1, let provider = pages.first else {
            cancel()
            return
        }
        provider.loadObject(ofClass: NSURL.self) { [weak self] item, _ in
            let url = (item as? NSURL).map { $0 as URL }
            Task { @MainActor in self?.open(url) }
        }
    }

    private func open(_ page: URL?) {
        let app = Bundle.main.bundleURL.deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
        guard let page, let appID = Bundle(url: app)?.bundleIdentifier,
            Bundle.main.bundleIdentifier == appID + ".share",
            let request = SharedPage.request(page, appID: appID)
        else {
            cancel()
            return
        }
        let config = NSWorkspace.OpenConfiguration()
        let workspace = NSWorkspace.shared
        workspace.open([request], withApplicationAt: app, configuration: config) { [weak self] app, err in
            let opened = app != nil && err == nil
            Task { @MainActor in
                guard let self else { return }
                if opened {
                    self.extensionContext?.completeRequest(returningItems: nil)
                } else {
                    self.cancel()
                }
            }
        }
    }

    private func cancel() {
        extensionContext?.cancelRequest(withError: CocoaError(.fileReadUnsupportedScheme))
    }
}
