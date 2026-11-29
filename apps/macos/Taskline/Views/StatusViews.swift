import SwiftUI
import TasklineKit

/// The connection status above a list. It sits in the content layer: a
/// tinted line, not glass (docs/ux.md §2).
///
/// Its text, and a notice's, wraps without fixedSize. Above the list it is
/// outside any scroll view, so its height, which follows the width, would
/// become the list column's minimum height; the split view then changed
/// that minimum on every layout pass while the banner appeared, until AppKit
/// raised an exception and the app ended (#68, #78). The column therefore
/// takes its height from the split view, not from this text (columnHeight).
struct StatusBanner: View {
    let status: CoreStatus

    // PROBE (#78, reverted before review): which part of the banner makes
    // the split view loop.
    private var probe: String { ProcessInfo.processInfo.environment["TASKLINE_PROBE_BANNER"] ?? "" }

    var body: some View {
        switch probe {
        case "none":
            EmptyView()
        case "text":
            Text(verbatim: "Reconnecting").frame(maxWidth: .infinity, alignment: .leading)
        case "fixedHeight":
            banner.frame(height: 64).clipped()
        case "lineLimit":
            banner.lineLimit(1)
        default:
            banner
        }
    }

    private var banner: some View {
        HStack(alignment: probe == "center" ? .center : .firstTextBaseline, spacing: 8) {
            Group {
                if status.inProgress, probe != "noSpinner" {
                    ProgressView().controlSize(.small)
                } else {
                    Image(systemName: status.symbol).foregroundStyle(.orange)
                }
            }
            .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 2) {
                Text(status.title).font(.callout.weight(.semibold))
                Text(status.detail).font(.callout)
            }
            .help(status.reason ?? "")
            Spacer(minLength: 8)
            if let secondary = status.secondaryAction {
                StatusActionButton(action: secondary).buttonStyle(.link)
            }
            if let action = status.action {
                StatusActionButton(action: action)
            }
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.orange.opacity(0.08), in: .rect(cornerRadius: 8))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("core.status")
    }
}

/// The button of a status's recovery action.
struct StatusActionButton: View {
    let action: CoreStatus.Action
    var controlSize: ControlSize = .small
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        Button {
            switch action {
            case .tryAgain: store.reconnect()
            case .restartCore: store.replaceIncompatibleCore()
            case .showLog: model.revealCoreLog()
            }
        } label: {
            Text(action.title)
        }
        .controlSize(controlSize)
        .help(Text(action.help))
        .accessibilityIdentifier("core.status.\(action)")
    }
}

/// The notices about changes the core did not apply.
struct NoticeList: View {
    @Environment(TaskStore.self) private var store

    var body: some View {
        ForEach(store.notices) { notice in
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Image(systemName: "info.circle").foregroundStyle(.secondary).accessibilityHidden(true)
                Text(notice.kind.message).font(.callout)
                    .help(notice.kind.reason ?? "")
                Spacer(minLength: 8)
                Button {
                    store.dismiss(notice)
                } label: {
                    Image(systemName: "xmark")
                }
                .buttonStyle(.borderless)
                .controlSize(.small)
                .accessibilityLabel(Text("Dismiss"))
                .help(Text("Dismiss"))
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 6)
            .background(.quaternary.opacity(0.5), in: .rect(cornerRadius: 8))
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("notice")
        }
    }
}
