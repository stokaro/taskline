# Taskline

<p align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/quick-capture-en-dark.png">
  <img src="docs/screenshots/quick-capture-en-light.png" width="800" alt="Quick capture: with the Finder in front, a shortcut opens a small panel over the Taskline window, Buy stamps is typed, Return closes the panel, and Buy stamps appears in the All Tasks list.">
</picture>
</p>

**Write a task down from any app in a second, and keep what is next in the menu bar until it is done.**

A native macOS task companion that keeps commitments visible, collects actionable work from the tools you already use, and maintains current project context as evidence changes.

**The macOS app builds from source on Apple Silicon with macOS 26 or later.** [Build and run it](CONTRIBUTING.md#building-the-mac-app). There is no released binary yet.

Capture, search, reminders, resume notes and Open Quickly work with local SQLite storage. The bundled Go helper also serves the CLI and MCP. No account or model key is required for daily tasks.

An optional [single-owner HTTPS server](docs/server.md) lets you work from the [web](docs/web.md) or an [offline Mac](docs/replica.md). You can [move an existing workspace](docs/authority-transfer.md) and [register a remote collection host](docs/agents.md). Start with the [Phase 2 upgrade and recovery guide](docs/measurements/phase-2.md) before moving data.

Optional [source connections](docs/api-and-mcp.md) can read GitHub, Gmail, Slack, Jira and Linear. Collection coverage depends on the adapter and the selected scope. Quick Capture can suggest a checklist with Remind or look for evidence with Gather. [MCP connections](docs/mcp-connections.md) let you choose the tools an API model can use and review proposed writes. See the [Phase 1 verification and recovery notes](docs/measurements/phase-1.md) for the tested source build, upgrade paths and limits.

**Taskline is source-available, not open source.** You may read the code and use Taskline for free for personal and other noncommercial purposes. Selling it, sharing copies, changing it, reusing any part of it and any commercial use are prohibited without written permission from the author. See [License](#license). Taskline is a working name.

## A short tour

The screenshots come from a demo store with invented tasks; `make screenshots` takes them again (docs/quality-and-testing.md §5.3).

### Quick capture

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/capture-en-dark.png">
  <img src="docs/screenshots/capture-en-light.png" width="720" alt="The Quick Capture panel over an empty desktop, its title field holding the draft Book a table for Friday.">
</picture>

A global shortcut, which you choose in Settings, opens a small panel over any app without switching to Taskline. Type a title and press Return. An unfinished draft stays when the panel closes, also across a relaunch. Text or a link dropped on the panel becomes part of the draft, and so does a selection sent with Services > New Task from Selection.

### The menu bar

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/menu-en-dark.png">
  <img src="docs/screenshots/menu-en-light.png" width="448" alt="The menu bar popover: a capture field, the Next list with Send the venue deposit, Prepare slides for the Thursday review and the overdue Renew the domain name, and buttons for Quick Capture, Open Taskline, Settings and Quit.">
</picture>

The popover opens over the app you work in. It shows the capture field and Next, the pinned and urgent tasks; one click on a circle completes a task, with Undo.

### The main window

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/main-en-dark.png">
  <img src="docs/screenshots/main-en-light.png" width="720" alt="The main window with All Tasks selected in the sidebar: a capture field and nine tasks, some with deadlines, urgency marks and pins; Renew the domain name shows its passed deadline in red.">
</picture>

Every open task, with its deadline, urgency and pin. Cmd+F searches titles and summaries, ignoring case and accents. The window opens again with the list and the selection it had.

### The inspector

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/inspector-en-dark.png">
  <img src="docs/screenshots/inspector-en-light.png" width="720" alt="The main window with the inspector open for Prepare slides for the Thursday review: title, summary, status In Progress, urgency High, pinned to Next, and a deadline of December 17, 2026 at 3:00 PM in Europe/Berlin with the time in the viewer's zone below.">
</picture>

Every field of the selected task: title, summary, status, urgency, pin, details, and a deadline as a date or as a time in a time zone of its own.

### Settings

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/settings-en-dark.png">
  <img src="docs/screenshots/settings-en-light.png" width="560" alt="The Settings window: the quick capture shortcut with a note that no other app uses it, Show Dock Icon, Open at Login, and the notification permission.">
</picture>

### In Russian

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/main-ru-dark.png">
  <img src="docs/screenshots/main-ru-light.png" width="720" alt="The main window in Russian with the list Все задачи: the same nine tasks with Russian titles and dates in the Russian format.">
</picture>

The whole app is translated into Russian. Capture Task and Complete Task are App Intents, so Shortcuts and Spotlight can run them.

## Product contract

- Simplicity over complexity: a menu bar list, a useful main window, quick capture, complete and snooze.
- Native SwiftUI/AppKit UI, system typography, keyboard behavior, accessibility and desktop notifications.
- Local-only single-user use remains a supported product mode permanently.
- Optional AI turns source evidence into short, readable task proposals. Basic task management never needs AI.
- Periodic collection checks source deltas first; interpretation reuses unchanged results and refreshes only affected commitments and context within explicit budgets.
- Cross-source identity, follow-up checks and meaningful change summaries reduce duplicate tasks, stale commitments and repeated inbox review.
- MCP and CLI expose the same authorized domain operations as the UI.
- Separate source-access identities from AI processing keys. Organization keys serve only their organization; user-controlled general keys can process all saved planning data.
- The server has one owner. OIDC collaboration and a multiuser administration interface are planned.
- Every phase and intermediate release ends in a usable, automatically verified system.

## Start here

| Document | What it decides |
| --- | --- |
| [Product and native UX](docs/product.md) | Daily workflow, task fields, simple defaults and user-visible behavior |
| [Interaction design](docs/ux.md) | Interaction rules, keyboard model, context switching, accessibility and measured UX budgets |
| [Roadmap](docs/roadmap.md) | Four phases, usable increments, dependencies and exit gates |
| [Requirements](docs/requirements.md) | Traceability from the request to delivery tasks and verification |
| [Architecture](docs/architecture.md) | Native client, bundled local core, optional server and workers |
| [Runtime decision](docs/adr/0001-runtime-boundaries.md) | Why SwiftUI/AppKit and a reusable Go core |
| [Data model](docs/data-model.md) | Identities, tasks, provenance, reminders and policy boundaries |
| [Migrations and sync](docs/migrations-and-sync.md) | Durable upgrades, mode conversion, offline conflicts and recovery |
| [API and MCP](docs/api-and-mcp.md) | Versioned commands, authorization, errors and compatibility |
| [AI and flows](docs/ai-and-flows.md) | Deterministic work, inference, provider routing and reusable flows |
| [Connectors and agents](docs/connectors-and-agents.md) | Email, Slack, Jira, GitHub, Linear and location-bound execution |
| [Current context and commitments](docs/current-context.md) | Cross-source task identity, evolving facts, waiting, meaningful changes and attention |
| [Refresh and reconciliation](docs/refresh-and-reconciliation.md) | Durable interval/cron schedules, adaptive delta collection, incremental interpretation, budgets and coverage |
| [Security and policy](docs/security-and-policy.md) | Source access, key eligibility, identity, credentials and tenancy |
| [Notifications](docs/notifications.md) | Native alerts, snooze, Telegram, Web Push and delivery semantics |
| [Quality and testing](docs/quality-and-testing.md) | Automated correctness, failure, migration and AI evaluation gates |
| [Release operations](docs/release-operations.md) | Packaging, signing, updates, backups and operational recovery |
| [Backlog](docs/backlog.md) | Work items, acceptance criteria and GitHub issue links |
| [Planning review](docs/review-2026-11-25.md) | Corrected inconsistencies and actual validation evidence |

## Four delivery phases

| Phase | Usable outcome | GitHub milestone |
| --- | --- | --- |
| 1 | Native single-user desktop, local data, reminders, MCP, optional AI, source collection and Telegram | [Native local desktop](https://github.com/stokaro/taskline/milestone/1) |
| 2 | Optional self-hosted server, web UI, offline desktop, remote workers and Web Push | [Server, web and remote agents](https://github.com/stokaro/taskline/milestone/2) |
| 3 | OIDC users, scoped sharing, tenant isolation and CLI/MCP administration | [Multiuser and OIDC](https://github.com/stokaro/taskline/milestone/3) |
| 4 | Administration UI over the established administrative commands | [Administration UI](https://github.com/stokaro/taskline/milestone/4) |

## Architecture and plans

SwiftUI/AppKit renders the desktop. A bundled Go executable owns task rules, persistence, policy, scheduling and integrations. In phase 1 it is a private local helper, not a server the user installs or configures. In phase 2 the same core can run as an optional server; a separate TypeScript web client uses its authenticated API. Remote workers run explicit, scoped jobs where authorized resources and credentials are available.

SQLite is the local store and the default on the server. An operator can [convert the server to PostgreSQL](docs/postgresql.md). Storage choice does not change task identifiers or domain semantics.

The [roadmap](docs/roadmap.md) describes the target product. The [implementation review](docs/phase-one-review.md) records the first Phase 1 checkpoint. The [journey evidence](docs/measurements/phase-1.md#verification-by-journey) covers daily tasks, assisted capture and maintained context.

## Development approach

Choose a dependency-ready item in [planning/backlog.json](planning/backlog.json) and follow the [roadmap](docs/roadmap.md). See [AGENTS.md](AGENTS.md) and [CONTRIBUTING.md](CONTRIBUTING.md). Do not replace the native desktop with a web view or require cloud setup to complete the first task.

Run `make check` during development and `make ci` before pushing. Run `python3 scripts/validate_plan.py` to validate the plan alone. See [testing and release checks](docs/quality-and-testing.md) for the macOS and mutation suites.

## Costs and distribution

The software is free for personal and other noncommercial use (see [License](#license)). Optional AI usage, hosting and Apple signing services can incur third-party charges. Users can build the local app from source; using an AI subscription through an installed CLI depends on that vendor's supported authentication and terms. No subscription credentials are collected by Taskline.

## License

**Taskline is source-available, not open source.** The code is public so that you can read it and use Taskline on the terms below. It is not released under an open source license. Nobody may commercialize Taskline or any part of it without a written license from the author.

The license is the [PolyForm Strict License 1.0.0](LICENSE) (SPDX: `PolyForm-Strict-1.0.0`). In plain words:

- **You may** use Taskline for free for personal purposes: your own tasks, study, hobby projects and experiments, as long as no commercial use is planned.
- **Noncommercial organizations may** use Taskline: charities, schools and universities, public research organizations, public safety and health organizations, environmental organizations and government institutions, however they are funded.
- **You may not** share or sell copies of Taskline, change it, or use its code or any part of it in other work, free or paid, without written permission from the author.
- **You may not** use Taskline commercially. This includes using it in or for a for-profit business (for example, to keep track of your work for a company), building a product on it, or offering it as a service. Each of these needs a commercial license.
- **Patents.** The license also covers patents the author can license for the software. If you, or your company, claim in writing that Taskline infringes a patent, the patent license ends for you, or for your work for that company.
- **If you break the terms,** your rights end. The first time you are told in writing, you keep them if, within 32 days, you comply fully and take practical steps to correct past violations.
- **No warranty.** As far as the law allows, Taskline comes as is, and the author is not liable for damages from its use.

GitHub's terms let its users view this repository and fork it on GitHub; that gives no other rights. This summary helps you read the license. The [license text](LICENSE) is what applies.

## Commercial license

To use Taskline commercially, or for any other permission the license does not give, write to Denis Vojťuk at `denis at vojt.uk`.

Copyright 2026 Denis Vojťuk.
