import AppKit

/// Probe only: draws every visible window into a 2x bitmap.
@MainActor
enum RenderProbe {
    static func start() {
        guard let dir = ProcessInfo.processInfo.environment["TASKLINE_RENDER_PROBE"] else { return }
        Timer.scheduledTimer(withTimeInterval: 12, repeats: false) { _ in
            MainActor.assumeIsolated { render(into: dir) }
        }
    }

    static func render(into dir: String) {
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        for (index, window) in NSApp.windows.enumerated() where window.isVisible {
            guard let view = window.contentView?.superview ?? window.contentView else { continue }
            let size = view.bounds.size
            guard size.width > 0, size.height > 0,
                let rep = NSBitmapImageRep(
                    bitmapDataPlanes: nil, pixelsWide: Int(size.width * 2), pixelsHigh: Int(size.height * 2),
                    bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                    colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)
            else { continue }
            rep.size = size
            view.cacheDisplay(in: view.bounds, to: rep)
            let name = "\(dir)/window-\(index)-\(window.title.isEmpty ? "untitled" : window.title).png"
            try? rep.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: name))
            NSLog("render probe: %@ %@ scale %.1f", name, NSStringFromSize(size), window.backingScaleFactor)
        }
    }
}
