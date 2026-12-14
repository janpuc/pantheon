# Core Concepts

Pantheon is organized around three primary views, a durable memory model, and strict boundaries between interactive conversation and background execution. Understanding these primitives keeps your workspace clean even across dozens of repositories and concurrent runs.

## The Three Views

Every Pantheon surface (the mobile PWA, desktop browser, and terminal TUI) exposes the exact same three views.

### Stream

Stream is your primary conversational workspace. It supports live Server-Sent Events (SSE) token streaming, collapsible tool execution traces, file attachments, inline ghost-text autocomplete, and optional project mounting (`/in <project>`).

- **Global Stream** (no project mounted): useful for cross-project questions, cluster diagnostics, quick research, and launching work across multiple projects.
- **Project Stream** (`/in <project>`): automatically loads the project's compiled context packet, recent resume, repository metadata, and scoped Brain memories while keeping the global Stream uncluttered.

### Inbox

Inbox is your human review queue. Background workers, Sparks, Watch and Wake triggers, and Best-of-2 races never silently merge code or mutate production branches. Instead, they deliver structured **Decision Cards** into Inbox containing:

- A concise summary and diff statistics
- Deterministic sensor outputs (tests, linters, type checks, build exit codes, durations)
- Inspectable file diffs and downloadable artifacts
- Optional independent Audit findings (blockers only, opt-in)
- Explicit actions: Approve, Iterate (request changes), Park, Audit, Preview, or Ship PR

When nothing needs your attention, Inbox stays quiet with zero idle counters.

### Projects

Projects hold long-lived state across sessions: attached Git repositories, tasks, recent worker runs, compiled context packets, Watch and Wake schedules, and scoped Brain memories. Opening a project shows a single "Where we left off" resume summarizing current state, last verified artifact, and next suggested action.

---

## What Is a Project (The One-Question Rule)

Avoid creating a separate project for every one-off task, and avoid dumping unrelated codebases into one giant catch-all project. Apply one rule when deciding whether work belongs in an existing project or a new one:

> **Would a future worker run on this task want the same repository context, constraints, and decision history?**

- If **yes**, keep it inside the existing project.
- If **no**, create a new project (or split it later once it grows).

Every project maps to its own memory namespace (`project:<id>`) alongside shared `global` memory. Decisions and constraints recorded in `project:payments-api` are automatically compiled into `payments-api` runs without leaking into `project:docs-site`.

---

## Single-Repo vs Multi-Repo Projects

A Pantheon project supports `0`, `1`, or `N` Git repositories:

- **Zero-repo projects**: useful for research, architecture spikes, RFC drafting, infrastructure planning, or operational runbooks that produce artifacts rather than Git diffs.
- **Single-repo projects**: the standard layout. Set `repo_url` and `default_branch` once, and every worker build clones that repo automatically.
- **Multi-repo projects**: attach multiple named repositories under `manifest.repos` (`name`, `url`, `default_branch`, `role`). For example, a full-stack service might attach `api`, `web`, and `infra` under one project so shared architectural decisions live in one Brain scope while individual worker runs target a specific repo alias.

Attach an additional repository from the CLI:

```bash
pantheon api projects repos-add payments-api \
  --name infra \
  --url https://github.com/acme/payments-infra \
  --default-branch main
```

Target a specific repository when starting a run:

```bash
pantheon api runs start \
  --project-id payments-api \
  --repo infra \
  --brief "Add horizontal pod autoscaler targeting 70% CPU utilization"
```

---

## Transactional Project Split

Projects evolve naturally. A sub-component often starts as an experiment inside an existing project and later earns its own lifecycle and repository. Rather than losing its accumulated Brain history, use **Transactional Project Split**:

```bash
pantheon api projects split payments-api \
  --new-id billing-ledger \
  --name "Billing Ledger" \
  --repo-url https://github.com/acme/billing-ledger \
  --query "ledger double-entry idempotency" \
  --move-claims
```

Inside a single database transaction, Pantheon:

1. Creates the new child project (`billing-ledger`) with its manifest and repo metadata.
2. Selects matching claims by explicit `claim_ids` or lexical and semantic `query`, and moves (when `move_claims: true`) or copies them into `project:billing-ledger`.
3. Moves any specified `task_ids` into the new project.
4. Writes provenance cross-links on both the parent and child project resumes so history remains traceable.

---

## Human Gates

Long-running worker builds execute inside Restate durable workflows. When a build completes its automated verification checks, the workflow emits an Inbox Decision Card and suspends on a Restate awakeable promise called a **Human Gate**.

Key properties of a Human Gate:

- **Zero idle RAM**: the worker Kubernetes Job has already terminated and its verified bundle is stored durably. Restate persists the suspended workflow state on disk.
- **Crash and restart survival**: restarting `pantheond`, upgrading Helm releases, or rebooting cluster nodes never loses a pending review card.
- **Bounded iteration**: clicking **Request Changes** (or calling `inbox decide --choice iterate --feedback "..."`) wakes the suspended workflow with your feedback, dispatches a follow-up worker build with the prior diff, re-runs all sensors, and presents an updated card.

---

## Ephemeral Side-Peek (`?`)

Sometimes you need a quick answer (a CLI flag, an error code, a syntax reminder, or a second opinion) without polluting your active conversation context or bloating the project transcript.

Press `?` followed by your question (or `Alt+F` in TUI and PWA) to open **Ephemeral Side-Peek**:

- Side-Peek streams answers in an isolated floating overlay and supports follow-up turns inside the overlay.
- Nothing in Side-Peek is written to your main Stream transcript unless you explicitly choose to keep it.
- Three single-key endings keep context hygiene effortless:
  - `Esc`: dismiss completely with zero trace left in Stream.
  - `p` (Promote to Stream): append the exchange into the active Stream thread and close the overlay.
  - `s` (Save to Brain): distill the answer into a durable Brain claim for the active project or global scope.

---

## Exact Undo (`Alt+Z`) and Retry (`Alt+R`) Semantics

Pantheon separates reversible chat turns from durable worker executions so shortcuts never cause surprise side effects.

### Chat Turns in Stream

- **Undo (`Alt+Z`)**: calls `POST /api/v1/stream/undo` to delete the most recent user message and assistant reply pair from the active Stream scope (`global` or mounted project). Both turns are removed atomically in reverse insertion order so follow-up messages never see the abandoned turn.
- **Retry (`Alt+R`)**: runs the exact same undo operation and immediately resubmits the prior user prompt against the currently selected foreground model. Useful after switching models or refining a prompt.

### Background Worker Pods

- Undo and Retry **never** cancel, delete, or revert an active or completed Kubernetes worker Job, pushed Git branch, or opened pull request.
- To adjust an active worker run mid-flight, use **Steer** (`pantheon api runs steer <run-id> --message "..."`) or **Cancel** (`pantheon api runs cancel <run-id>`).
- To discard a completed worker build waiting in Inbox, choose **Park** or **Request Changes** on its Inbox card. Because workers run in ephemeral Jobs and never push to default branches automatically, discarding an Inbox card leaves your repository completely untouched.

---

## Project Stages and Lifecycle

Every project tracks an explicit operational stage so your Projects list reflects reality at a glance:

| Stage | Meaning | Typical Actions |
| --- | --- | --- |
| `active` | Work is actively underway or queued for runs | Mount via `/in <project>`, start runs, review Inbox cards |
| `waiting` | Paused on an external event or Watch and Wake condition | Set `wake_condition` (timer, quota reset, CI check, URL poll) |
| `parked` | Intentionally shelved for later without deleting Brain memory | Re-activate anytime or harvest with spare quota |
| `archived` | Completed historical project retained for cross-project recall | Searchable via `pantheon.recallAcrossProjects` |

Update a project stage or wake condition from the CLI:

```bash
pantheon api projects stage payments-api \
  --stage waiting \
  --wake-condition "after:12h"
```

## Working Across Projects Without Context Mixing

When you mount a project with `/in payments-api`, Pantheon scopes Stream turns, Brain recall, and worker builds to `project:payments-api`. When you need a single fact or prior decision from a sibling project without switching contexts:

- The model calls `pantheon.readProjectResume("billing-ledger")` or `pantheon.recallAcrossProjects("idempotency key", 5)` inside Code Mode.
- Only the requested snippet enters the current turn, keeping `payments-api` memory clean.
- Type `/out` (or open `Ctrl+K` -> `Return to global stream`) to return to the global Stream whenever you finish project-focused work.
