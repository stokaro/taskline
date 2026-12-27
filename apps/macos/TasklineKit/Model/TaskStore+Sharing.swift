import Foundation

extension TaskStore {
    /// The acknowledged placement of a task created by Quick Capture.
    public struct PanelCaptureReceipt: Equatable, Sendable {
        public let taskID: String
        let revision: Int64
        public let groupID: String?
    }

    /// The user still chooses the title and destination and sends the
    /// draft. Keep its page visible in the details even on an older core.
    public func sharePage(_ page: URL) {
        let target = page.absoluteString
        guard Self.linkProblem(target) == nil else { return }
        let key = Surface.panel.rawValue
        var draft = state.drafts[key] ?? Draft()
        let outcome = draft.add(.url(page))
        guard !outcome.isRefusal else {
            problems[.panel] = .refused(outcome)
            return
        }
        // Store the URL and the instruction to attach it in one write.
        // A pasted address can already be in the details when shared.
        draft.rememberPages([target])
        guard state.drafts[key] != draft else { return }
        problems[.panel] = nil
        state.drafts[key] = draft
        persist()
    }

    private static let sharedLinkOrigin = "sharedPage"

    // Hold the notice until every automatic link has either committed
    // or failed. A revision gap leaves the receipt stale so that Undo
    // cannot delete an edit from another client.
    func publishCapture(_ receipt: PanelCaptureReceipt) {
        if let next = state.outbox.first, next.origin == Self.sharedLinkOrigin, next.taskID == receipt.taskID {
            sharedReceipt = receipt
        } else {
            sharedReceipt = nil
            onPanelCaptureSaved?(receipt)
        }
    }

    func finishSharedLink(_ entry: PendingMutation, result: IPC.MutationResult? = nil) {
        guard entry.origin == Self.sharedLinkOrigin, let receipt = sharedReceipt, receipt.taskID == entry.taskID
        else { return }
        if let after = result?.affected.first(where: { $0.kind == "task" && $0.id == entry.taskID }),
            after.revision == receipt.revision + 1
        {
            publishCapture(
                PanelCaptureReceipt(taskID: receipt.taskID, revision: after.revision, groupID: receipt.groupID))
        } else {
            publishCapture(receipt)
        }
    }

    /// Replace the acknowledged create with ordinary link commands. Save
    /// their keys before a network call can succeed and lose its reply.
    func queueSharedLinks(_ entry: PendingMutation, session: any CoreCalling) {
        guard case .create(let params) = entry.kind, let task = params.id, let pages = entry.sharedPages,
            session.hello.methods.contains(IPC.Method.tasksAddLink.rawValue)
        else { return }
        for target in pages.reversed() where Self.linkProblem(target) == nil {
            let key = Self.newKey()
            let add = IPC.AddTaskLinkParams(
                workspaceID: "", idempotencyKey: key, taskID: task, id: Self.newKey(), kind: .externalURL,
                target: target, label: nil, position: nil)
            state.outbox.insert(
                PendingMutation(
                    id: key, kind: .reference(.addLink(add)), queuedAt: now(), origin: Self.sharedLinkOrigin), at: 0)
        }
        persist()
    }
}

extension Draft {
    mutating func rememberPages(_ pages: [String]?) {
        guard let pages else { return }
        var retained = sharedPages ?? []
        for page in pages where !retained.contains(page) { retained.append(page) }
        sharedPages = retained
    }
}
