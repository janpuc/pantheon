# Core Concepts

Pantheon is organized around two surfaces, a durable memory model, and strict boundaries between interactive conversation and background execution. Understanding these primitives keeps your workspace clean even across dozens of Spaces and concurrent builds.

## The Two Surfaces

Every Pantheon surface (the mobile PWA, desktop browser, and terminal TUI) exposes the same two surfaces.

### Stream

Stream is your conversational workspace. It supports live Server-Sent Events (SSE) token streaming, collapsible tool execution traces, file attachments, inline ghost-text autocomplete, and optional Space mounting (`/in <space>`).

- **Global Stream** (no Space mounted): useful for cross-Space questions, cluster diagnostics, quick research, and launching work across several Spaces.
- **Space Stream** (`/in <space>`): automatically loads the Space's compiled context packet, recent resume, repository metadata, and scoped Brain memories while keeping the global Stream uncluttered.

### Forge

Forge is where background work lives. Every build is a change, and every change is a node in a graph. You inspect a change with three tabs:

- **Diff** shows what the change does to the files, as a unified diff or as a structural side by side view.
- **Steps** shows the live step rail of the build, with the model that ran each step.
- **X-Ray** shows the telemetry events of the change, one row per event.

A change is in one of these states:

| State | Badge | Meaning |
| --- | --- | --- |
| running | `» RUNNING` | A build is working on the change now |
| needs you | `◆ NEEDS YOU` | A decision waits for you |
| ready | `◇ READY` | The build is verified and ready to land |
| landed | `○ LANDED` | The change is on the Space main branch |
| frozen | `❄ FROZEN` | The change is parked at a checkpoint |
| abandoned | `⊘ ABANDONED` | The change was abandoned |
| failed | `✕ FAILED` | The change failed and can be retried |

Background builds never merge code or move a branch on their own. When a build needs your decision, the change waits for you in Forge.

---

## What Is a Space (The One-Question Rule)

Avoid creating a separate Space for every one-off task, and avoid dumping unrelated codebases into one giant catch-all Space. Apply one rule when deciding whether work belongs in an existing Space or a new one:

> **Would a future worker run on this task want the same repository context, constraints, and decision history?**

- If **yes**, keep it inside the existing Space.
- If **no**, create a new Space (or split it later once it grows).

Every Space maps to its own memory namespace (`project:<id>`) alongside shared `global` memory. Decisions and constraints recorded in `project:payments-api` are automatically compiled into `payments-api` runs without leaking into `project:docs-site`.

---

## Single-Repo vs Multi-Repo Spaces

A Pantheon Space supports `0`, `1`, or `N` Git repositories:

- **Zero-repo Spaces**: useful for research, architecture spikes, RFC drafting, infrastructure planning, or operational runbooks that produce artifacts rather than Git diffs.
- **Single-repo Spaces**: the standard layout. Set `repo_url` and `default_branch` once, and every worker build clones that repo automatically.
- **Multi-repo Spaces**: attach multiple named repositories under `manifest.repos` (`name`, `url`, `default_branch`, `role`). For example, a full-stack service might attach `api`, `web`, and `infra` under one Space so shared architectural decisions live in one Brain scope while individual worker builds target a specific repo alias.

Attach an additional repository from the CLI:

```bash
pantheon api projects repos payments-api \
  -F repos='[{"name":"infra","url":"https://github.com/acme/payments-infra","default_branch":"main","role":"infra"}]'
```

Target a specific repository when starting a run:

```bash
pantheon api runs start \
  --project-id payments-api \
  --repo infra \
  --brief "Add horizontal pod autoscaler targeting 70% CPU utilization"
```

---

## Transactional Space Split

Spaces evolve naturally. A sub-component often starts as an experiment inside an existing Space and later earns its own lifecycle and repository. Rather than losing its accumulated Brain history, use **Transactional Space Split**:

```bash
pantheon api projects split payments-api \
  --new-project-id billing-ledger \
  --new-name "Billing Ledger" \
  -F repo_urls='["https://github.com/acme/billing-ledger"]' \
  -F claim_ids='["clm_01JX7Q2K9P"]'
```

Inside a single database transaction, Pantheon:

1. Creates the new child Space (`billing-ledger`) with its manifest and repo metadata.
2. Moves the claims listed in `claim_ids` into `project:billing-ledger`.
3. Moves any specified `task_ids` into the new Space.
4. Writes provenance cross-links on both the parent and child Space resumes so history remains traceable.

---

## A Decision on a Change That Needs You

Long-running worker builds execute inside Restate durable workflows. When a build completes its automated verification checks, or when it hits a decision it must not take alone, the workflow suspends on a Restate awakeable promise and the change turns into a change that needs you.

Key properties of such a decision:

- **Zero idle RAM**: the worker Kubernetes Job has already terminated and its verified bundle is stored durably. Restate persists the suspended workflow state on disk.
- **Crash and restart survival**: restarting `pantheond`, upgrading Helm releases, or rebooting cluster nodes never loses a pending decision.
- **Bounded iteration**: answering with a retry wakes the suspended workflow with your feedback, dispatches a follow-up build with the prior diff, re-runs all sensors, and updates the same change.

You answer the decision on the change in Forge. The decision card shows the full question, the cause per model, and the options with their price.

| Key | Answer | What happens |
| --- | --- | --- |
| `y` | Approve | The run the option names starts |
| `r` | Retry | The change runs again on the configured workhorse models |
| `n` | Decline | The change stays parked and waits for later |

Land is never offered on a change that needs a decision. The change has to become ready first.

The legacy HTTP API of the old Inbox cards is still served for compatibility. `GET /api/v1/inbox` lists the old decision cards, `POST /api/v1/inbox/{id}/decide` answers one with `approve`, `iterate`, `park` or `retry`, and `POST /api/v1/inbox/{id}/ship` opens a GitHub pull request. Those endpoints are a legacy API. The product surface is Forge.

---

## Ephemeral Side-Peek (`?`)

Sometimes you need a quick answer (a CLI flag, an error code, a syntax reminder, or a second opinion) without polluting your active conversation context or bloating the Space transcript.

Press `?` as the first character of an empty composer (or `Alt+/` in the TUI and PWA) to open **Ephemeral Side-Peek**:

- Side-Peek streams answers in a docked sheet and supports follow-up turns inside it.
- Nothing in Side-Peek is written to your main Stream transcript unless you explicitly choose to keep it.
- Three endings keep context hygiene effortless:
  - `Esc`: dismiss completely with zero trace left in Stream.
  - `Alt+P` (Promote to Stream): append the exchange into the active Stream thread and close the sheet.
  - `Alt+S` (Save to Brain): distill the answer into a durable Brain claim for the active Space or global scope.

---

## Exact Undo (`Alt+Z`) and Retry (`Alt+R`) Semantics

Pantheon separates reversible chat turns from durable worker executions so shortcuts never cause surprise side effects.

### Chat Turns in Stream

- **Undo (`Alt+Z`)**: calls `POST /api/v1/stream/undo` to delete the most recent user message and assistant reply pair from the active Stream scope (`global` or mounted Space). Both turns are removed atomically in reverse insertion order so follow-up messages never see the abandoned turn.
- **Retry (`Alt+R`)**: runs the exact same undo operation and immediately resubmits the prior user prompt against the currently selected foreground model. Useful after switching models or refining a prompt.

### Background Worker Pods

- Undo and Retry **never** cancel, delete, or revert an active or completed Kubernetes worker Job, a pushed Git branch, or a landed change.
- To adjust an active worker run mid-flight, use **Steer** (`pantheon api runs steer <run-id> --message "Keep the public interface stable"`) or **Cancel** (`pantheon api runs cancel <run-id>`).
- To discard a completed build, abandon the change in Forge with `A`. The notice offers `u` to restore it for 8 seconds. Because workers run in ephemeral Jobs and never push to the main branch automatically, abandoning a change leaves your repository untouched.

---

## Space Stages and Lifecycle

Every Space tracks an explicit operational stage so a list of Spaces reflects reality at a glance:

| Stage | Meaning | Typical Actions |
| --- | --- | --- |
| `idea` | An idea with no build underway yet | Mount via `/in <space>`, start a build in the Forge |
| `building` | A build is being implemented right now | Watch the Steps tab, steer the change |
| `live` | The Space has a working result | Land changes, keep the Space as the source of truth |
| `parked` | Intentionally shelved for later without deleting Brain memory | Re-activate anytime or harvest with spare quota |

Older stages are read as their new equivalent: `spark` and `shaping` read as `idea`, `shipping` and `maintaining` read as `live`, and `archived` reads as `parked`. The server always writes the four new values.

Update a Space stage or wake condition from the CLI:

```bash
pantheon api projects stage payments-api \
  --stage parked \
  --wake-condition "after:12h"
```

## Working Across Spaces Without Context Mixing

When you mount a Space with `/in payments-api`, Pantheon scopes Stream turns, Brain recall, and worker builds to `project:payments-api`. When you need a single fact or prior decision from a sibling Space without switching contexts:

- The model calls `pantheon.readProjectResume("billing-ledger")` or `pantheon.recallAcrossProjects("idempotency key", 5)` inside Code Mode.
- Only the requested snippet enters the current turn, keeping `payments-api` memory clean.
- Type `/out` (or open `Ctrl+P` and pick "Back to the global Stream") to return to the global Stream whenever you finish Space-focused work.
