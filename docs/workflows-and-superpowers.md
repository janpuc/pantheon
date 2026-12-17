# Durable Workflows and Superpowers

Interactive chat is great for exploring a problem, but real software engineering takes minutes or hours of cloning repositories, running test suites, iterating on failures, and waiting for human approval. Pantheon delegates all asynchronous engineering work to Restate durable workflows and hardened ephemeral Kubernetes Jobs.

## Restate Virtual Objects and Single-Writer Locking

Every Space maps to a Restate Virtual Object keyed by `project_id`. Restate guarantees single-writer execution semantics per Space and journals every side effect wrapped in `restate.Run(...)`:

- **Deterministic replay**: if `pantheond` restarts mid-build due to a rolling upgrade or node drain, Restate replays completed step results from its durable journal and resumes directly at the active step without re-running finished LLM generations or duplicating side effects.
- **Zero-RAM suspension**: when a workflow pauses at a decision or sleeps on a wake timer, no Go goroutine or worker pod stays running. Restate persists the promise on disk and wakes `pantheond` only when the condition triggers or when you answer in the Forge.

## Non-Root `k8s-job` Worker Lifecycle

When `worker.driver=k8s-job`, `RunWorkflow` dispatches an isolated Kubernetes Job (`pantheon-worker`) for each build or iteration:

1. **Pod security hardening**: runs as non-root (`uid=1000`, `gid=1000`), drops all Linux capabilities (`ALL`), disables privilege escalation, and uses an ephemeral `emptyDir` workspace that disappears when the Job finishes.
2. **Three-tier `mise`-first tooling**: `pantheon-worker` ships with `mise`, `git`, `ripgrep`, `fd`, and `jq` preinstalled. If the target repository includes a `mise.toml` or `.tool-versions`, the worker resolves the exact project toolchain cleanly without ad-hoc `curl | sh` or `apt-get` installs.
3. **Optional shared tool cache PVC**: setting `worker.toolCache.enabled=true` mounts a shared PVC for `mise` downloads so repeated Go, Node, Rust, or Python builds start warm. When using a `ReadWriteOnce` storage class alongside `maxConcurrentRuns > 1`, Pantheon schedules concurrent worker Jobs with pod affinity to the cache volume's node so pods never stall on multi-attach errors.

## Forge Worker Modes

Agent mode works against the pinned checkout. The model reads, edits, and tests files in the sandbox. Model turns and tool batches are journaled separately for API models, and individual calls appear in the Step Rail. A failed verification sends sensor output back into the same conversation for repair. Forge records additions, edits, and deletions without writing the files back over the sandbox.

Subscription models use the same toolset over a run-scoped MCP endpoint. The journal stores each CLI session as one step, with a 15-minute session limit or the remaining run wall clock budget, whichever is shorter.

Bundle mode requests file contents in one JSON response before verification. It remains the automatic choice for empty Spaces and Spaces with only a root README.

## Multi-Language Auto-Sensors and Three-Strike Loop-Breaker

Workers never declare success on unverified code. Before a change turns ready, the worker inspects the repository and executes deterministic verification sensors automatically:

| Repository Markers | Automatic Sensors Run |
| --- | --- |
| `go.mod` | `go vet ./...`, `go test -race ./...` |
| `package.json` | `npm test`, TypeScript `tsc --noEmit` / `npm run build` |
| `pyproject.toml` / `pytest.ini` | `pytest`, `ruff check` (when available) |
| `Cargo.toml` | `cargo test`, `cargo clippy` |
| `Chart.yaml` | `helm lint`, `helm template` |

### Loop-Breaker Escalation

If any sensor fails:

- **Strike 1**: feeds the exact failing command output back to the `code` role model for a targeted fix and re-runs sensors.
- **Strike 2**: rotates to the next configured workhorse model of another family. Whether the build may escalate to the Frontier tier is governed by `roles.escalateToFrontier` (`gate`, `never` or `auto`, see [routing-and-quotas.md](routing-and-quotas.md)).
- **Strike 3**: halts safely instead of burning tokens in an infinite loop, packages the partial diff and complete failure logs, and turns the change into a change that needs you.

## Vertical Step Rail and Mid-Run Steer

Every step executed by a worker (clone, plan, generate, sensor run, escalation, bundle) streams live into the **Step Rail**. You watch it in the Steps tab of the change in Forge, in the "Now Running" bar of the PWA, or from the CLI:

```bash
# Inspect steps for a run
pantheon api runs steps <run-id>

# Send a live course-correction to an active worker without canceling it
pantheon api runs steer <run-id> --message "Keep the public interface backward compatible with v1 callers"

# Cancel a runaway or superseded build
pantheon api runs cancel <run-id>
```

Steer messages are stored durably in Postgres and injected into the worker's next iteration prompt automatically.

## Decisions in the Forge

When a build needs a decision, the change in the Forge shows the question, the cause per model and the options with their price. You answer on the change itself:

| Key | Answer | What happens |
| --- | --- | --- |
| `y` | Approve | The run the option names starts |
| `r` | Retry | The change runs again on the configured workhorse models |
| `n` | Decline | The change stays parked and waits for later |

A change that needs a decision is never offered a landing. Once it is verified it becomes `ready` and then `L` lands it on the Space main branch. The landing can be undone with `u` for 8 seconds.

The legacy pull request flow of earlier releases is still served by the server as a legacy API. `POST /api/v1/inbox/{id}/ship` scans every added line of the verified patch for API keys, private key headers, bearer tokens and high-entropy credentials, creates a `pantheon/<space>-<short-run-id>` branch, pushes it and opens a GitHub pull request with the run summary and the sensor pass table. That endpoint is not part of the product surface any more. Use the Forge.

---

## Four Pantheon-Native Superpowers

### 1. Wake Conditions (Zero-RAM Durable Timers)

A Space can carry a wake condition, for example `after:24h`. The Space sits in the `parked` stage while it waits, and the server evaluates the condition with zero memory overhead:

```bash
# Park a Space with a wake condition
pantheon api projects stage payments-api \
  --stage parked \
  --wake-condition "after:24h"

# Evaluate wake conditions on the parked Spaces
pantheon api wake check
```

The supported conditions are:

| Condition | Wakes the Space when |
| --- | --- |
| `after:<duration>` | The duration has passed since the Space was last touched |
| `always` | The next evaluation |
| `url:<url>` | The URL answers with a success status |
| `inbox_clear` | No legacy decision card is open |

A woken Space returns to the `idea` stage with its wake condition cleared. No worker pod and no goroutine stays alive while the Space waits.

### 2. Spare-Quota Backlog Harvesting

Flat-rate subscription windows expire whether you use them or not. When a pool has significant unused capacity shortly before its reset window, you can harvest that spare quota against low-priority backlog tasks or parked work:

```bash
pantheon api harvest get
pantheon api harvest set --enabled true --min-remaining-pct 40
pantheon api harvest run
```

Harvesting strictly respects the safety ceiling so foreground `chat` headroom stays protected.

### 3. Authenticated Live Preview Proxy (`/preview/{run_id}/`)

When a worker builds web assets, static HTML reports, or frontend previews, Pantheon serves the run's built files behind your existing authentication boundary at:

```text
https://pantheon.example.com/preview/<run_id>/
```

Preview links appear on the change in the Forge and on the Step Rail so you can inspect rendered UI changes on your phone or laptop before you land the change, with zero public unauthenticated exposure.

### 4. Best-of-2 Speculative Races

For high-stakes or ambiguous engineering tasks, dispatch two distinct models in parallel against the exact same repository and brief:

```bash
pantheon api runs race \
  --project-id payments-api \
  --model-a sub/claude/<model> \
  --model-b sub/codex/<model> \
  --brief "Refactor the retry middleware to support jittered exponential backoff with cancellation tests"
```

Both workers run concurrently in isolated Jobs with full sensor verification. Pantheon compares timings and verification verdicts, promotes the verified winner to a ready change in the Forge, records the comparison on your Personal Scoreboard, and lets you inspect both diffs side by side.

---

## Three-Tier `mise`-First Worker Tooling

Rather than building giant multi-gigabyte worker images or running untrusted `curl | sh` installers during builds, `pantheon-worker` standardizes on `mise`:

1. **Tier 1 (Baked base utilities)**: `mise`, `git`, `ripgrep` (`rg`), `fd`, and `jq` are installed directly in `ghcr.io/janpuc/pantheon-worker`.
2. **Tier 2 (Repository-declared toolchains)**: if your repo contains a `mise.toml` or `.tool-versions`, the worker runs `mise trust` and `mise install` automatically before running tests.
3. **Tier 3 (Shared PVC cache)**: enabling `worker.toolCache.enabled=true` mounts a shared cache PVC at `MISE_DATA_DIR` so downloaded runtimes stay warm across builds.

Example repository `mise.toml`:

```toml
[tools]
go = "1.27"
node = "24"
helm = "4.3"
```

## Example `RunWorkflow` Lifecycle via CLI

Start a build, watch its Step Rail progress, steer it if requirements change, inspect the diff, and land the change:

```bash
# 1. Start a durable background run
pantheon api runs start \
  --project-id payments-api \
  --brief "Add idempotency key validation middleware and unit tests"

# 2. Inspect vertical Step Rail entries
pantheon api runs steps <run-id>

# 3. Optional mid-run steer
pantheon api runs steer <run-id> \
  --message "Return HTTP 409 Conflict with Retry-After when an idempotency key is still in flight"

# 4. List the changes of the Space and read the one that needs you
pantheon api forge list --space-id payments-api

# 5. Answer the decision on the change
pantheon api forge decide <change-id> --choice approve

# 6. Land the verified change on the Space main branch
pantheon api forge land <change-id>
```

## GitOps Deployment with Flux (`OCIRepository` + `HelmRelease`)

For Flux-managed clusters, pin both the OCI chart digest and container image digests declaratively:

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: pantheon
  namespace: ai
spec:
  interval: 15m
  layerSelector:
    mediaType: application/vnd.cncf.helm.chart.content.v1.tar+gzip
    operation: copy
  ref:
    tag: 1.36.2
  url: oci://ghcr.io/janpuc/charts/pantheon
```
