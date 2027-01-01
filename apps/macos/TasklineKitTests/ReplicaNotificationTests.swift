import Foundation
import Synchronization
import Testing

@testable import TasklineKit

extension NotificationAdapterTests {
    @Test func missingReplicaWithdrawsRequestsWithoutAStoreListing() async {
        let id = AlertIdentifier.of(ref("a", "first"))
        let banner = AlertIdentifier.of(ref("b", "second"))
        center.state.withLock {
            $0.pending = [id, "unrelated"]
            $0.delivered = [banner, AlertIdentifier.summary, "other"]
        }
        source.alerts = nil
        await adapter().withdrawReplicaAlerts()
        #expect(center.state.withLock { $0.pending } == ["unrelated"])
        #expect(center.state.withLock { $0.delivered } == ["other"])
    }

    @Test func revocationInterruptsInflightBatch() async {
        let adapter = adapter()
        source.alerts = .init(at: Timestamp(now), upcoming: [alert("a", "first", in: 60), alert("b", "next", in: 90)])
        center.state.withLock { state in
            state.beforeSchedule = { [source] in
                source.deliverySuspended = true
                source.alerts = nil
            }
        }
        await adapter.reconcile()
        #expect(center.state.withLock { $0.scheduled.count } == 1)
        #expect(center.state.withLock { $0.pending.isEmpty })
        #expect(source.deliveryLedger.deliveries.isEmpty)
    }
}
