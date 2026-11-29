import Foundation

// The time Next is computed for. Next changes without any change of a
// task: at the start of a deadline's day, 24 hours before a datetime
// deadline. A list drawn from Next reads attentionTick, which changes at
// the first such instant, so it is drawn again then.
extension TaskStore {
    /// The time a list is computed for. For Next it also arranges for the
    /// lists that read it to change when a deadline puts a task into Next.
    func listTime(for list: TaskList) -> Date {
        let now = attentionClock()
        guard list == .filter(.next) else { return now }
        _ = attentionTick
        scheduleAttentionWake(after: now)
        return now
    }

    /// Wakes at the first instant after now at which a deadline puts a
    /// task into Next. A view calls this while it draws, so it changes
    /// only unobserved state at once.
    private func scheduleAttentionWake(after now: Date) {
        var time = AttentionTime(now)
        var next: Date?
        for task in tasks.values {
            guard let start = task.attentionStarts(&time) else { continue }
            next = min(next ?? start, start)
        }
        guard let next else {
            attentionWake?.task.cancel()
            attentionWake = nil
            return
        }
        if let wake = attentionWake, wake.at == next { return }
        attentionWake?.task.cancel()
        let clock = attentionClock
        let task = Task { [weak self] in
            // Until the clock reaches the instant: a clock set back, or
            // pinned for a test, keeps the lists as they are.
            var remaining = next.timeIntervalSince(now)
            while remaining > 0 {
                try? await Task.sleep(for: .seconds(remaining))
                guard !Task.isCancelled else { return }
                remaining = next.timeIntervalSince(clock())
            }
            guard let self else { return }
            self.attentionWake = nil
            self.attentionTick += 1
        }
        attentionWake = (next, task)
    }
}
