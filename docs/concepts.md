# Core Concepts

Pantheon v2.0.0 is the self-evolving OS release. It adds per-Space MCP route allowlists, cross-Space `fork`, honest friction metrics, hard RSI path locks, a sealed Pantheon versus Pi bench, Myth Hunter discoveries inside Morning Reveal, and the optional `hermes` remote Mac worker.

Stream is your workspace. Ask a question, think through a plan, request a review or do research in the conversation. The Mouth answers directly. When you ask to change files in a Space, Pantheon starts the work and reports back to the same conversation.

## Stream and change history

- **Global Stream** is for cross-Space questions and work. No Space is mounted.
- **Space Stream** starts with `/in <space>`. It brings in that Space's repository, working context and memory without leaving the conversation.
- **Forge** is change history, available when you need it. Open a change to see its diff, verification details or X-Ray events. You do not need to watch those details to get a result.

Stream records when work starts, when another agent joins, and what was delivered or why it failed. A delivered result includes the change number and diff stat. Undo the landing from change history if the result is not what you wanted.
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

- **Zero-repo Spaces**: keep context without a remote. If you ask for a file change, the Space uses a native repository. Asking for research or a plan still gets an answer in Stream.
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

## Delivery and recovery

Every Space uses one of four explicit delivery modes. `manual` leaves a verified change ready for review, `land` lands it onto the Space main branch, `publish` lands and mirrors it to the remote repository, and `deploy` also verifies the revision-bound live check. Legacy `auto` resolves to `publish` for repo-backed Spaces and `land` for local Spaces, and `review` resolves to `manual`.

Failed verification is retried by the same model and leaves a failed draft if the build gets stuck. It does not open a decision card. Provider failures can switch models within the same role and tier. Only `auto` can escalate a large build to Frontier after the same work failure repeats twice in a row. Pantheon asks before actions that cannot be undone. Old decision cards are still available through the Forge and Inbox APIs.

Undo never rewrites a public branch. A Space with a remote gets a new revert commit and a normal push. A Space with no remote can reset its local main ref when that landing is still at its tip. If a revert conflicts or the remote rejects the push, Pantheon reports the failure instead of overwriting history.

After an automatic GitHub mirror push, Pantheon watches the pushed commit's check runs for up to 20 minutes. If CI turns red, one repair build gets the failed job names and available log tails. If the repair fails or also turns red, Pantheon reverts the delivery. If CI never reports a result, Pantheon records that it could not confirm CI. The delivery history records each action.
---

## Ephemeral Side-Peek (`?`)

Sometimes you need a quick answer (a CLI flag, an error code, a syntax reminder, or a second opinion) without polluting your active conversation context or bloating the Space transcript.

Press `?` as the first character of an empty composer (or `Alt+/` in the TUI and PWA) to open **Ephemeral Side-Peek**:

- Side-Peek streams answers in a docked sheet and supports follow-up turns inside it.
- A Side-Peek exchange stays out of your main transcript unless you explicitly keep it. If you ask for a file change and work starts, its run cards still appear in the originating Stream.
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
- Abandon an unlanded draft without changing the branch. To reverse a delivered change, use the change's Undo action, not chat Undo.

---

## Space Stages and Lifecycle

Every Space tracks an explicit operational stage so a list of Spaces reflects reality at a glance:

| Stage | Meaning | Typical Actions |
| --- | --- | --- |
| `idea` | An idea with no build underway yet | Mount via `/in <space>` and ask for a change |
| `building` | A build is being implemented right now | Follow the run card or steer the change |
| `live` | The Space has a working result | View deliveries and undo from history if needed |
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
- The `fork` tool can spawn a child Agent in the current Space or in another Space with that Space's Brain packet, repositories, and MCP route allowlist. The child Agent keeps `ParentID` pointing at its caller.
- Type `/out` (or open `Ctrl+P` and pick "Back to the global Stream") to return to the global Stream whenever you finish Space-focused work.

## Per-Space MCP Route Allowlists

Spaces without an MCP route configuration allow every connected gateway route. Configure a Space with `PUT /api/v1/projects/{id}/mcp-routes` or `PATCH /api/v1/projects/{id}` to enforce an allowlist:

```bash
pantheon api projects mcp-routes kubernetes \
  -F allowed_mcp_routes='["kubectl","flux"]'
```

An empty configured allowlist denies every external MCP route. Both Code Mode discovery and execution enforce the allowlist, and Agent telemetry routes such as `prometheus` and `victoria-logs` are filtered through the same Space manifest.

## Honest Friction, RSI Path Locks, and Sealed Bench

`GET /api/v1/rsi/metrics` computes forced friction counters and outcome metrics read only from the commit-ordered event log, Spaces, Agents, and scoreboard statistics. Forced friction counters include liveness questions, relay pastes, rubber-stamp acknowledgements, opaque stalls, repeated corrections, and guard refusals. Voluntary watching and Play steering such as `agent.steered` or Agent dives never increment any friction counter.

Self-evolution delivery cannot edit or delete the sealed guard, delivery policy, advisor, friction evaluator, or bench files. Any `purpose == "self"` run, and any `tend` run on the `pantheon` Space, is rejected in Go before land or publish with failure class `rsi_protected_path` and one Blocked item. `tools/rsi --suite=bench` runs an external `--bench-dir` task set or a built-in three-task smoke fixture, stages the first three dev tasks before the full set, stops early on a dev regression, and compares candidates against `--pi-cmd` with Pareto scoring and a two-sigma noise band. Solved rate can never drop.

## Myth Hunter and Remote Mac Worker

The low-priority Myth Hunter runs on background_allowed spare quota and does zero work when quota is unknown. It inspects scoreboard stats, friction metrics, and live Spaces, then tucks at most one `model_upgrade`, `rule_candidate`, or `space_link` discovery into the next Morning Reveal. Seen discoveries are deduplicated so the same myth never repeats across consecutive reveals.

Optional Mac jobs can be queued with `POST /api/v1/remote-workers/jobs` and picked up by `pantheon worker --name hermes --builds-dir ~/Builds --once` or a polling loop. The worker validates that `script_path` stays strictly inside the checked-out repository with no traversal or shell metacharacters, runs only an executable file directly, and posts the exit code and output back to `/api/v1/remote-workers/jobs/{id}/complete`. Completion emits `agent.step` and `agent.finished` into the same Glass Pane Agent row.
