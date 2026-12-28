import AppKit
import Foundation
import SwiftUI
import Testing

@testable import TasklineKit

/// The capture panel's field, its field editor and its editing keys
/// (docs/ux.md §3, "In capture"). The app's files that hold them are built
/// into this bundle, so the panel is made here without the app; it is laid
/// out but never shown.
@MainActor
@Suite("Capture panel field")
struct CapturePanelFieldTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
    }

    /// The panel with its capture field, and the field once SwiftUI made it.
    private func panel(_ store: TaskStore) async throws -> (CapturePanel, CaptureTitleField) {
        let panel = CapturePanel()
        panel.contentViewController = NSHostingController(rootView: CaptureField(surface: .panel).environment(store))
        await eventually("the panel has no capture field") {
            panel.contentView?.layoutSubtreeIfNeeded()
            return Self.field(in: panel.contentView) != nil
        }
        return (panel, try #require(Self.field(in: panel.contentView)))
    }

    private static func field(in view: NSView?) -> CaptureTitleField? {
        guard let view else { return nil }
        if let field = view as? CaptureTitleField { return field }
        return view.subviews.lazy.compactMap { field(in: $0) }.first
    }

    @Test func openQuicklyHasNoSavedSearchHistory() async throws {
        let view = CaptureTextField(
            text: .constant("Plan"), placeholder: "Find", label: "Find", identifier: "openQuickly.field",
            focusRequest: 0, onSubmit: {}, onPasteRest: { _ in }, isSearch: true)
        let panel = CapturePanel()
        panel.contentViewController = NSHostingController(rootView: view)
        func search(in root: NSView?) -> NSSearchField? {
            guard let root else { return nil }
            if let field = root as? NSSearchField { return field }
            return root.subviews.lazy.compactMap { search(in: $0) }.first
        }
        await eventually("the panel has no search field") {
            panel.contentView?.layoutSubtreeIfNeeded()
            return search(in: panel.contentView) != nil
        }
        let query = try #require(search(in: panel.contentView))
        #expect(query.stringValue == "Plan")
        #expect(query.recentsAutosaveName == nil)
        #expect(query.maximumRecents == 0)
        #expect(!query.isAutomaticTextCompletionEnabled)
    }

    /// The field is edited by the panel's field editor, which takes no
    /// drags, so a dropped file never reaches the title.
    @Test func thePanelsFieldEditorEditsTheField() async throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        let (panel, field) = try await panel(store)
        #expect(panel.makeFirstResponder(field))
        #expect(panel.firstResponder is CaptureFieldEditor)
        #expect(panel.firstResponder === panel.fieldEditor)
        #expect(panel.fieldEditor.registeredDraggedTypes.isEmpty)
        #expect(field.registeredDraggedTypes.isEmpty)
        #expect(field.accessibilityIdentifier() == "capture.panel")
    }

    /// A paste puts its first line into the title, with a tab as a space,
    /// and its other lines into the draft's details.
    @Test func aPasteSplitsBetweenTheTitleAndTheDetails() async throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.openDraft(.panel)
        let key = try #require(store.draftKey(.panel))
        let (panel, field) = try await panel(store)
        let board = NSPasteboard(name: NSPasteboard.Name("taskline.tests.\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        board.clearContents()
        board.setString("Call the bank\tabout the card\nAsk about the fee\r\nBefore Friday", forType: .string)
        panel.fieldEditor.pasteboard = board
        #expect(panel.makeFirstResponder(field))

        panel.fieldEditor.paste(nil)
        #expect(field.stringValue == "Call the bank about the card")
        #expect(store.draftDetails(.panel) == "Ask about the fee\nBefore Friday")
        #expect(store.draft(.panel) == "Call the bank about the card")
        let saved = try #require(stateStore.load().drafts["panel"])
        #expect(saved.key == key)
        #expect(saved.text == "Call the bank about the card")
        #expect(saved.details == "Ask about the fee\nBefore Friday")
    }

    /// While an input method composes text, Return and Escape belong to it:
    /// the field saves nothing until the text is committed, and Escape does
    /// not close the panel.
    @Test func returnDuringCompositionSavesNothing() async throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        let (panel, field) = try await panel(store)
        let coordinator = try #require(field.delegate as? CaptureTextField.Coordinator)
        let editor = panel.fieldEditor
        let newline = #selector(NSResponder.insertNewline(_:))
        let escape = #selector(NSResponder.cancelOperation(_:))
        #expect(panel.makeFirstResponder(field))

        editor.setMarkedText(
            "にほん", selectedRange: NSRange(location: 3, length: 0),
            replacementRange: NSRange(location: NSNotFound, length: 0))
        #expect(editor.hasMarkedText())
        #expect(!coordinator.control(field, textView: editor, doCommandBy: newline))
        #expect(store.pendingCount == 0)
        // Escape is taken, so it never reaches the panel, which would close
        // under the composition.
        #expect(coordinator.control(field, textView: editor, doCommandBy: escape))
        #expect(editor.hasMarkedText())

        editor.unmarkText()
        await eventually("the committed text did not reach the draft") { store.draft(.panel) == "にほん" }
        #expect(coordinator.control(field, textView: editor, doCommandBy: newline))
        #expect(store.pendingCount == 1)
    }

    /// The panel's editing keys are where the layout's Command table types
    /// their letters, where a menu finds them too, and on no other key.
    /// Only where no key types the letter with Command, as on Akan for X,
    /// is it the key's US position. The key codes come from each layout's
    /// own tables.
    @Test(
        arguments: [
            ("com.apple.keylayout.US", ["x": 7, "c": 8, "v": 9, "a": 0, "z": 6]),
            ("com.apple.keylayout.Russian", ["x": 7, "c": 8, "v": 9, "a": 0, "z": 6]),
            ("com.apple.keylayout.DVORAK-QWERTYCMD", ["x": 7, "c": 8, "v": 9, "a": 0, "z": 6]),
            ("com.apple.keylayout.Dvorak", ["x": 11, "c": 34, "v": 47, "a": 0, "z": 44]),
            ("com.apple.keylayout.Czech", ["z": 16]),
            ("com.apple.keylayout.Turkish", ["x": 27]),
            ("com.apple.keylayout.Lithuanian-LST1582", ["x": 24]),
            ("com.apple.keylayout.Tifinagh-AZERTY", ["a": 12, "z": 13]),
            ("com.apple.keylayout.Sinhala", ["z": 6]),
            ("com.apple.keylayout.Akan", ["x": 7]),
        ] as [(String, [Character: Int])])
    func theEditingKeysAreWhereMenusFindThem(layoutID: String, keyCodes: [Character: Int]) throws {
        let layout = try #require(KeyboardLayout(id: layoutID))
        let editing: [AppShortcut] = [.panelCut, .panelCopy, .panelPaste, .panelSelectAll, .panelUndo, .panelRedo]
        for shortcut in editing {
            guard case .character(let letter) = shortcut.combo.key, let keyCode = keyCodes[letter] else { continue }
            let shift = shortcut.combo.modifiers.contains(.shift)
            let matching = try (0..<128).filter { code in
                try shortcut.combo.matches(#require(Self.keyDown(code, shift: shift)), on: layout)
            }
            #expect(matching == [keyCode], "\(shortcut.id) on \(layoutID)")
        }
    }

    /// A key down with Command, and Shift when shift. Matching reads only
    /// the key code and the modifiers.
    private static func keyDown(_ keyCode: Int, shift: Bool) -> NSEvent? {
        NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: shift ? [.command, .shift] : [.command], timestamp: 0,
            windowNumber: 0, context: nil, characters: "", charactersIgnoringModifiers: "", isARepeat: false,
            keyCode: UInt16(keyCode))
    }
}
