import Foundation
import Synchronization
import Testing

@testable import TasklineKit

@Suite("Capture drafts")
struct CaptureDraftTests {
    /// Dropped text fills an empty title with its first line and puts the
    /// rest in the details.
    @Test func droppedTextFillsAnEmptyTitle() {
        var draft = Draft()
        draft.add(.text("  Call the bank \nAbout the card.\nBefore Friday."))
        #expect(draft.text == "Call the bank")
        #expect(draft.details == "About the card.\nBefore Friday.")
    }

    /// With a title typed, or a first line too long for a title, all of the
    /// text goes to the details.
    @Test func droppedTextJoinsTheDetailsOtherwise() {
        var typed = Draft(text: "Call the bank")
        typed.add(.text("About the card."))
        typed.add(.text("Before Friday."))
        #expect(typed.text == "Call the bank")
        #expect(typed.details == "About the card.\nBefore Friday.")

        var long = Draft()
        let line = String(repeating: "a", count: TitleCheck.maxLength + 1)
        long.add(.text(line))
        #expect(long.text.isEmpty)
        #expect(long.details == line)

        var blank = Draft(text: "Keep")
        blank.add(.text(" \n "))
        #expect(blank == Draft(text: "Keep", key: blank.key))
    }

    /// A URL goes to the details on a line of its own, once.
    @Test func aDroppedURLGoesToTheDetailsOnce() throws {
        let url = try #require(URL(string: "https://example.com/tickets/42"))
        var draft = Draft(text: "Answer the ticket")
        draft.add(.url(url))
        draft.add(.url(url))
        #expect(draft.text == "Answer the ticket")
        #expect(draft.details == "https://example.com/tickets/42")
    }

    /// Every line break splits: CRLF, a lone CR and the line separator
    /// U+2028, which a title cannot hold.
    @Test(arguments: ["\r\n", "\r", "\u{2028}", "\u{2029}", "\u{85}"])
    func everyLineBreakSplits(_ newline: String) {
        var draft = Draft()
        #expect(draft.add(.text("Buy milk\(newline)Call the bank\(newline)Pay the rent")) == .added)
        #expect(draft.text == "Buy milk")
        #expect(draft.details == "Call the bank\nPay the rent")
        #expect(TitleCheck(draft.text) == .valid("Buy milk"))
    }

    /// A first line the core would refuse as a title, such as a row of a
    /// table with tabs, is not a title: all of it goes to the details,
    /// where a tab is allowed.
    @Test func aFirstLineWithATabIsNoTitle() {
        var draft = Draft()
        draft.add(.text("Q3 report\tFriday\t42\nsecond row"))
        #expect(draft.text.isEmpty)
        #expect(draft.details == "Q3 report\tFriday\t42\nsecond row")
    }

    /// The details keep no control character but tab: escape sequences,
    /// NUL and BEL are dropped.
    @Test func theDetailsKeepNoControlCharacters() {
        var draft = Draft(text: "Fix the build")
        draft.add(.text("\u{1b}[31mFAIL\u{1b}[0m step\u{0}\u{7}\u{9b}\tdone"))
        #expect(draft.details == "[31mFAIL[0m step\tdone")
        #expect(draft.details.unicodeScalars.allSatisfy(BodyCheck.isAllowed))
    }

    /// A file is refused, so its path never reaches a task; so is a link
    /// other than http, https or mailto.
    @Test func filesAndOtherLinksAreRefused() throws {
        var draft = Draft(text: "Send the form")
        let file = URL(fileURLWithPath: "/Users/someone/Documents/Private/tax-return.pdf")
        #expect(draft.add(.url(file)) == .file)
        #expect(draft.add(.url(try #require(URL(string: "ftp://example.com/a")))) == .unsupportedLink)
        #expect(draft.add(.url(try #require(URL(string: "x-apple.systempreferences:com.apple")))) == .unsupportedLink)
        #expect(draft.details.isEmpty)
        #expect(draft.add(.url(try #require(URL(string: "mailto:anna@example.com")))) == .added)
        #expect(draft.add(.url(try #require(URL(string: "HTTPS://example.com/x")))) == .added)
        #expect(draft.details == "mailto:anna@example.com\nHTTPS://example.com/x")
    }

    /// Content that would take the details past the core's limit is
    /// refused whole, also a 2 MB drop, and the draft stays as it was.
    @Test func aDropPastTheDetailsLimitIsRefused() {
        var draft = Draft(text: "Read the log")
        let huge = String(repeating: "word ", count: 400_000)
        #expect(draft.add(.text(huge)) == .tooLong(count: 1_999_999))
        #expect(draft == Draft(text: "Read the log", key: draft.key))

        let full = String(repeating: "a", count: BodyCheck.detailsLimit)
        #expect(draft.add(.text(full)) == .added)
        #expect(draft.add(.text("b")) == .tooLong(count: BodyCheck.detailsLimit + 2))
        #expect(draft.details.unicodeScalars.count == BodyCheck.detailsLimit)
    }

    /// A paste puts its first line where the cursor is, a tab as a space
    /// and without other control characters, and the other lines into the
    /// details by the rules of a drop.
    @Test func aPasteSplitsItsFirstLine() {
        let paste = Draft.splitPaste("  Call\tthe bank\u{7}\r\nAbout the card\u{2028}Before Friday\n")
        #expect(paste.line == "  Call the bank")
        #expect(paste.rest == "About the card\nBefore Friday")
        let one = Draft.splitPaste("Just one line")
        #expect(one.line == "Just one line" && one.rest.isEmpty)
        let blank = Draft.splitPaste(" \n ")
        #expect(blank.line.isEmpty && blank.rest.isEmpty)

        var draft = Draft(text: "Call the bank")
        #expect(draft.addDetails(paste.rest) == .added)
        #expect(draft.text == "Call the bank")
        #expect(draft.details == "About the card\nBefore Friday")
    }

    /// VoiceOver reads a short summary of the details, not all of them.
    @Test func theDetailsSummaryIsShort() {
        var draft = Draft(text: "Read")
        draft.add(.text(String(repeating: "x", count: 500)))
        #expect(draft.detailsSummary == String(repeating: "x", count: 60) + "…")
        var two = Draft(text: "Read")
        two.add(.text("First line\nSecond line"))
        #expect(two.detailsSummary == "First line…")
        var one = Draft(text: "Read")
        one.add(.text("Only line"))
        #expect(one.detailsSummary == "Only line")
    }

    /// A draft that an earlier build wrote has no details and still reads.
    @Test func aDraftWithoutDetailsReads() throws {
        let data = Data(#"{"drafts":{"menu":{"text":"Buy stamps","key":"k-1"}},"outbox":[]}"#.utf8)
        let state = try JSONDecoder().decode(AppState.self, from: data)
        #expect(state.drafts["menu"] == Draft(text: "Buy stamps", key: "k-1"))
    }
}

/// The idempotency key of the panel's draft and the details it carries
/// (docs/ux.md §3, "Drafts").
@MainActor
@Suite("Capture panel drafts")
struct PanelDraftTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
    }

    private func started() async -> TaskStore {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.start()
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    /// Opening the panel makes a key for an empty draft and keeps the key
    /// of a draft with text, also across a relaunch; a capture sends that
    /// key and the next draft has a new one.
    @Test func theKeyLivesFromOpeningToTheCapture() async throws {
        let store = await started()
        store.openDraft(.panel)
        let first = try #require(store.draftKey(.panel))
        store.openDraft(.panel)
        #expect(store.draftKey(.panel) != first, "an empty draft gets a new key on each open")

        store.openDraft(.panel)
        let key = try #require(store.draftKey(.panel))
        store.setDraft("Renew the passport", for: .panel)
        store.openDraft(.panel)
        #expect(store.draftKey(.panel) == key)
        await store.prepareForQuit()

        let relaunched = await started()
        relaunched.openDraft(.panel)
        #expect(relaunched.draft(.panel) == "Renew the passport")
        #expect(relaunched.draftKey(.panel) == key, "the key survives a relaunch with its draft")

        guard case .queued = relaunched.capture(from: .panel) else {
            Issue.record("the capture was not queued")
            return
        }
        await eventually { relaunched.pendingCount == 0 }
        #expect(core.calls(.tasksCreate).map(\.key) == [key])
        relaunched.openDraft(.panel)
        #expect(relaunched.draftKey(.panel) != key)
        await relaunched.prepareForQuit()
    }

    /// Reopen the disk image in the same main actor turn, without starting
    /// the helper, sleeping for a timer or asking the previous store to quit.
    @Test func eachEditSurvivesAnInterruption() throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.openDraft(.panel)
        let key = try #require(store.draftKey(.panel))
        store.setDraft("Review", for: .panel)
        #expect(stateStore.load().drafts["panel"]?.text == "Review")
        store.setDraft("Review the plan", for: .panel)
        store.addToDraftDetails("Start on page two", for: .panel)
        store.setDraft("Another draft", for: .window)
        store.setCaptureGroup("group-a")
        store.setCaptureOrganization(.personal)
        store.setCaptureCollectionGuide(true)

        let restored = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        restored.openDraft(.panel)
        #expect(restored.draftKey(.panel) == key)
        #expect(restored.draft(.panel) == "Review the plan")
        #expect(restored.draftDetails(.panel) == "Start on page two")
        #expect(restored.draft(.window) == "Another draft")
        #expect(restored.captureGroup == "group-a")
        #expect(restored.captureOrganization == .personal)
        #expect(restored.captureCollectionGuide)
        #expect(restored.pendingCount == 0)

        restored.clearDraftDetails(.panel)
        #expect(stateStore.load().drafts["panel"]?.details.isEmpty == true)
        restored.setDraft("Проверить план", for: .panel)
        #expect(stateStore.load().drafts["panel"]?.text == "Проверить план")
        restored.setDraft("", for: .panel)
        #expect(stateStore.load().drafts["panel"]?.text.isEmpty == true)
    }

    @Test func unreadableEditsKeepTheLastSnapshot() throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.setDraft("Saved", for: .panel)
        store.setDraft("Edited", for: .panel)
        let edits = try Data(contentsOf: stateStore.editsURL)
        try Data("{".utf8).write(to: stateStore.editsURL)
        #expect(stateStore.load().drafts["panel"]?.text == "Saved")

        var old = AppState()
        old.drafts["panel"] = Draft(text: "From another version")
        try stateStore.save(old)
        try edits.write(to: stateStore.editsURL)
        #expect(stateStore.load() == old)
    }

    @Test func failedDraftWritesFallBackToAFullSave() throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.setDraft("Start", for: .panel)
        try FileManager.default.createDirectory(at: stateStore.editsURL, withIntermediateDirectories: true)
        store.setDraft("Continue", for: .panel)
        #expect(stateStore.load().drafts["panel"]?.text == "Continue")
        #expect(FileManager.default.fileExists(atPath: stateStore.editsURL.path))
    }

    /// The crash boundary for Return is the atomic replacement that moves
    /// the draft to the outbox. The next edit must keep that queued command.
    @Test func anEditAfterReturnPreservesBothKeys() async throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.openDraft(.panel)
        store.setDraft("Send", for: .panel)
        store.setDraft("Send the plan", for: .panel)
        let edits = try Data(contentsOf: stateStore.editsURL)
        let file = try FileManager.default.attributesOfItem(atPath: stateStore.editsURL.path)
        #expect((file[.posixPermissions] as? Int) == 0o600)
        let submitted = try #require(store.draftKey(.panel))
        guard case .queued = store.capture(from: .panel) else {
            Issue.record("the capture was not queued")
            return
        }
        // Simulate interruption just before the old edits are removed.
        try edits.write(to: stateStore.editsURL, options: .atomic)
        #expect(stateStore.load().drafts["panel"]?.text.isEmpty == true)
        let queued = try Data(contentsOf: stateStore.url)
        store.setDraft("Next", for: .panel)
        store.setDraft("Next idea", for: .panel)
        let unchanged = try Data(contentsOf: stateStore.url)
        #expect(queued == unchanged)
        let unsent = try #require(store.draftKey(.panel))
        #expect(submitted != unsent)
        #expect(stateStore.load().outbox.map(\.id) == [submitted])

        let restored = await started()
        await eventually { restored.pendingCount == 0 }
        #expect(core.calls(.tasksCreate).map(\.key) == [submitted])
        #expect(restored.draft(.panel) == "Next idea")
        #expect(restored.draftKey(.panel) == unsent)
        #expect(stateStore.load().drafts["panel"]?.key == unsent)
        await restored.prepareForQuit()
    }

    /// Dropped content reaches the task's details, and a refused capture
    /// gives the details back with the title.
    @Test func droppedContentIsSentAndComesBack() async throws {
        core.state.withLock { _ = $0.invalidTitles.insert("Not allowed") }
        let store = await started()
        let url = try #require(URL(string: "https://example.com/a"))
        store.setDraft("Not allowed", for: .panel)
        store.addToDraft(.url(url), for: .panel)
        #expect(store.draftDetails(.panel) == "https://example.com/a")
        let queued = store.state.outbox.compactMap { entry -> IPC.CreateTaskParams? in
            if case .create(let params) = entry.kind { params } else { nil }
        }
        #expect(queued.isEmpty)

        store.capture(from: .panel)
        let sent = store.state.outbox.compactMap { entry -> IPC.CreateTaskParams? in
            if case .create(let params) = entry.kind { params } else { nil }
        }
        #expect(sent.map(\.details) == ["https://example.com/a"])
        #expect(store.draftDetails(.panel).isEmpty)

        await eventually { !store.notices.isEmpty }
        #expect(store.draft(.panel) == "Not allowed")
        #expect(store.draftDetails(.panel) == "https://example.com/a")

        store.clearDraftDetails(.panel)
        #expect(store.draftDetails(.panel).isEmpty)
        #expect(store.draft(.panel) == "Not allowed")
        await store.prepareForQuit()
    }

    @Test func shareKeepsTheLinkAcrossRelaunchAndOnlyAttachesItAfterSave() async throws {
        core.offerReferences()
        let store = await started()
        let page = try #require(URL(string: "https://example.com/a?tag=one&lang=en#details"))
        let request = try #require(SharedPage.request(page, appID: "com.example.test"))
        let url = try #require(SharedPage.read(request, appID: "com.example.test"))
        #expect(page == url)
        #expect(SharedPage.read(request, appID: "com.example.other") == nil)
        let extra = try #require(URL(string: request.absoluteString + "&send=1"))
        #expect(SharedPage.read(extra, appID: "com.example.test") == nil)
        for text in ["file:///tmp/test", "https://user:pass@example.com/", "javascript:alert(1)", "https:///"] {
            let unsafe = try #require(URL(string: text))
            #expect(SharedPage.request(unsafe, appID: "com.example.test") == nil)
        }
        store.setDraft("Review the plan", for: .panel)
        store.addToDraft(.url(url), for: .panel)
        store.sharePage(url)
        store.sharePage(url)
        let draft = try #require(stateStore.load().drafts["panel"])
        #expect(draft.details == page.absoluteString)
        #expect(draft.sharedPages == [page.absoluteString])
        #expect(store.pendingCount == 0)
        #expect(core.tasks.isEmpty)
        await store.prepareForQuit()
        let next = await started()
        #expect(next.draftDetails(.panel) == page.absoluteString)
        #expect(next.draft(.panel) == "Review the plan")
        guard case .queued(let id) = next.capture(from: .panel) else {
            Issue.record("shared draft was not queued")
            return
        }
        await eventually { next.pendingCount == 0 }
        #expect(core.links[id]?.map(\.target) == [page.absoluteString])
        await next.prepareForQuit()
    }

    @Test(arguments: [false, true])
    func sharedCaptureUndoFollowsOnlyItsOwnLinks(_ externalEdit: Bool) async throws {
        core.offerReferences()
        core.state.withLock { $0.references.editBeforeLink = externalEdit }
        let store = await started()
        var received: [TaskStore.PanelCaptureReceipt] = []
        store.onPanelCaptureSaved = { received.append($0) }
        store.setDraft("Review the plan", for: .panel)
        store.sharePage(try #require(URL(string: "https://example.com/a")))
        store.sharePage(try #require(URL(string: "https://example.com/b")))
        store.capture(from: .panel)
        await eventually { store.pendingCount == 0 && !received.isEmpty }
        let receipt = try #require(received.first)
        #expect(received.count == 1)
        #expect(core.links[receipt.taskID]?.count == 2)
        store.undoPanelCapture(receipt)
        if externalEdit {
            #expect(store.notices.last?.kind == .cannotUndo(title: "Edited elsewhere"))
            #expect(core.calls(.tasksDelete).isEmpty)
            #expect(core.tasks[receipt.taskID]?.deletedAt == nil)
        } else {
            #expect(receipt.revision == 3)
            await eventually { core.tasks[receipt.taskID]?.deletedAt != nil && store.pendingCount == 0 }
        }
        await store.prepareForQuit()
    }

    @Test func clearingASharedPageAlsoDropsItsPendingLink() async throws {
        core.offerReferences()
        let store = await started()
        store.sharePage(try #require(URL(string: "https://example.com/page")))
        store.clearDraftDetails(.panel)
        store.setDraft("Empty note", for: .panel)
        store.capture(from: .panel)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks.count == 1)
        #expect(core.links.isEmpty)
        await store.prepareForQuit()
    }

    private let schedule = """
        {
            "connection_id": "test", "resource": "northwind/warehouse", "revision": 1,
            "schedule": {"kind": "interval", "every_seconds": 300}, "capability": "search",
            "enabled": true, "reason": "refresh", "created_at": "2026-11-30T09:00:00Z",
            "updated_at": "2026-11-30T09:00:00Z"
        }
        """

    @Test func proposalAnalysisUsesReviewedRevisionsAndExplicitContext() async throws {
        core.offers(.analysisExcerpt, .proposalsList, .proposalsAccept, .proposalsDismiss)
        let store = await started()
        let page = """
            {"proposals":[{
                "proposal": {
                    "id":"p1","revision":4,"kind":"new_task","state":"pending","evidence_id":"e1",
                    "created_at":"2026-11-30T09:00:00Z","updated_at":"2026-11-30T09:00:00Z"
                },
                "evidence":{"title":"Archive", "excerpt":"Позвонить в архив",
                            "revision":3,"supports_analysis":true,"due_date":"2026-12-01"},
                "source":{"connection_id":"test","provider":"github","resource":"northwind/warehouse"},
                "candidate":{"id":"a","task_id":"t1","task":{"id":"t1","revision":8,"title":"Manual", "status":"open"}}
            }],"more":false}
            """
        let reply = """
            {"state":"excerpt","proposal_id":"p1","evidence_id":"e1","evidence_revision":3,
             "excerpt":"Позвонить в архив","confidence":"high"}
            """
        core.state.withLock {
            $0.pendingProposals = Data(page.utf8)
            $0.proposalAnalysis = Data(reply.utf8)
        }
        let pending = try await store.pendingProposals()
        let item = try #require(pending?.proposals.first)
        #expect(item.evidence.dueDate == "2026-12-01")
        #expect(store.canAnalyzeProposal(item))
        let legacy = page.replacingOccurrences(of: #""supports_analysis":true,"#, with: "")
        let oldPage = try JSONDecoder().decode(IPC.ListProposalsResult.self, from: Data(legacy.utf8))
        let unsupported = try #require(oldPage.proposals.first)
        #expect(!store.canAnalyzeProposal(unsupported))
        #expect(core.state.withLock { $0.analysisRequests.isEmpty })
        let summary = try await store.analyzeProposal(
            item, model: "example", endpoint: "https://example.test", includeLinkedTask: false)
        #expect(summary.excerpt == "Позвонить в архив")
        #expect(summary.confidence == "high")
        core.state.withLock {
            $0.proposalAnalysis = Data(reply.replacingOccurrences(of: "e1", with: "e2").utf8)
        }
        await #expect(throws: SessionError.self) {
            _ = try await store.analyzeProposal(
                item, model: "example", endpoint: "https://example.test", includeLinkedTask: true, reanalyze: true)
        }
        let sent = core.state.withLock { $0.analysisRequests }
        #expect(sent.map(\.taskIDs) == [[], ["t1"]])
        #expect(sent.map(\.contextRevision) == [nil, 8])
        #expect(sent.map(\.reanalysis) == [nil, "review"])
        #expect(sent.allSatisfy { $0.proposalID == "p1" && $0.proposalRevision == 4 && $0.evidenceRevision == 3 })
        #expect(core.tasks.isEmpty)
        await store.prepareForQuit()
    }

    @Test func gatherKeepsConfirmedAssociationsWithoutSharedTerms() async throws {
        core.offers(.sourcesList, .proposalsList, .proposalsAccept, .proposalsDismiss)
        let store = await started()
        store.setDraft("Review the plan", for: .panel)
        store.setCaptureAssistance(.remind)
        store.capture(from: .panel)
        await eventually { store.pendingCount == 0 }
        let task = try #require(core.tasks.values.first)
        let page = """
            {"proposals":[{
                "proposal": {
                    "id":"p1","revision":1,"kind":"new_task","state":"pending","evidence_id":"e1",
                    "created_at":"2026-11-30T09:00:00Z","updated_at":"2026-11-30T09:00:00Z"
                },
                "evidence":{"title":"X2"},
                "source":{"connection_id":"test","provider":"github","resource":"northwind/warehouse"},
                "candidate":{"id":"a","task_id":"\(task.id)"}
            }],"more":false}
            """
        let plan = #"{"schedules":[\#(schedule)]}"#
        core.state.withLock {
            $0.sourcePlan = Data(plan.utf8)
            $0.pendingProposals = Data(page.utf8)
        }
        let matches = try await store.gatheredProposals(for: task)
        #expect(matches.items.map(\.id) == ["p1"])
        store.includeSource("test", forGroup: nil, enabled: false)
        let excluded = try await store.gatheredProposals(for: task)
        #expect(excluded.items.isEmpty && excluded.coverage == .noSources)
        await store.prepareForQuit()
        store.gather(task.id)
        #expect(!store.isGathering(task.id))
    }

    @Test func gatherReportsGapsAndPendingChecks() throws {
        var scope = try JSONDecoder().decode(IPC.SourceSchedule.self, from: Data(schedule.utf8))
        #expect(TaskStore.gatherCoverage([]) == .noSources)
        #expect(TaskStore.gatherCoverage([scope]) == .incomplete)
        scope.refreshPending = true
        #expect(TaskStore.gatherCoverage([scope]) == .pending)
        scope.refreshPending = false
        scope.lastCompleteAt = scope.updatedAt
        #expect(TaskStore.gatherCoverage([scope]) == .checked)
        scope.failures = 1
        #expect(TaskStore.gatherCoverage([scope]) == .incomplete)
    }

    @Test func gatheringWaitsForInterpretationAndReconciliation() throws {
        var scope = try JSONDecoder().decode(IPC.SourceSchedule.self, from: Data(schedule.utf8))
        scope.lastCompleteAt = scope.updatedAt
        let progress = """
            {"attempted_until":"2026-11-30T09:00:00Z","in_flight":false,"pages":1,
            "pending_interpretation":1,"oldest_dirty":"2026-11-30T08:59:54Z"}
            """
        scope.progress = try JSONDecoder().decode(IPC.SourceProgress.self, from: Data(progress.utf8))
        #expect(scope.progress?.oldestDirty != nil)
        #expect(TaskStore.gatherCoverage([scope]) == .pending)
        scope.progress?.pendingInterpretation = 0
        scope.progress?.pendingReconciliation = 1
        scope.progress?.interpretedAt = scope.updatedAt
        #expect(TaskStore.gatherCoverage([scope]) == .pending)
        scope.progress?.pendingReconciliation = 0
        scope.progress?.blocked = 1
        #expect(TaskStore.gatherCoverage([scope]) == .incomplete)
        scope.progress?.blocked = 0
        scope.progress?.reconciledAt = scope.updatedAt
        #expect(TaskStore.gatherCoverage([scope]) == .checked)
    }

    @Test func gatherWaitsForDurableCreationAndSendsOnlyIdentifiers() async throws {
        core.state.withLock {
            $0.hello.methods.append(IPC.Method.sourcesList.rawValue)
            $0.invalidTitles.insert("Refused")
        }
        let store = await started()
        store.openDraft(.panel)
        store.setCaptureAssistance(.gather)
        store.setDraft("Refused", for: .panel)
        store.capture(from: .panel)
        await eventually { store.pendingCount == 0 }
        #expect(core.calls(.sourcesList).isEmpty)
        #expect(core.tasks.isEmpty)

        store.openDraft(.panel)
        store.setDraft("Supplier plan", for: .panel)
        store.setCaptureAssistance(.gather)
        store.capture(from: .panel)
        await eventually { core.calls(.sourcesList).count == 1 }
        let saved = try #require(core.tasks.values.first)
        #expect(saved.title == "Supplier plan")
        #expect(core.calls(.sourcesList).first?.key == saved.id)

        store.openDraft(.panel)
        store.setCaptureAssistance(.remind)
        store.setDraft("Another request", for: .panel)
        store.capture(from: .panel)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks.count == 2)
        #expect(core.calls(.sourcesList).count == 1)
        await store.prepareForQuit()
    }

    @Test func gatherIsPerDestinationAndTravelsWithTheQueuedCapture() async throws {
        let store = await started()
        let group = "bff04280-4297-4ab4-9174-854a28aae8d4"
        store.openDraft(.panel)
        #expect(store.captureAssistance == .off)
        store.setCaptureAssistance(.remind)
        store.setCaptureGroup(group)
        store.setCaptureAssistance(.gather)
        store.includeSource("excluded", forGroup: group, enabled: false)
        store.setCaptureGroup(nil)
        #expect(store.captureAssistance == .remind)
        #expect(store.includesSource("excluded", forGroup: nil))
        store.setCaptureGroup(group)
        store.setDraft("Review the launch plan", for: .panel)
        await store.prepareForQuit()

        let relaunched = await started()
        #expect(relaunched.captureAssistance == .gather)
        #expect(!relaunched.includesSource("excluded", forGroup: group))
        relaunched.capture(from: .panel)
        let entry = try #require(relaunched.state.outbox.first)
        #expect(entry.gatherAfterSave == true)
        guard case .create(let params) = entry.kind else {
            Issue.record("the queued change must create a task")
            return
        }
        #expect(params.collectionGuide == true)
        #expect(params.title == "Review the launch plan")
        #expect(TaskStore.terms("Plan, план 123!") == ["plan", "план"])
        await relaunched.prepareForQuit()
    }

    @Test func personalCaptureInAnOrganizationGroupSurvivesRelaunch() async throws {
        let store = await started()
        let group = "bff04280-4297-4ab4-9174-854a28aae8d4"
        store.openDraft(.panel)
        store.setCaptureGroup(group)
        store.setCaptureOrganization(.personal)
        store.setDraft("Check the private appointment", for: .panel)
        await store.prepareForQuit()

        let relaunched = await started()
        relaunched.openDraft(.panel)
        #expect(relaunched.captureGroup == group)
        #expect(relaunched.captureOrganization == .personal)
        guard case .queued = relaunched.capture(from: .panel) else {
            Issue.record("the capture was not queued")
            return
        }
        let pending = try #require(relaunched.state.outbox.first)
        guard case .create(let params) = pending.kind else {
            Issue.record("the pending command creates no note")
            return
        }
        #expect(params.groupID == group)
        #expect(params.organizationAssignment == .explicit)
        #expect(params.organizationID == nil)
        await relaunched.prepareForQuit()
    }

    @Test func mergedRefusedDraftDoesNotInheritAnotherGroupsOrganization() {
        var draft = Draft(text: "Second draft")
        draft.groupID = "d4a52727-1d53-4e1e-ac4c-a550a3844002"
        let refused = IPC.CreateTaskParams(
            workspaceID: "", idempotencyKey: "", id: nil, title: "First draft",
            groupID: "bff04280-4297-4ab4-9174-854a28aae8d4")
        draft.restoreCaptureDestination(refused)
        #expect(draft.groupID == nil)
        #expect(draft.organization == .personal)
    }

    /// A refused capture's details go back even when the draft gained so
    /// many since that both pass the core's limit together: nothing is
    /// lost, and the field says the details are too long instead of
    /// sending them.
    @Test func aRefusedCaptureKeepsItsDetailsPastTheLimit() async throws {
        core.state.withLock { _ = $0.invalidTitles.insert("Not allowed") }
        let store = await started()
        let sent = String(repeating: "a", count: 6_000)
        let since = String(repeating: "b", count: 6_000)
        store.setDraft("Not allowed", for: .panel)
        #expect(store.addToDraftDetails(sent, for: .panel) == .added)
        guard case .queued = store.capture(from: .panel) else {
            Issue.record("the capture was not queued")
            return
        }
        #expect(store.addToDraftDetails(since, for: .panel) == .added)

        await eventually { !store.notices.isEmpty }
        #expect(store.draft(.panel) == "Not allowed")
        #expect(store.draftDetails(.panel) == since + "\n" + sent)
        let count = since.count + 1 + sent.count
        #expect(count > BodyCheck.detailsLimit)
        #expect(store.captureProblem(.panel) == .detailsTooLong(count: count))
        #expect(store.capture(from: .panel) == .detailsTooLong(count: count))
        #expect(core.calls(.tasksCreate).count == 1)
        await store.prepareForQuit()
    }

    /// Return with nothing to save, a title the core would refuse or
    /// details without a title, and a refused drop each leave a problem
    /// that the field shows until the draft changes.
    @Test func aReturnOrDropThatDoesNothingSaysWhy() throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        #expect(store.capture(from: .panel) == .empty)
        #expect(store.captureProblem(.panel) == .empty)

        let file = URL(fileURLWithPath: "/Users/someone/Desktop/notes.txt")
        #expect(store.addToDraft(.url(file), for: .panel) == .file)
        #expect(store.captureProblem(.panel) == .refused(.file))
        #expect(store.draftDetails(.panel).isEmpty)

        #expect(store.addToDraft(.url(try #require(URL(string: "https://example.com"))), for: .panel) == .added)
        #expect(store.captureProblem(.panel) == nil)
        #expect(store.capture(from: .panel) == .empty)
        #expect(store.captureProblem(.panel) == .needsTitle)

        store.setDraft("Call\tAnna", for: .panel)
        #expect(store.captureProblem(.panel) == nil)
        #expect(store.capture(from: .panel) == .invalidCharacter)
        #expect(store.captureProblem(.panel) == .invalidCharacter)
        #expect(store.captureProblem(.window) == nil)

        store.setDraft("Call Anna", for: .panel)
        let tooMuch = String(repeating: "x", count: BodyCheck.detailsLimit)
        #expect(store.addToDraftDetails(tooMuch, for: .panel) == .tooLong(count: BodyCheck.detailsLimit + 20))
        #expect(store.captureProblem(.panel) == .refused(.tooLong(count: BodyCheck.detailsLimit + 20)))
        #expect(store.draftDetails(.panel) == "https://example.com")
        guard case .queued = store.capture(from: .panel) else {
            Issue.record("a valid title was not queued")
            return
        }
        #expect(store.captureProblem(.panel) == nil)
    }
}
