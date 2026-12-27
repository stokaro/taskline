import Foundation

extension TaskStore {
    /// The user still chooses the title and destination and sends the
    /// draft. Keep its page visible in the details even on an older core.
    public func sharePage(_ page: URL) {
        let target = page.absoluteString
        guard Self.linkProblem(target) == nil else { return }
        let outcome = addToDraft(.url(page), for: .panel)
        guard !outcome.isRefusal else { return }
        let key = Surface.panel.rawValue
        state.drafts[key]?.rememberPages([target])
        persist()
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
            state.outbox.insert(PendingMutation(id: key, kind: .reference(.addLink(add)), queuedAt: now()), at: 0)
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
