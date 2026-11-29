import AppIntents

/// The phrases that run the intents without setting them up (Siri,
/// Spotlight); their Russian forms are in AppShortcuts.xcstrings.
struct TasklineShortcuts: AppShortcutsProvider {
    static var appShortcuts: [AppShortcut] {
        AppShortcut(
            intent: CaptureTaskIntent(),
            phrases: ["Capture a task in \(.applicationName)", "Add a task to \(.applicationName)"],
            shortTitle: "Capture Task", systemImageName: "plus.circle")
        AppShortcut(
            intent: CompleteTaskIntent(),
            phrases: ["Complete a task in \(.applicationName)"],
            shortTitle: "Complete Task", systemImageName: "checkmark.circle")
        AppShortcut(
            intent: ParkContextIntent(),
            phrases: ["Park my context in \(.applicationName)", "Park the current context in \(.applicationName)"],
            shortTitle: "Park Context", systemImageName: "parkingsign.circle")
        AppShortcut(
            intent: ResumeContextIntent(),
            phrases: ["Resume a context in \(.applicationName)", "Switch context in \(.applicationName)"],
            shortTitle: "Resume Context", systemImageName: "arrow.uturn.forward.circle")
    }
}
