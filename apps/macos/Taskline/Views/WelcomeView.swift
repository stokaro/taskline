import AppKit
import SwiftUI
import TasklineKit

/// The first-launch window: what Taskline does, that the data stays on
/// this Mac, a capture field and where the menu bar item is
/// (docs/ux.md §7). Nothing is required to create the first task.
struct WelcomeView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.openWindow) private var openWindow
    @Environment(\.dismissWindow) private var dismissWindow

    var body: some View {
        VStack(spacing: 0) {
            ScrollView { introduction.padding(28) }
            Divider()
            footer.padding(.horizontal, 28).padding(.vertical, 14)
        }
        .frame(width: 480, height: WindowViewport.height(ideal: 640))
        .hostingViewLabel(String(localized: "Welcome to Taskline"))
        .onAppear {
            store.setVisible(.welcome, true)
            Metrics.coldStart("window")
        }
        .onChange(of: store.hasLoaded, initial: true) { _, loaded in
            if loaded { Metrics.coldStart("list") }
        }
        .onDisappear {
            store.setVisible(.welcome, false)
            store.welcomeShown = true
        }
    }

    private var introduction: some View {
        VStack(alignment: .leading, spacing: 20) {
            HStack(spacing: 14) {
                Image(nsImage: NSApp.applicationIconImage)
                    .resizable()
                    .frame(width: 56, height: 56)
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 2) {
                    Text("Welcome to Taskline")
                        .font(.title.weight(.semibold))
                        .accessibilityAddTraits(.isHeader)
                    Text("Capture a thought, see what is next, finish it.")
                }
            }

            VStack(alignment: .leading, spacing: 14) {
                point(
                    symbol: "lock.laptopcomputer",
                    title: "Your tasks stay on this Mac",
                    detail: "Taskline needs no account and no network connection.")
                point(
                    symbol: "menubar.arrow.up.rectangle",
                    title: "Taskline is in the menu bar",
                    detail: """
                        Click the checklist icon at the top of the screen to capture or complete a task from any \
                        app. If the menu bar hides it, open Taskline from the Dock or Spotlight.
                        """)
            }

            VStack(alignment: .leading, spacing: 6) {
                Text("Try it: capture your first task.")
                    .font(.headline)
                CaptureField(surface: .welcome)
            }

            VStack(alignment: .leading, spacing: 6) {
                Text("Capture from any app with a shortcut.")
                    .font(.headline)
                GlobalShortcutSetting(kind: .quickCapture)
            }

            VStack(alignment: .leading, spacing: 6) {
                Text("Switch to a group or a task from any app.")
                    .font(.headline)
                GlobalShortcutSetting(kind: .openQuickly)
            }

        }.frame(maxWidth: .infinity, alignment: .leading)
    }

    private var footer: some View {
        HStack {
            Spacer()
            Button {
                store.welcomeShown = true
                openWindow(id: AppModel.mainWindow)
                dismissWindow(id: AppModel.welcomeWindow)
                NSApp.activate()
            } label: {
                Text("Get Started").padding(.horizontal, 8)
            }
            .buttonStyle(.glassProminent)
            .controlSize(.large)
            .accessibilityIdentifier("welcome.start")
        }
    }

    private func point(symbol: String, title: LocalizedStringResource, detail: LocalizedStringResource) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 12) {
            Image(systemName: symbol)
                .font(.title3)
                .foregroundStyle(.tint)
                .frame(width: 28)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 2) {
                Text(title).font(.body.weight(.semibold))
                Text(detail).fixedSize(horizontal: false, vertical: true)
            }
        }
        .accessibilityElement(children: .combine)
    }
}
