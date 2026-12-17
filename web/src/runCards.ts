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
  if (/sandbox|claim|prepare|setup|plan/.test(p)) return "Preparing a workspace";
  if (/verify|sensor|test|check|review|audit/.test(p)) return "Checking the change";
  if (/generate|agent|code|write|implement/.test(p)) return "Writing the change";
  if (/finish|land|deliver|publish/.test(p)) return "Wrapping up";
  return "Working on it";
}

// runCardNow is what a live card shows while its run works.
export function runCardNow(change: ForgeChange | undefined, step: RunStep | undefined): string {
  switch (change?.status) {
    case "gate":
      return "Waiting for a decision in the history";
    case "conflict":
      return "Hit a conflict, open the history to resolve it";
    case "frozen":
      return "Paused";
    case undefined:
    case "forging":
      return runPhaseWords(step?.phase || change?.current_step);
  }
  return "Finishing up";
}

// deliveryEventWords says what a delivery event of a change means.
export function deliveryEventWords(kind: string, detail?: string): string {
  const words: Record<string, string> = {
    landed: "Landed on main",
    mirror_failed: "Could not push to the remote",
    delivery_failed: "Could not deliver",
    ci_watching: "Watching CI",
    ci_passed: "CI passed",
    ci_failed: "CI failed",
    ci_unknown: "CI did not finish in time",
    ci_repair_started: "Started a repair",
    ci_repair_passed: "The repair passed CI",
    ci_repair_failed: "The repair failed CI",
    ci_repair_unknown: "The repair CI did not finish in time",
    ci_reverted: "Reverted because CI still failed",
    ci_revert_failed: "Could not revert",
  };
  const base = words[kind] || kind.replace(/_/g, " ");
  const d = (detail || "").split(/\s+/).filter(Boolean).join(" ");
  return d ? `${base}: ${d}` : base;
}
