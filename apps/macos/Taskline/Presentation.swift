import Foundation
import TasklineKit

/// What the app says about the connection to the core: a small, specific
/// status with at most one recovery action and a way to the log
/// (docs/ux.md §1, "State is visible and honest").
struct CoreStatus {
    enum Action {
        case tryAgain, restartCore, showLog
    }

    var symbol: String
    var title: LocalizedStringResource
    var detail: LocalizedStringResource
    /// The underlying reason, for the help tag. Never shown on its own.
    var reason: String?
    var action: Action?
    var secondaryAction: Action?
    /// Whether the app is working on it by itself.
    var inProgress = false
}

extension TaskStore {
    /// The status to show, or nil when the list is current.
    var coreStatus: CoreStatus? {
        switch connection {
        case .connected:
            return nil
        case .connecting:
            return hasLoaded ? reconnecting : nil
        case .unavailable(nil, _):
            return reconnecting
        case .unavailable(let failure?, _):
            return status(for: failure)
        }
    }

    private var reconnecting: CoreStatus {
        CoreStatus(
            symbol: "arrow.trianglehead.2.clockwise",
            title: "Reconnecting to the Taskline core…",
            detail: staleDetail,
            inProgress: true)
    }

    /// What the list shows while the core is away.
    private var staleDetail: LocalizedStringResource {
        if let lastSynced {
            let time = lastSynced.formatted(date: .omitted, time: .shortened)
            return "Showing the list as of \(time). Changes you make are saved when the core is back."
        }
        return "Changes you make are saved when the core is back."
    }

    private func status(for failure: LaunchFailure) -> CoreStatus {
        switch failure {
        case .incompatible:
            CoreStatus(
                symbol: "exclamationmark.arrow.trianglehead.2.clockwise.rotate.90",
                title: "Another version of the Taskline core is running",
                detail: "Your tasks are safe. Changes wait until the core restarts with this version of Taskline.",
                action: .restartCore)
        case .helperMissing:
            CoreStatus(
                symbol: "exclamationmark.triangle",
                title: "This copy of Taskline is damaged",
                detail: "Its core is missing. Your tasks are safe; install Taskline again to use them.",
                action: .tryAgain)
        case .helperKeepsExiting:
            CoreStatus(
                symbol: "exclamationmark.triangle",
                title: "The Taskline core keeps stopping",
                detail: "Your tasks are safe. The core log may say why.",
                action: .tryAgain,
                secondaryAction: .showLog)
        case .insecure(let path):
            CoreStatus(
                symbol: "lock.trianglebadge.exclamationmark",
                title: "Taskline cannot use its runtime folder",
                detail: "Another user can change \(path), so Taskline does not connect to it. Your tasks are safe.",
                action: .tryAgain)
        case .runtimePathTooLong(let path):
            CoreStatus(
                symbol: "exclamationmark.triangle",
                title: "The runtime path is too long",
                detail: "The runtime path is too long; set TASKLINE_RUNTIME_DIR to a shorter directory.",
                reason: path,
                action: .tryAgain)
        case .misconfigured(let failure):
            CoreStatus(
                symbol: "exclamationmark.triangle",
                title: "Taskline cannot find its data folder",
                detail: failure.explanation)
        case .handoffTimedOut:
            CoreStatus(
                symbol: "arrow.trianglehead.2.clockwise",
                title: "The Taskline core is still updating",
                detail: "It may be upgrading your database. Your tasks are safe, and Taskline keeps checking.",
                inProgress: true)
        case .startTimedOut:
            CoreStatus(
                symbol: "clock.badge.exclamationmark",
                title: "The Taskline core did not start in time",
                detail: "Your tasks are safe, and Taskline keeps trying. The core log may say why.",
                action: .tryAgain,
                secondaryAction: .showLog)
        case .unavailable(let reason):
            CoreStatus(
                symbol: "exclamationmark.triangle",
                title: "The Taskline core is unavailable",
                detail: "Your tasks are safe, and Taskline keeps trying.",
                reason: reason,
                action: .tryAgain)
        }
    }
}

extension CoreStatus.Action {
    var title: LocalizedStringResource {
        switch self {
        case .tryAgain: "Try Again"
        case .restartCore: "Restart Core"
        case .showLog: "Show Log"
        }
    }

    var help: LocalizedStringResource {
        switch self {
        case .tryAgain: "Connect to the Taskline core again"
        case .restartCore: "Stop the running core so that this version of Taskline can start its own"
        case .showLog: "Show the core log in the Finder"
        }
    }
}

extension TaskStore.Notice.Kind {
    var message: LocalizedStringResource {
        switch self {
        case .captureRefused(let title):
            "“\(title)” was not saved because the core refused it. Its text is back in the capture field."
        case .changedElsewhere(let title):
            "“\(title)” changed somewhere else, so your change was not applied. The list shows its current state."
        case .cannotUndo(let title):
            "“\(title)” changed somewhere else since, so Undo was not applied. Nothing was overwritten."
        case .gone(let title):
            "“\(title)” no longer exists."
        case .refused(let title, _):
            "Taskline could not change “\(title)”. The list shows its current state."
        case .deadlineNeedsChoice(let title):
            """
            The deadline of “\(title)” was not saved, because the clocks change at that time in its time zone. \
            Choose the time in the inspector.
            """
        case .stateUnreadable(let file):
            """
            Taskline could not read its saved drafts and queued changes, so it started without them. \
            The file was kept as “\(file)”.
            """
        case .changesUnreadable(let file):
            """
            Some queued changes were saved by another version of Taskline and cannot be sent by this one. \
            A copy of the file was kept as “\(file)”.
            """
        case .saveFailed:
            "Taskline could not save your drafts and queued changes. They are kept while Taskline runs."
        }
    }

    var reason: String? {
        switch self {
        case .refused(_, let message), .saveFailed(let message): message
        default: nil
        }
    }
}

extension CorePaths.Failure {
    /// What is wrong and how to fix it, in one or two sentences.
    var explanation: LocalizedStringResource {
        switch self {
        case .notAbsolute(let variable, let value):
            """
            \(variable) is “\(value)”, which is not an absolute path. Set it to a path that starts with “/”, \
            or remove it, and open Taskline again. Until then nothing can be saved.
            """
        case .noHome:
            """
            HOME is not set, so Taskline cannot find your data folder. Open Taskline from the Finder or the Dock \
            instead. Until then nothing can be saved.
            """
        case .missingReplica:
            "The server cache is missing. Choose an available workspace in Settings, then reopen Taskline."
        case .noStoreForIdentity(let bundleID):
            """
            This copy of Taskline runs under the identifier “\(bundleID)”, not the app’s own, and TASKLINE_DATA_DIR \
            names no data folder, so it does not open your tasks. Open Taskline from the Applications folder \
            instead. Until then nothing can be saved.
            """
        }
    }
}

extension TaskList {
    /// The one sentence an empty list says about itself (docs/ux.md §7).
    var emptyMessage: LocalizedStringResource {
        switch self {
        case .filter(let filter): filter.emptyMessage
        case .group: "Tasks you add to this group appear here."
        case .shelf(let shelf): shelf.emptyMessage
        }
    }

    var emptyTitle: LocalizedStringResource {
        switch self {
        case .filter(let filter): filter.emptyTitle
        case .group: "No Tasks in This Group"
        case .shelf(let shelf): shelf.emptyTitle
        }
    }

    var symbol: String {
        switch self {
        case .filter(let filter): filter.symbol
        case .group: "folder"
        case .shelf(let shelf): shelf.symbol
        }
    }
}

extension Shelf {
    var title: LocalizedStringResource {
        switch self {
        case .snoozed: LocalizedStringResource("shelf.snoozed", defaultValue: "Snoozed", comment: "A list's name.")
        case .completed:
            LocalizedStringResource("shelf.completed", defaultValue: "Completed", comment: "A list's name.")
        case .archived: LocalizedStringResource("shelf.archived", defaultValue: "Archived", comment: "A list's name.")
        case .deleted: "Recently Deleted"
        }
    }

    var symbol: String {
        switch self {
        case .snoozed: "moon.zzz"
        case .completed: "checkmark.circle"
        case .archived: "archivebox"
        case .deleted: "trash"
        }
    }

    var emptyTitle: LocalizedStringResource {
        switch self {
        case .snoozed: "Nothing Snoozed"
        case .completed: "Nothing Completed"
        case .archived: "Nothing Archived"
        case .deleted: "Nothing Deleted"
        }
    }

    var emptyMessage: LocalizedStringResource {
        switch self {
        case .snoozed: "Tasks you snooze appear here until the snooze ends."
        case .completed: "Tasks you complete appear here."
        case .archived: "Tasks you archive appear here, out of the other lists."
        case .deleted: "Deleted tasks stay here for 30 days before they are removed."
        }
    }

    /// The command that brings a task of the list back.
    var bringBackTitle: LocalizedStringResource {
        switch self {
        case .snoozed: "End Snooze"
        case .completed: "Reopen Task"
        case .archived: "Unarchive Task"
        case .deleted: "Restore Task"
        }
    }
}

extension TaskFilter {
    var title: LocalizedStringResource {
        switch self {
        case .next: "Next"
        case .inbox: "Inbox"
        case .all: "All Tasks"
        // The status has the key "Waiting"; the list's name reads
        // differently in Russian.
        case .waiting: LocalizedStringResource("filter.waiting", defaultValue: "Waiting", comment: "A list's name.")
        }
    }

    var symbol: String {
        switch self {
        case .next: "star"
        case .inbox: "tray"
        case .all: "tray.full"
        case .waiting: "hourglass"
        }
    }

    /// The one sentence an empty list says about itself (docs/ux.md §7).
    var emptyMessage: LocalizedStringResource {
        switch self {
        case .next: "Pinned, due and urgent tasks appear here."
        case .inbox: "Tasks in no group appear here."
        case .all: "Tasks you capture appear here."
        case .waiting: "Tasks waiting for something or someone appear here."
        }
    }

    var emptyTitle: LocalizedStringResource {
        switch self {
        case .next: "Nothing Next"
        case .inbox: "Inbox Is Empty"
        case .all: "No Tasks"
        case .waiting: "Nothing Waiting"
        }
    }
}
