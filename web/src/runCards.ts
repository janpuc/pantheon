import type { ForgeChange, RunStep, StreamEventRecord } from "./api";

// RunCardEvent is the payload of one run_card Stream event, one milestone of a run.
export interface RunCardEvent {
  run_id: string;
  space_id: string;
  state: "started" | "forked" | "ready" | "delivered" | "failed" | "reverted" | "undone" | string;
  text: string;
  turn_id?: string;
  model?: string;
  fork_kind?: "subscription" | "failover" | "parallel" | "ci_repair" | string;
  attempt?: number;
  related_run_id?: string;
  change_id?: string;
  change_number?: number;
  display_id?: string;
  diff_stat?: string;
  reason?: string;
}

// RunCardFork is an agent that joined a run.
export interface RunCardFork {
  id: string;
  kind?: string;
  model?: string;
  text: string;
  state?: string;
}

// RunCard is one run started from the conversation, folded from its milestones.
export interface RunCard {
  runId: string;
  spaceId: string;
  state: string;
  text: string;
  reason?: string;
  model?: string;
  changeId?: string;
  displayId?: string;
  diffStat?: string;
  startedAt: string;
  forks: RunCardFork[];
}

export function runCardEnded(state: string): boolean {
  return ["ready", "delivered", "failed", "reverted", "undone"].includes(state);
}

function forkOf(card: RunCard, id: string): RunCardFork {
  let f = card.forks.find((x) => x.id === id);
  if (!f) {
    f = { id, text: "" };
    card.forks.push(f);
  }
  return f;
}

function applyRunCard(card: RunCard, c: RunCardEvent) {
  if (c.run_id !== card.runId) {
    const f = forkOf(card, c.run_id);
    f.model = f.model || c.model;
    f.text = f.text || "Another agent is trying the change.";
    if (runCardEnded(c.state)) f.state = c.state;
    return;
  }
  if (c.state === "forked") {
    const f = forkOf(card, c.related_run_id || `${c.fork_kind || "fork"}-${c.attempt || 0}`);
    f.kind = c.fork_kind;
    f.text = c.text || f.text;
    f.model = c.model || f.model;
  } else if (c.state === "started") {
    card.model = card.model || c.model;
  } else {
    card.state = c.state;
    card.text = c.text;
    card.reason = c.reason;
    card.diffStat = c.diff_stat || card.diffStat;
  }
  card.spaceId = c.space_id || card.spaceId;
  if (c.change_id) {
    card.changeId = c.change_id;
    card.displayId = c.display_id || card.displayId;
  }
}

// foldRunCards groups run_card events by run, in the order the runs started. A run named
// as the related run of a fork joins the card of the run that forked it. Events are
// deduplicated by ID.
export function foldRunCards(events: StreamEventRecord[]): Map<string, { card: RunCard; firstEventId: string }> {
  const parents = new Map<string, string>();
  for (const ev of events) {
    const c = ev.payload as unknown as RunCardEvent;
    if (ev.kind === "run_card" && c?.state === "forked" && c.related_run_id && c.related_run_id !== c.run_id) parents.set(c.related_run_id, c.run_id);
  }
  const seen = new Set<string>();
  const out = new Map<string, { card: RunCard; firstEventId: string }>();
  for (const ev of events) {
    if (ev.kind !== "run_card" || seen.has(ev.id)) continue;
    seen.add(ev.id);
    const c = ev.payload as unknown as RunCardEvent;
    if (!c?.run_id) continue;
    const owner = parents.get(c.run_id) || c.run_id;
    let entry = out.get(owner);
    if (!entry) {
      entry = { card: { runId: owner, spaceId: c.space_id, state: "started", text: "", startedAt: ev.created_at, forks: [] }, firstEventId: ev.id };
      out.set(owner, entry);
    }
    applyRunCard(entry.card, c);
  }
  return out;
}

// orderRunCards moves the run_card events of a turn behind the reply of that turn. A card
// is written while the turn still runs, so it is stored before the reply it belongs to.
// Replies stored without a turn ID answer the cards since the last prompt.
export function orderRunCards(events: StreamEventRecord[]): StreamEventRecord[] {
  const isReply = (e: StreamEventRecord) => e.kind === "assistant_msg" || e.kind === "turn_error";
  const turnOf = (e: StreamEventRecord) => (e.payload as { turn_id?: string } | undefined)?.turn_id || "";
  const replyAt = new Map<string, number>();
  events.forEach((e, i) => { if (isReply(e) && turnOf(e)) replyAt.set(turnOf(e), i); });
  const after = new Map<number, StreamEventRecord[]>();
  const moved = new Set<number>();
  events.forEach((e, i) => {
    if (e.kind !== "run_card" || !turnOf(e)) return;
    let at = replyAt.get(turnOf(e));
    for (let j = i + 1; at === undefined && j < events.length && events[j].kind !== "user_msg"; j++) {
      if (isReply(events[j]) && !turnOf(events[j])) at = j;
    }
    if (at === undefined || at <= i) return;
    after.set(at, [...(after.get(at) || []), e]);
    moved.add(i);
  });
  return events.flatMap((e, i) => [...(moved.has(i) ? [] : [e]), ...(after.get(i) || [])]);
}

// runCardDiff turns "4 files changed, +117/-18" into "+117 -18".
export function runCardDiff(stat?: string): string {
  const m = /\+(\d+)\s*\/\s*-(\d+)/.exec(stat || "");
  return m ? `+${m[1]} -${m[2]}` : "";
}

// runCardEndLine is the one sentence a finished card ends with.
export function runCardEndLine(card: RunCard): string {
  const id = card.displayId || "the change";
  const diff = runCardDiff(card.diffStat);
  switch (card.state) {
    case "delivered":
      return [`Delivered ${id}`, diff, "verified"].filter(Boolean).join(", ");
    case "ready":
      return [`Ready ${id}`, diff, "verified"].filter(Boolean).join(", ");
    case "failed":
      return `Could not finish: ${(card.reason || "the build stopped").replace(/\.+$/, "")}.`;
  }
  return card.text || "Finished.";
}

// runPhaseWords says in plain words what a run does in a phase.
export function runPhaseWords(phase?: string): string {
  const p = (phase || "").toLowerCase();
  if (/deploy|release|ship/.test(p)) return "Deploying";
  if (/sandbox|claim|prepare|setup|plan/.test(p)) return "Preparing a workspace";
  if (/verify|sensor|test|check|review|audit/.test(p)) return "Checking the change";
  if (/generate|agent|code|write|implement/.test(p)) return "Writing the change";
  if (/finish|land|deliver|publish/.test(p)) return "Wrapping up";
  return "Working on it";
}

// runStepWords uses the tool name and primary argument, never the recorded output.
export function runStepWords(step?: RunStep): string {
  if (!step || step.phase !== "tool") return runPhaseWords(step?.phase);
  const [tool, ...words] = (step.summary || "").split(/\s+/);
  const arg = words.join(" ");
  const file = (arg.split("/").pop() || "").slice(0, 60);
  switch (tool) {
    case "edit_file":
    case "write_file": return file ? `Editing ${file}` : "Editing files";
    case "read_file":
    case "read_output": return file ? `Reading ${file}` : "Reading files";
    case "list_files": return "Listing files";
    case "find_files": return "Finding files";
    case "search": return "Searching files";
    case "spot": return "Scanning code";
    case "tools": return "Finding tools";
    case "code": return "Running script";
    case "run_sensors": return "Running tests";
    case "run": return /\b(test|vitest|pytest)\b/.test(arg) ? "Running tests" : "Running a command";
    case "preview":
    case "publish_preview":
    case "check_page": return "Checking the page";
    case "git_diff": return "Reviewing edits";
    case "query_logs": return "Checking logs";
    case "query_metrics": return "Checking metrics";
    case "finish": return "Wrapping up";
    default: return "Working on it";
  }
}

export function runCardNow(change: ForgeChange | undefined, step: RunStep | undefined): string {
  switch (change?.status) {
    case "gate": return "Waiting for a decision";
    case "conflict": return "Needs a conflict resolved";
    case "frozen": return "Paused";
  }
  return step ? runStepWords(step) : runPhaseWords(change?.current_step);
}

// Agent View helpers mirror internal/tui/agentview.go so Web step lines match the TUI.

// stripUntrustedFences drops untrusted output fence lines so a reader sees the real message.
export function stripUntrustedFences(text?: string): string {
  const lines = (text || "").split("\n").filter((line) => {
    const trimmed = line.trim();
    return !(trimmed.startsWith("<<UNTRUSTED_OUTPUT") || trimmed.startsWith("<<END_UNTRUSTED_OUTPUT"));
  });
  return lines.join("\n").trim();
}

function firstNonEmptyLine(text?: string): string {
  for (const line of (text || "").split("\n")) {
    const trimmed = line.trim();
    if (trimmed) return trimmed;
  }
  return "";
}

function firstNonEmptyText(...values: string[]): string {
  for (const value of values) {
    const trimmed = (value || "").trim();
    if (trimmed) return trimmed;
  }
  return "";
}

const AGENT_STEP_WORDS: Record<string, string> = {
  write_file: "write",
  edit_file: "edit",
  read_file: "read",
  search: "search",
  list_files: "list",
  find_files: "find",
  spot: "spot",
  read_output: "read",
  git_diff: "diff",
  tools: "tools",
  shell: "run",
  run: "run",
  bash: "run",
  exec: "run",
  run_sensors: "check",
  publish_preview: "page",
  preview: "page",
  ask_advisor: "advise",
  ask_user: "ask",
  fork_agent: "helper",
  code: "code",
  finish: "finish",
};

// agentTool is the tool of a step and the rest of its summary.
export function agentTool(step?: RunStep): { tool: string; rest: string } {
  const stepName = (step?.step_name || "").trim();
  const summary = (step?.summary || "").trim();
  if (stepName.startsWith("agent_tools")) {
    const at = summary.search(/\s/);
    if (at < 0) return { tool: summary.toLowerCase(), rest: "" };
    return { tool: summary.slice(0, at).toLowerCase(), rest: summary.slice(at + 1).trim() };
  }
  return {
    tool: stepName.toLowerCase(),
    rest: summary.startsWith(stepName) ? summary.slice(stepName.length).trim() : summary,
  };
}

// agentStepWord names a step in one short word, phase first and tool name second.
export function agentStepWord(step?: RunStep): string {
  switch ((step?.phase || "").trim()) {
    case "verify": return "check";
    case "finish": return "done";
    case "sandbox": return "setup";
    case "deploy": return "deploy";
  }
  const { tool } = agentTool(step);
  const mapped = AGENT_STEP_WORDS[tool];
  if (mapped) return mapped;
  const fallback = tool || (step?.phase || "").trim() || "step";
  return fallback.slice(0, 10);
}

// agentStepCarriesSummary reports whether a phase renders as a step line labeled by its summary.
export function agentStepCarriesSummary(phase?: string): boolean {
  switch ((phase || "").trim()) {
    case "verify":
    case "finish":
    case "sandbox":
    case "deploy":
      return true;
    default:
      return false;
  }
}

// stepSensorFailed detects a sensor call that succeeded at the transport layer but failed sensors.
export function stepSensorFailed(step?: RunStep): boolean {
  if (agentStepWord(step) !== "check") return false;
  return firstNonEmptyLine(stripUntrustedFences(step?.stdout_tail)) === "All sensors passed: false";
}

export function stepFailed(step?: RunStep): boolean {
  const status = (step?.status || "").trim().toLowerCase();
  if (status === "failed" || status === "error") return true;
  return stepSensorFailed(step);
}

const DIAGNOSTIC_HINTS = ["failed", "error", "panic", "timeout", "deadline"];

// stepDiagnosticLines picks the lines a reader needs from a failed step.
export function stepDiagnosticLines(step?: RunStep, maxLines = 3): string[] {
  const raw = firstNonEmptyText(
    stripUntrustedFences(step?.stderr_tail),
    stripUntrustedFences(step?.stdout_tail),
    (step?.detail || "").trim()
  );
  if (!raw) return [];
  const all = raw
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "" && line !== "All sensors passed: false");
  if (all.length === 0) return [];
  const picked: string[] = [];
  for (const line of all) {
    const low = line.toLowerCase();
    if (DIAGNOSTIC_HINTS.some((hint) => low.includes(hint))) {
      picked.push(line);
      if (picked.length >= maxLines) return picked;
    }
  }
  if (picked.length > 0) return picked;
  return all.slice(-maxLines);
}

// stepDetailText is the expanded output of a step.
export function stepDetailText(step?: RunStep): string {
  return firstNonEmptyText(
    stripUntrustedFences(step?.stdout_tail),
    stripUntrustedFences(step?.stderr_tail),
    (step?.detail || "").trim()
  );
}
