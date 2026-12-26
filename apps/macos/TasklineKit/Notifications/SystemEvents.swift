import Foundation

/// Observes notifications of the system, such as a wake or a change of the
/// time zone, and reports each by name on the main actor. The app names the
/// centers and the notifications; tests post them to centers of their own.
@MainActor
public final class SystemEvents {
    private var observers: [(center: NotificationCenter, token: any NSObjectProtocol)] = []

    public init(
        _ events: [(center: NotificationCenter, name: Notification.Name)],
        onEvent: @escaping @MainActor (Notification.Name) -> Void
    ) {
        for event in events {
            let name = event.name
            // The system posts these on the main thread, where the handler
            // runs at once; one posted elsewhere is handed over.
            let token = event.center.addObserver(forName: name, object: nil, queue: nil) { _ in
                if Thread.isMainThread {
                    MainActor.assumeIsolated { onEvent(name) }
                } else {
                    Task { @MainActor in onEvent(name) }
                }
            }
            observers.append((event.center, token))
        }
    }

    /// Stops observing.
    public func stop() {
        for observer in observers { observer.center.removeObserver(observer.token) }
        observers = []
    }
}
