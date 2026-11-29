/// Wakes a loop that waits for work. A fire with no waiter is kept, so the
/// next wait returns at once; several fires before a wait count as one.
actor WakeSignal {
    private var pending = false
    private var waiter: CheckedContinuation<Void, Never>?
    private var generation = 0

    func fire() {
        if let waiter {
            self.waiter = nil
            waiter.resume()
        } else {
            pending = true
        }
    }

    /// Returns after a fire, after timeout when one is given, or when the
    /// waiting task is canceled.
    func wait(timeout: Duration?) async {
        if pending {
            pending = false
            return
        }
        generation += 1
        let mine = generation
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled {
                    continuation.resume()
                    return
                }
                waiter = continuation
                if let timeout {
                    Task { [weak self] in
                        try? await Task.sleep(for: timeout)
                        await self?.expire(mine)
                    }
                }
            }
        } onCancel: {
            Task { await self.expire(mine) }
        }
    }

    private func expire(_ which: Int) {
        guard which == generation, let waiter else { return }
        self.waiter = nil
        waiter.resume()
    }
}
