# Taskline

A native macOS task companion that keeps commitments visible, collects actionable work from the tools you already use, and maintains current project context as evidence changes.

**Status: architecture and implementation backlog. No application binary or implemented product features yet.**

**Taskline is source-available, not open source.** You may read the code and use Taskline for free for personal and other noncommercial purposes. Selling it, sharing copies, changing it, reusing any part of it and any commercial use are prohibited without written permission from the author. See [License](#license). Taskline is a working name.

## Product contract

- Simplicity over complexity: a menu bar list, a useful main window, quick capture, complete and snooze.
- Native SwiftUI/AppKit UI, system typography, keyboard behavior, accessibility and desktop notifications.
- Local-only single-user use remains a supported product mode permanently.
- Optional AI turns source evidence into short, readable task proposals. Basic task management never needs AI.
- Periodic collection checks source deltas first; interpretation reuses unchanged results and refreshes only affected commitments and context within explicit budgets.
- Cross-source identity, follow-up checks and meaningful change summaries reduce duplicate tasks, stale commitments and repeated inbox review.
- MCP and CLI expose the same authorized domain operations as the UI.
- Separate source-access identities from AI processing keys. Organization keys serve only their organization; user-controlled general keys can process all saved planning data.
- A staged path adds an optional server and web UI, remote workers, OIDC collaboration, then administration UI.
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

## Proposed implementation shape

SwiftUI/AppKit renders the desktop. A bundled Go executable owns task rules, persistence, policy, scheduling and integrations. In phase 1 it is a private local helper, not a server the user installs or configures. In phase 2 the same core can run as an optional server; a separate TypeScript web client uses its authenticated API. Remote workers run explicit, scoped jobs where authorized resources and credentials are available.

SQLite is the local store. Server storage supports SQLite for a small single-user installation, with PostgreSQL introduced and verified before multiuser release. Storage choice does not change task identifiers or domain semantics.

All capabilities described here are **planned** unless marked implemented. The initial automated check validates the planning artifacts only; application test obligations are specified in the quality plan.

## Development approach

Start with the Phase 1A vertical slice in the [roadmap](docs/roadmap.md), then follow the dependency graph in [planning/backlog.json](planning/backlog.json). See [AGENTS.md](AGENTS.md) and [CONTRIBUTING.md](CONTRIBUTING.md). Do not replace the native desktop with a web view or require cloud setup to complete the first task.

Validate the plan with: python3 scripts/validate_plan.py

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
