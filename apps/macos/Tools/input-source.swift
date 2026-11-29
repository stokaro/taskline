import Carbon
import Foundation

// The keyboard input source for the UI lane (scripts/native-xcode.sh ui),
// which builds this file with swiftc.
//
// XCTest types a character with the key that produces it in the current
// keyboard layout. A layout without Latin letters, such as Russian, has
// them only with Command held, so typeText("Renew") would press Command+
// Shift+R, Command+E, Command+N and Command+W, and Command+W closes the
// window under test. The lane therefore selects a layout that types ASCII
// for the run, keeps it selected while the tests run, and selects the
// previous source again afterwards. Keeping it is needed because, with
// "Automatically switch to a document's input source" on, macOS selects a
// window's own last source whenever that window becomes active, and the
// tests activate the Finder and open new windows.
//
// Usage: input-source current     prints the current source's identifier
//        input-source ascii       keeps a current source that types ASCII,
//                                 or selects U.S. or ABC; prints the
//                                 identifier of the source then current
//        input-source select ID   selects the enabled source ID
//        input-source hold ID     selects the enabled source ID whenever
//                                 another one becomes current, until
//                                 SIGTERM or until its parent exits

/// The layouts `ascii` selects, in this order, when the current source
/// cannot type ASCII. Both have the letters and digits where the tests
/// expect them. Only an enabled layout can be selected, and the tool does
/// not change which layouts are enabled.
private let asciiLayouts = ["com.apple.keylayout.US", "com.apple.keylayout.ABC"]

private func fail(_ message: String) -> Never {
    FileHandle.standardError.write(Data("input-source: \(message)\n".utf8))
    exit(1)
}

private func property(_ source: TISInputSource, _ key: CFString) -> UnsafeMutableRawPointer? {
    TISGetInputSourceProperty(source, key)
}

private func identifier(_ source: TISInputSource) -> String {
    guard let raw = property(source, kTISPropertyInputSourceID) else { return "" }
    return Unmanaged<CFString>.fromOpaque(raw).takeUnretainedValue() as String
}

private func flag(_ source: TISInputSource, _ key: CFString) -> Bool {
    guard let raw = property(source, key) else { return false }
    return CFBooleanGetValue(Unmanaged<CFBoolean>.fromOpaque(raw).takeUnretainedValue())
}

private func typesASCII(_ source: TISInputSource) -> Bool {
    flag(source, kTISPropertyInputSourceIsASCIICapable)
}

private func current() -> TISInputSource {
    TISCopyCurrentKeyboardInputSource().takeRetainedValue()
}

/// The enabled, selectable source with the identifier, if there is one.
private func enabledSource(_ id: String) -> TISInputSource? {
    let filter = [kTISPropertyInputSourceID as String: id] as CFDictionary
    guard let list = TISCreateInputSourceList(filter, false)?.takeRetainedValue() else { return nil }
    for index in 0..<CFArrayGetCount(list) {
        guard let raw = CFArrayGetValueAtIndex(list, index) else { continue }
        let source = Unmanaged<TISInputSource>.fromOpaque(raw).takeUnretainedValue()
        if flag(source, kTISPropertyInputSourceIsSelectCapable) { return source }
    }
    return nil
}

/// Selects the source and waits until the system reports it as the
/// current one; the change reaches this process asynchronously.
private func select(_ source: TISInputSource) {
    let id = identifier(source)
    let status = TISSelectInputSource(source)
    guard status == noErr else { fail("selecting \(id) failed with status \(status)") }
    let deadline = Date.now.addingTimeInterval(5)
    while identifier(current()) != id {
        guard Date.now < deadline else { fail("selected \(id), but \(identifier(current())) is still current") }
        RunLoop.current.run(until: Date.now.addingTimeInterval(0.05))
    }
}

/// Selects the source again whenever another one becomes current. The
/// system announces a change with a distributed notification; the timer
/// also catches a change the notification missed and ends the tool once
/// its parent is gone, so a killed lane does not leave the layout held.
@MainActor
private final class Holder {
    private let source: TISInputSource
    let id: String
    private let parent = getppid()
    /// How often the source was selected again.
    private(set) var selections = 0

    init(_ source: TISInputSource) {
        self.source = source
        id = identifier(source)
    }

    func check() {
        guard getppid() == parent else { exit(0) }
        let now = identifier(current())
        guard now != id else { return }
        let status = TISSelectInputSource(source)
        guard status == noErr else { fail("selecting \(id) again over \(now) failed with status \(status)") }
        selections += 1
    }
}

@MainActor
private func hold(_ source: TISInputSource) -> Never {
    let holder = Holder(source)
    holder.check()
    let center = DistributedNotificationCenter.default()
    let name = Notification.Name(kTISNotifySelectedKeyboardInputSourceChanged as String)
    let observer = center.addObserver(forName: name, object: nil, queue: .main) { _ in
        MainActor.assumeIsolated { holder.check() }
    }
    let timer = Timer.scheduledTimer(withTimeInterval: 0.25, repeats: true) { _ in
        MainActor.assumeIsolated { holder.check() }
    }
    signal(SIGTERM, SIG_IGN)
    let terminate = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
    terminate.setEventHandler {
        MainActor.assumeIsolated {
            if holder.selections > 0 { print("selected \(holder.id) again \(holder.selections) times") }
            exit(0)
        }
    }
    terminate.resume()
    withExtendedLifetime((observer, timer, terminate)) { RunLoop.main.run() }
    exit(0)
}

let arguments = Array(CommandLine.arguments.dropFirst())
switch arguments.first {
case "current" where arguments.count == 1:
    print(identifier(current()))
case "ascii" where arguments.count == 1:
    let now = current()
    if !typesASCII(now) {
        guard let layout = asciiLayouts.lazy.compactMap(enabledSource).first else {
            fail(
                "\(identifier(now)) cannot type ASCII without Command, and neither U.S. nor ABC is enabled; "
                    + "add one in System Settings > Keyboard > Input Sources")
        }
        select(layout)
    }
    print(identifier(current()))
case "select" where arguments.count == 2:
    guard let source = enabledSource(arguments[1]) else { fail("no enabled input source \(arguments[1])") }
    select(source)
case "hold" where arguments.count == 2:
    guard let source = enabledSource(arguments[1]) else { fail("no enabled input source \(arguments[1])") }
    hold(source)
default:
    fail("usage: input-source current | ascii | select ID | hold ID")
}
