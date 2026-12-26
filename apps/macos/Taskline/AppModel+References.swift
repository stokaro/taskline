import AppKit
import Foundation
import TasklineKit

// The inspector's links and contacts: each change applies at once and
// Edit > Undo reverses it (docs/ux.md §1). The app picks the ID of every
// new link and relation, so the Undo of an addition removes exactly it,
// and the Undo of a removal adds the same link or contact back in its
// place.
extension AppModel {
    @discardableResult
    func addLink(to task: String, target: String, label: String, undoManager: UndoManager?) -> ReferenceResult {
        let result = store.addLink(to: task, target: target, label: label)
        if let id = result.id { undoRemoval(ofLink: id, of: task, name: Self.referenceAction(.addLink), undoManager) }
        return result
    }

    func linkTask(_ target: ContextEntry, to task: String, undoManager: UndoManager?) -> ReferenceResult {
        let result = store.addTaskLink(to: task, target: target.ref.id, label: target.title)
        if let id = result.id { undoRemoval(ofLink: id, of: task, name: Self.referenceAction(.addLink), undoManager) }
        return result
    }

    @discardableResult
    func setLabel(_ label: String, ofLink link: String, of task: String, undoManager: UndoManager?) -> ReferenceResult {
        let old = store.references(of: task)?.links.first { $0.id == link }?.label ?? ""
        let result = store.setLabel(label, ofLink: link, of: task)
        if result.id != nil {
            registerReferenceUndo(named: Self.referenceAction(.editLink), undoManager) { model in
                model.setLabel(old, ofLink: link, of: task, undoManager: undoManager)
            }
        }
        return result
    }

    /// Removes a link; name is the action's name in Undo and Redo, which
    /// stays Add Link when the removal redoes an addition.
    func removeLink(
        _ link: String, of task: String, undoManager: UndoManager?, name: String = referenceAction(.removeLink)
    ) {
        let links = store.references(of: task)?.links ?? []
        guard let index = links.firstIndex(where: { $0.id == link }) else { return }
        let removed = links[index]
        guard store.removeLink(link, of: task).id != nil else { return }
        undoAddition(of: removed, to: task, at: index, name: name, undoManager)
    }

    @discardableResult
    func addContact(
        named name: String, role: IPC.ContactRole, to task: String, undoManager: UndoManager?
    )
        -> ReferenceResult
    {
        let result = store.addContact(named: name, role: role, to: task)
        if let id = result.id {
            undoRemoval(ofContact: id, of: task, name: Self.referenceAction(.addContact), undoManager)
        }
        return result
    }

    func removeContact(
        _ relation: String, of task: String, undoManager: UndoManager?,
        name: String = referenceAction(.removeContact)
    ) {
        let contacts = store.references(of: task)?.contacts ?? []
        guard let index = contacts.firstIndex(where: { $0.id == relation }) else { return }
        let removed = contacts[index]
        guard store.removeContact(relation, of: task).id != nil else { return }
        undoAddition(of: removed, to: task, at: index, name: name, undoManager)
    }

    func setRole(_ role: IPC.ContactRole, ofContact relation: String, of task: String, undoManager: UndoManager?) {
        guard let old = store.references(of: task)?.contacts.first(where: { $0.id == relation })?.role,
            let id = store.setRole(role, ofContact: relation, of: task).id
        else { return }
        registerReferenceUndo(named: Self.referenceAction(.changeRole), undoManager) { model in
            model.setRole(old, ofContact: id, of: task, undoManager: undoManager)
        }
    }

    private func undoRemoval(ofLink link: String, of task: String, name: String, _ undoManager: UndoManager?) {
        registerReferenceUndo(named: name, undoManager) { model in
            model.removeLink(link, of: task, undoManager: undoManager, name: name)
        }
    }

    private func undoAddition(
        of link: IPC.TaskLink, to task: String, at index: Int, name: String, _ undoManager: UndoManager?
    ) {
        registerReferenceUndo(named: name, undoManager) { model in
            guard let id = model.store.restoreLink(link, to: task, at: index).id else { return }
            model.undoRemoval(ofLink: id, of: task, name: name, undoManager)
        }
    }

    private func undoRemoval(ofContact relation: String, of task: String, name: String, _ undoManager: UndoManager?) {
        registerReferenceUndo(named: name, undoManager) { model in
            model.removeContact(relation, of: task, undoManager: undoManager, name: name)
        }
    }

    private func undoAddition(
        of contact: IPC.TaskContact, to task: String, at index: Int, name: String, _ undoManager: UndoManager?
    ) {
        registerReferenceUndo(named: name, undoManager) { model in
            guard let id = model.store.addContact(contact.contactID, role: contact.role, to: task, at: index).id
            else { return }
            model.undoRemoval(ofContact: id, of: task, name: name, undoManager)
        }
    }

    private func registerReferenceUndo(
        named name: String, _ undoManager: UndoManager?, _ undo: @escaping @MainActor (AppModel) -> Void
    ) {
        guard let undoManager else { return }
        undoManager.registerUndo(withTarget: self) { model in undo(model) }
        undoManager.setActionName(name)
    }

    enum ReferenceAction { case addLink, editLink, removeLink, addContact, changeRole, removeContact }

    /// The name of a change of links or contacts in Undo and Redo; see
    /// actionName(_:) for the Russian form.
    static func referenceAction(_ action: ReferenceAction) -> String {
        let comment: StaticString = "Undo and Redo name the change."
        return switch action {
        case .addLink: String(localized: "undo.addLink", defaultValue: "Add Link", comment: comment)
        case .editLink: String(localized: "undo.editLink", defaultValue: "Change Link Label", comment: comment)
        case .removeLink: String(localized: "undo.removeLink", defaultValue: "Remove Link", comment: comment)
        case .addContact: String(localized: "undo.addContact", defaultValue: "Add Contact", comment: comment)
        case .changeRole: String(localized: "undo.changeRole", defaultValue: "Change Role", comment: comment)
        case .removeContact: String(localized: "undo.removeContact", defaultValue: "Remove Contact", comment: comment)
        }
    }
}
