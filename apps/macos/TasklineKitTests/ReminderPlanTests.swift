import Foundation
import Testing

@testable import TasklineKit

/// The scheduling plan: what the system should hold for an alert listing
/// (docs/notifications.md, "Native macOS").
@Suite("Reminder plan")
struct ReminderPlanTests {
    let now = Date(timeIntervalSince1970: 1_800_000_000)
    let planner = ReminderPlanner()

    private func alert(
        _ task: String, _ occurrence: String, in seconds: TimeInterval, generation: Int64 = 1, title: String? = nil
    ) -> IPC.Alert {
        IPC.Alert(
            taskID: task, title: title ?? "Task \(task)", reminderID: "r-\(occurrence)", occurrenceID: occurrence,
            generation: generation, alertAt: Timestamp(now.addingTimeInterval(seconds)))
    }

    private func listing(due: [IPC.Alert] = [], upcoming: [IPC.Alert] = []) -> IPC.ListAlertsResult {
        IPC.ListAlertsResult(at: Timestamp(now), due: due, upcoming: upcoming)
    }

    private func id(_ occurrence: String, _ generation: Int64 = 1) -> String {
        AlertIdentifier.of(AlertRef(taskID: "", occurrenceID: occurrence, generation: generation))
    }

    @Test func identifiersNameTheOccurrenceAndItsGeneration() {
        #expect(id("o-1", 2) == "reminder.o-1.2")
        #expect(AlertIdentifier.isReminder("reminder.o-1.2"))
        #expect(AlertIdentifier.isReminder(AlertIdentifier.summary))
        #expect(!AlertIdentifier.isReminder("task.t-1"), "a request that is not a reminder is never withdrawn")
        // The same occurrence in a new generation is another notification.
        #expect(id("o-1", 1) != id("o-1", 2))
    }

    @Test func oneNotificationPerTaskAndInstant() {
        let groups = AlertGroup.groups(of: [
            alert("t-1", "o-b", in: 60), alert("t-1", "o-a", in: 60), alert("t-1", "o-c", in: 120),
            alert("t-2", "o-d", in: 60),
        ])
        #expect(groups.map(\.identifier) == [id("o-a"), id("o-d"), id("o-c")], "by time, then by identifier")
        #expect(groups[0].members.map(\.occurrenceID) == ["o-a", "o-b"], "both occurrences act together")
        #expect(groups[0].members.allSatisfy { $0.taskID == "t-1" })
    }

    @Test func schedulesTheUpcomingAlertsOnce() {
        let alerts = listing(upcoming: [alert("t-1", "o-1", in: 600), alert("t-2", "o-2", in: 1200)])
        let first = planner.plan(alerts: alerts, current: .init(), now: now)
        #expect(first.post.map(\.group.identifier) == [id("o-1"), id("o-2")])
        #expect(first.post.map(\.fireAt) == [now.addingTimeInterval(600), now.addingTimeInterval(1200)])
        #expect(first.ledger.deliveries.map(\.state) == [.scheduled, .scheduled])
        #expect(first.nextCheck == now.addingTimeInterval(570), "30 s before the next alert")

        // With the requests pending and the ledger kept, nothing is posted
        // again: a reconcile after a restart of the app or of the core.
        let again = planner.plan(
            alerts: alerts, current: .init(pending: [id("o-1"), id("o-2")], ledger: first.ledger), now: now)
        #expect(again.post.isEmpty)
        #expect(again.withdrawPending.isEmpty)
        #expect(again.ledger == first.ledger)

        // A request the system lost is handed over again.
        let lost = planner.plan(alerts: alerts, current: .init(pending: [id("o-2")], ledger: first.ledger), now: now)
        #expect(lost.post.map(\.group.identifier) == [id("o-1")])
    }

    @Test func aChangedTimeOrTitleReplacesTheRequest() {
        let before = planner.plan(
            alerts: listing(upcoming: [alert("t-1", "o-1", in: 600)]), current: .init(), now: now)
        let current = ReminderPlanner.Current(pending: [id("o-1")], ledger: before.ledger)
        // A snooze keeps the occurrence and moves its time.
        let snoozed = planner.plan(
            alerts: listing(upcoming: [alert("t-1", "o-1", in: 3600)]), current: current, now: now)
        #expect(snoozed.post.map(\.fireAt) == [now.addingTimeInterval(3600)])
        #expect(snoozed.post.map(\.group.identifier) == [id("o-1")], "the same identifier, so the request is replaced")
        #expect(snoozed.ledger.deliveries.map(\.at) == [now.addingTimeInterval(3600)])
        let renamed = planner.plan(
            alerts: listing(upcoming: [alert("t-1", "o-1", in: 600, title: "Renamed")]), current: current, now: now)
        #expect(renamed.post.map(\.group.title) == ["Renamed"])
    }

    @Test func withdrawsWhatTheListingNoLongerHolds() {
        let before = planner.plan(
            alerts: listing(upcoming: [alert("t-1", "o-1", in: 600), alert("t-2", "o-2", in: 900)]), current: .init(),
            now: now)
        // The first task was completed, the second got a new time and so a
        // new generation; a banner of a closed alert is still on screen.
        let plan = planner.plan(
            alerts: listing(upcoming: [alert("t-2", "o-3", in: 1800, generation: 2)]),
            current: .init(
                pending: [id("o-1"), id("o-2"), "task.other"], delivered: [id("o-0"), "task.other"],
                ledger: before.ledger),
            now: now)
        #expect(plan.withdrawPending == [id("o-1"), id("o-2")])
        #expect(plan.withdrawDelivered == [id("o-0")])
        #expect(plan.post.map(\.group.identifier) == [id("o-3", 2)])
        #expect(plan.ledger.deliveries.map(\.id) == [id("o-3", 2)], "a withdrawn request keeps no record")
    }

    @Test func theHorizonIsCountedAcrossAllReminders() {
        var small = planner
        small.capacity = 3
        let upcoming = (1...5).map { alert("t-\($0)", "o-\($0)", in: TimeInterval($0) * 600) }
        let plan = small.plan(alerts: listing(upcoming: upcoming), current: .init(), now: now)
        #expect(plan.post.map(\.group.identifier) == [id("o-1"), id("o-2"), id("o-3")], "the soonest three")
        // After the first fired and was answered, the next one moves in.
        let later = now.addingTimeInterval(700)
        let rest = IPC.ListAlertsResult(at: Timestamp(later), upcoming: Array(upcoming.dropFirst()))
        let next = small.plan(
            alerts: rest, current: .init(pending: [id("o-2"), id("o-3")], ledger: plan.ledger), now: later)
        #expect(next.post.map(\.group.identifier) == [id("o-4")])
        #expect(ReminderPlanner().capacity < 64, "below the pending limit of the system, with a margin")
    }

    @Test func aDeliveredAlertStaysAndIsNotShownAgain() {
        let scheduled = planner.plan(
            alerts: listing(upcoming: [alert("t-1", "o-1", in: 60)]), current: .init(), now: now)
        // Its time came: the listing has it as due, the banner is on screen.
        let later = now.addingTimeInterval(120)
        let due = IPC.ListAlertsResult(at: Timestamp(later), due: [alert("t-1", "o-1", in: 60)])
        let plan = planner.plan(
            alerts: due, current: .init(delivered: [id("o-1")], ledger: scheduled.ledger), now: later)
        #expect(plan.post.isEmpty)
        #expect(plan.summary == nil)
        #expect(plan.withdrawDelivered.isEmpty, "an unanswered alert keeps its banner")
        #expect(plan.ledger.deliveries.map(\.state) == [.attempted])
        // The same after the person cleared the banner without acting, and
        // after a relaunch: the ledger says it was shown.
        let cleared = planner.plan(alerts: due, current: .init(ledger: plan.ledger), now: later)
        #expect(cleared.post.isEmpty && cleared.summary == nil)
    }

    /// While the listing was read, the alert fired: it is still listed as
    /// upcoming, no longer pending, and must not be posted a second time.
    @Test func anAlertThatFiresDuringTheReconcileIsNotPostedTwice() {
        let alerts = listing(upcoming: [alert("t-1", "o-1", in: 1)])
        let scheduled = planner.plan(alerts: alerts, current: .init(), now: now)
        let moment = now.addingTimeInterval(1.5)
        let plan = planner.plan(
            alerts: alerts, current: .init(delivered: [id("o-1")], ledger: scheduled.ledger), now: moment)
        #expect(plan.post.isEmpty)
        #expect(plan.withdrawDelivered.isEmpty)
        #expect(plan.nextCheck == moment.addingTimeInterval(2), "soon again, to record it")
    }

    @Test func missedAlertsAreShownAtOnceOnePerTask() {
        // Three tasks came due while nothing could schedule them; one has
        // two missed occurrences.
        let due = [
            alert("t-1", "o-1", in: -3600), alert("t-1", "o-2", in: -60), alert("t-2", "o-3", in: -120),
            alert("t-3", "o-4", in: -30),
        ]
        let plan = planner.plan(alerts: listing(due: due), current: .init(), now: now)
        #expect(plan.summary == nil)
        #expect(plan.post.map(\.fireAt) == [nil, nil, nil], "at once")
        #expect(plan.post.map(\.group.identifier) == [id("o-4"), id("o-2"), id("o-3")], "the latest first")
        let merged = plan.post[1].group
        #expect(merged.members.map(\.occurrenceID) == ["o-2", "o-1"], "one alert acts on both occurrences")
        #expect(Set(plan.ledger.deliveries.map(\.id)) == [id("o-1"), id("o-2"), id("o-3"), id("o-4")])
        // The next reconcile announces none of them again.
        let again = planner.plan(
            alerts: listing(due: due),
            current: .init(delivered: Set(plan.post.map(\.group.identifier)), ledger: plan.ledger),
            now: now)
        #expect(again.post.isEmpty && again.summary == nil && again.withdrawDelivered.isEmpty)
    }

    @Test func manyMissedAlertsBecomeOneSummary() {
        let due = (1...40).map { alert("t-\($0)", "o-\($0)", in: -TimeInterval($0) * 60) }
        let plan = planner.plan(alerts: listing(due: due), current: .init(), now: now)
        #expect(plan.post.isEmpty, "no flood of banners after a long absence")
        #expect(plan.summary == .init(count: 40, titles: ["Task t-1", "Task t-2", "Task t-3"]))
        #expect(plan.ledger.deliveries.count == 40)
        let again = planner.plan(
            alerts: listing(due: due), current: .init(delivered: [AlertIdentifier.summary], ledger: plan.ledger),
            now: now)
        #expect(again.summary == nil)
        #expect(again.withdrawDelivered.isEmpty, "the summary stays while alerts are due")
        let answered = planner.plan(
            alerts: listing(), current: .init(delivered: [AlertIdentifier.summary], ledger: plan.ledger), now: now)
        #expect(answered.withdrawDelivered == [AlertIdentifier.summary])
    }

    /// The person answered a banner and the command still waits in the
    /// outbox: the listing has the alert as due, and it is not shown again.
    /// When the core refuses the command, the store forgets the record and
    /// the alert comes back at once.
    @Test func aRefusedActionBringsTheAlertBack() {
        let due = [alert("t-1", "o-1", in: -60)]
        let shown = DeliveryLedger(deliveries: [
            .init(id: id("o-1"), at: now.addingTimeInterval(-60), signature: "s", state: .attempted, members: ["o-1"])
        ])
        let waiting = planner.plan(
            alerts: listing(due: due), current: .init(ledger: shown, answered: ["o-1"]), now: now)
        #expect(waiting.post.isEmpty)
        #expect(waiting.ledger.deliveries.map(\.id) == [id("o-1")])
        // Never shown and answered all the same, as after a lost state file.
        let unknown = planner.plan(alerts: listing(due: due), current: .init(answered: ["o-1"]), now: now)
        #expect(unknown.post.isEmpty)

        var forgotten = waiting.ledger
        forgotten.forget(occurrence: "o-1")
        #expect(forgotten.isEmpty)
        let back = planner.plan(alerts: listing(due: due), current: .init(ledger: forgotten), now: now)
        #expect(back.post.map(\.group.identifier) == [id("o-1")])
        #expect(back.post.map(\.fireAt) == [nil])
    }

    /// Two occurrences of a task alerted together; the first was answered
    /// alone, say through another channel. The rest has another identifier
    /// and was shown all the same.
    @Test func aGroupThatLosesItsFirstMemberIsNotShownAgain() {
        let both = [alert("t-1", "o-a", in: 60), alert("t-1", "o-b", in: 60)]
        let scheduled = planner.plan(alerts: listing(upcoming: both), current: .init(), now: now)
        #expect(scheduled.ledger.deliveries.map(\.members) == [["o-a", "o-b"]])
        let later = now.addingTimeInterval(120)
        let rest = IPC.ListAlertsResult(at: Timestamp(later), due: [alert("t-1", "o-b", in: 60)])
        let plan = planner.plan(
            alerts: rest, current: .init(delivered: [id("o-a")], ledger: scheduled.ledger), now: later)
        #expect(plan.post.isEmpty && plan.summary == nil)
        #expect(plan.withdrawDelivered.isEmpty, "the banner still stands for the occurrence that is left")
        #expect(plan.ledger.deliveries.contains { $0.id == id("o-b") && $0.state == .attempted })
        // A record without members, from an earlier build, still matches by
        // its identifier.
        let old = DeliveryLedger(deliveries: [
            .init(id: id("o-b"), at: now.addingTimeInterval(60), signature: "s", state: .attempted)
        ])
        #expect(planner.plan(alerts: rest, current: .init(ledger: old), now: later).post.isEmpty)
    }

    /// A listing that holds only the latest due alerts must not take the
    /// banners of the earlier ones off the screen.
    @Test func aCutDueListingKeepsTheBannersItDoesNotName() {
        var cut = listing(due: [alert("t-1", "o-1", in: -60)])
        cut.dueMore = true
        let ledger = DeliveryLedger(deliveries: [
            .init(id: id("o-1"), at: now.addingTimeInterval(-60), signature: "s", state: .attempted, members: ["o-1"])
        ])
        let plan = planner.plan(
            alerts: cut, current: .init(delivered: [id("o-1"), id("o-old")], ledger: ledger), now: now)
        #expect(plan.withdrawDelivered.isEmpty)
        cut.dueMore = false
        let whole = planner.plan(
            alerts: cut, current: .init(delivered: [id("o-1"), id("o-old")], ledger: ledger), now: now)
        #expect(whole.withdrawDelivered == [id("o-old")])
    }

    /// While a summary is on screen, a further missed alert renews it, and
    /// the new one counts every task that is still due.
    @Test func aSecondSummaryCountsEveryTaskStillDue() {
        let due = (1...5).map { alert("t-\($0)", "o-\($0)", in: -TimeInterval($0) * 600) }
        let first = planner.plan(alerts: listing(due: due), current: .init(), now: now)
        #expect(first.summary?.count == 5)
        let more = [alert("t-6", "o-6", in: -5)] + due
        let second = planner.plan(
            alerts: listing(due: more), current: .init(delivered: [AlertIdentifier.summary], ledger: first.ledger),
            now: now)
        #expect(second.post.isEmpty, "no single banner beside the summary")
        #expect(second.summary == .init(count: 6, titles: ["Task t-6", "Task t-1", "Task t-2"]))
    }

    /// A completion waits in the outbox: the task's requests go at once,
    /// before the core has answered.
    @Test func aTaskThatIsLeavingHasNoRequests() {
        let alerts = listing(due: [alert("t-1", "o-1", in: -60)], upcoming: [alert("t-1", "o-2", in: 600)])
        let before = planner.plan(alerts: alerts, current: .init(), now: now)
        let plan = planner.plan(
            alerts: alerts,
            current: .init(pending: [id("o-2")], delivered: [id("o-1")], ledger: before.ledger, leaving: ["t-1"]),
            now: now)
        #expect(plan.post.isEmpty)
        #expect(plan.withdrawPending == [id("o-2")])
        #expect(plan.withdrawDelivered == [id("o-1")])
    }

    @Test func withoutPermissionNothingIsScheduledOrCountedAsShown() {
        let scheduled = planner.plan(
            alerts: listing(upcoming: [alert("t-1", "o-1", in: 60), alert("t-2", "o-2", in: 600)]), current: .init(),
            now: now)
        // The permission was taken away, and the first alert's time passed.
        let later = now.addingTimeInterval(120)
        let alerts = IPC.ListAlertsResult(
            at: Timestamp(later), due: [alert("t-1", "o-1", in: 60)], upcoming: [alert("t-2", "o-2", in: 600)])
        let denied = planner.plan(
            alerts: alerts, current: .init(pending: [id("o-2")], ledger: scheduled.ledger, allowed: false), now: later)
        #expect(denied.post.isEmpty && denied.summary == nil)
        #expect(denied.withdrawPending == [id("o-2")], "a queued request is not a delivery")
        #expect(denied.ledger.isEmpty)
        #expect(denied.nextCheck != nil, "the lists in the app still follow the alerts")
        // Allowed again: the alert that could not be shown is missed, and
        // the upcoming one is scheduled.
        let allowed = planner.plan(alerts: alerts, current: .init(ledger: denied.ledger), now: later)
        #expect(allowed.post.map(\.group.identifier) == [id("o-2"), id("o-1")])
        #expect(allowed.post.map(\.fireAt) == [now.addingTimeInterval(600), nil])
    }

    /// A backup from before an alert was answered is restored: the alert
    /// is open again under the same name, and the ledger remembers that it
    /// was shown, also when a snooze moved it in between.
    @Test func aRestoredAlertIsNotShownTwice() {
        let scheduled = planner.plan(
            alerts: listing(upcoming: [alert("t-1", "o-1", in: 60)]), current: .init(), now: now)
        let fired = now.addingTimeInterval(120)
        let shown = planner.plan(
            alerts: IPC.ListAlertsResult(at: Timestamp(fired), due: [alert("t-1", "o-1", in: 60)]),
            current: .init(ledger: scheduled.ledger), now: fired)
        // Snoozed for an hour, shown again, acknowledged: the listing is
        // empty, and the ledger keeps both showings.
        let snoozed = planner.plan(
            alerts: IPC.ListAlertsResult(at: Timestamp(fired), upcoming: [alert("t-1", "o-1", in: 3720)]),
            current: .init(ledger: shown.ledger), now: fired)
        let later = now.addingTimeInterval(4000)
        let again = planner.plan(
            alerts: IPC.ListAlertsResult(at: Timestamp(later), due: [alert("t-1", "o-1", in: 3720)]),
            current: .init(ledger: snoozed.ledger), now: later)
        let closed = planner.plan(
            alerts: IPC.ListAlertsResult(at: Timestamp(later)), current: .init(ledger: again.ledger), now: later)
        #expect(closed.ledger.deliveries.map(\.at) == [now.addingTimeInterval(60), now.addingTimeInterval(3720)])

        // The restore brings the alert back as it was before the snooze.
        let restored = planner.plan(
            alerts: IPC.ListAlertsResult(at: Timestamp(later), due: [alert("t-1", "o-1", in: 60)]),
            current: .init(ledger: closed.ledger), now: later)
        #expect(restored.post.isEmpty && restored.summary == nil, "nothing fires twice")

        // After the retention time the record is gone.
        let longAfter = now.addingTimeInterval(planner.retention + 4000)
        let old = planner.plan(
            alerts: IPC.ListAlertsResult(at: Timestamp(longAfter)), current: .init(ledger: closed.ledger),
            now: longAfter)
        #expect(old.ledger.isEmpty)
    }

    @Test func theNextCheckFollowsTheAlerts() {
        #expect(planner.plan(alerts: listing(), current: .init(), now: now).nextCheck == nil)
        let soon = planner.plan(alerts: listing(upcoming: [alert("t-1", "o-1", in: 10)]), current: .init(), now: now)
        #expect(soon.nextCheck == now.addingTimeInterval(12), "inside the last 30 s: just after the alert")
        let far = planner.plan(alerts: listing(upcoming: [alert("t-1", "o-1", in: 86_400)]), current: .init(), now: now)
        #expect(far.nextCheck == now.addingTimeInterval(86_370))
    }
}
