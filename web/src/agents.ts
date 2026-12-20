import type { AgentV2, BlockedItemV2, OrderedEventV2, PreviewV2, Project, V2Event } from "./api";

const ACTIVE_AGENT_STATUSES = new Set(["running", "queued", "waiting", "pending", "claimed", "active"]);

export function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

export function fieldString(data: Record<string, unknown> | undefined, ...keys: string[]): string {
  if (!data) return "";
  for (const key of keys) {
    const value = data[key];
    if (typeof value === "string" && value.trim()) return value.trim();
  }
  return "";
}

function truncateSingleLine(text: string, max: number): string {
  const single = (text || "").replace(/\s+/g, " ").trim();
  return single.length > max ? single.slice(0, max).trim() : single;
}

export function isAgentActive(status?: string): boolean {
  return ACTIVE_AGENT_STATUSES.has((status || "").trim().toLowerCase());
}

export function agentIntentSlug(intent?: string): string {
  const words = (intent || "").toLowerCase().split(/[^a-z0-9]+/).filter(Boolean).slice(0, 2);
  const slug = words.join("-").slice(0, 18).replace(/-+$/, "");
  return slug;
}

function looksLikeULID(value: string): boolean {
  return /^[0-9A-HJKMNP-TV-Z]{26}$/.test(value);
}

export function agentDisplayName(agent?: Partial<AgentV2> | null): string {
  if (!agent) return "Agent";
  const name = (agent.name || "").trim();
  if (name && !looksLikeULID(name)) return name;
  const slug = agentIntentSlug(agent.intent);
  if (slug) return slug;
  const purpose = (agent.purpose || "").trim();
  if (purpose) return purpose;
  return "Agent";
}

export function agentOutcome(status?: string): string {
  const value = (status || "").trim().toLowerCase();
  switch (value) {
    case "running":
    case "queued":
    case "pending":
    case "claimed":
    case "active":
      return "Running";
    case "waiting":
      return "Waiting";
    case "stalled":
      return "Stalled";
    case "succeeded":
    case "done":
    case "completed":
    case "ready":
      return "Done";
    case "failed":
    case "error":
    case "timed_out":
      return "Failed";
    case "cancelled":
    case "canceled":
      return "Cancelled";
    default:
      return status && status.trim() ? status.trim() : "Idle";
  }
}

export function agentStatusTone(status?: string): string {
  const value = (status || "").trim().toLowerCase();
  if (value === "failed" || value === "error" || value === "timed_out" || value === "stalled") return "text-[var(--crimson)]";
  if (value === "succeeded" || value === "done" || value === "completed" || value === "ready") return "text-emerald-600 dark:text-emerald-400";
  if (isAgentActive(value)) return value === "waiting" ? "text-[var(--amber)]" : "text-[var(--oculus)]";
  return "text-[var(--ink-secondary)]";
}

export function formatAgentElapsed(startedAt?: string, finishedAt?: string, now = Date.now()): string {
  const start = startedAt ? Date.parse(startedAt) : NaN;
  if (!Number.isFinite(start)) return "";
  const end = finishedAt ? Date.parse(finishedAt) : now;
  const ms = Math.max(0, (Number.isFinite(end) ? end : now) - start);
  const secs = Math.floor(ms / 1000);
  if (secs < 60) return `${secs}s`;
  return `${Math.floor(secs / 60)}m ${secs % 60}s`;
}

export interface AgentRow {
  agent: AgentV2;
  depth: number;
}

// orderedLiveAgents places active children directly under their active parents.
export function orderedLiveAgents(agents: AgentV2[]): AgentRow[] {
  const active = agents.filter((agent) => isAgentActive(agent.status)).slice().sort((a, b) => {
    const at = Date.parse(a.started_at || "");
    const bt = Date.parse(b.started_at || "");
    if (Number.isFinite(at) && Number.isFinite(bt) && at !== bt) return at - bt;
    return (a.id || a.name || "").localeCompare(b.id || b.name || "");
  });
  const indexByID = new Map<string, number>();
  active.forEach((agent, index) => indexByID.set(agent.id || agent.name, index));
  const children = new Map<number, number[]>();
  const roots: number[] = [];
  active.forEach((agent, index) => {
    const parentIndex = agent.parent_id ? indexByID.get(agent.parent_id) : undefined;
    if (parentIndex !== undefined && parentIndex !== index) {
      const list = children.get(parentIndex) || [];
      list.push(index);
      children.set(parentIndex, list);
    } else {
      roots.push(index);
    }
  });
  const out: AgentRow[] = [];
  const seen = new Set<number>();
  const walk = (index: number, depth: number) => {
    if (seen.has(index) || depth > 6) return;
    seen.add(index);
    out.push({ agent: active[index], depth });
    for (const child of children.get(index) || []) walk(child, depth + 1);
  };
  roots.forEach((index) => walk(index, 0));
  active.forEach((_, index) => {
    if (!seen.has(index)) walk(index, 0);
  });
  return out;
}

export function normalizePreview(preview: PreviewV2): PreviewV2 {
  const url = (preview.url || "").trim() || (preview.agent_id ? `/preview/${encodeURIComponent(preview.agent_id)}/` : "");
  return { ...preview, url, status: (preview.status || "ready").trim() || "ready" };
}

export function previewIsActive(preview: PreviewV2, now = Date.now()): boolean {
  const status = (preview.status || "").trim().toLowerCase();
  if (status === "expired" || status === "deleted" || status === "abandoned") return false;
  if (preview.expires_at) {
    const expires = Date.parse(preview.expires_at);
    if (Number.isFinite(expires) && expires <= now) return false;
  }
  return true;
}

export function previewFromAgent(agent: AgentV2): PreviewV2 | null {
  if (!agent.preview_url && !agent.screenshot_artifact_id) return null;
  const key = agent.id || agent.name;
  return normalizePreview({
    id: `agent:${key}`,
    agent_id: key,
    space_id: agent.space_id,
    kind: "preview",
    url: agent.preview_url || `/preview/${encodeURIComponent(key)}/`,
    artifact_id: agent.screenshot_artifact_id,
    status: "ready",
    created_at: agent.started_at,
    updated_at: agent.finished_at || agent.started_at,
  });
}

export function previewsForAgent(
  previews: PreviewV2[],
  agent: AgentV2 | null | undefined,
  extra: PreviewV2[] = [],
  now = Date.now()
): PreviewV2[] {
  if (!agent && extra.length === 0) return [];
  const keyOf = (preview: PreviewV2) => preview.id || `${preview.agent_id}:${preview.url || ""}`;
  const found = new Map<string, PreviewV2>();
  const matches = (preview: PreviewV2) => !agent || !preview.agent_id || preview.agent_id === agent.id || preview.agent_id === agent.name;
  for (const preview of [...extra, ...previews]) {
    if (!matches(preview)) continue;
    const normalized = normalizePreview(preview);
    if (!previewIsActive(normalized, now)) continue;
    found.set(keyOf(normalized), normalized);
  }
  if (found.size === 0 && agent) {
    const fallback = previewFromAgent(agent);
    if (fallback) found.set(keyOf(fallback), fallback);
  }
  return Array.from(found.values()).sort((a, b) => (b.updated_at || "").localeCompare(a.updated_at || "") || (a.id || "").localeCompare(b.id || ""));
}

export interface PreviewCardEntry {
  preview: PreviewV2;
  title: string;
  model?: string;
}

export function streamPreviewList(previews: PreviewV2[], agents: AgentV2[], now = Date.now()): PreviewCardEntry[] {
  const agentByID = new Map<string, AgentV2>();
  for (const agent of agents) agentByID.set(agent.id || agent.name, agent);
  const seenKeys = new Set<string>();
  const seenAgents = new Set<string>();
  const out: PreviewCardEntry[] = [];
  const sorted = previews
    .map(normalizePreview)
    .filter((preview) => previewIsActive(preview, now))
    .sort((a, b) => (b.updated_at || "").localeCompare(a.updated_at || "") || (a.id || "").localeCompare(b.id || ""));
  for (const preview of sorted) {
    const key = preview.id || `${preview.agent_id}:${preview.url || ""}`;
    if (seenKeys.has(key)) continue;
    seenKeys.add(key);
    const agent = preview.agent_id ? agentByID.get(preview.agent_id) : undefined;
    if (agent) seenAgents.add(agent.id || agent.name);
    out.push({ preview, title: agent ? agentDisplayName(agent) : "Preview", model: agent?.model });
  }
  for (const agent of agents) {
    const id = agent.id || agent.name;
    if (seenAgents.has(id)) continue;
    const fallback = previewFromAgent(agent);
    if (!fallback) continue;
    const key = fallback.id || `${fallback.agent_id}:${fallback.url || ""}`;
    if (seenKeys.has(key)) continue;
    seenKeys.add(key);
    seenAgents.add(id);
    out.push({ preview: fallback, title: agentDisplayName(agent), model: agent.model });
  }
  out.sort((a, b) => {
    const byTitle = a.title.localeCompare(b.title);
    return byTitle !== 0 ? byTitle : (a.preview.url || "").localeCompare(b.preview.url || "");
  });
  return out;
}

export function eventAgentID(event: V2Event): string {
  const direct = (event.agent_id || "").trim();
  if (direct) return direct;
  const data = event.data || {};
  const explicit = fieldString(data, "agent_id", "run_id");
  if (explicit) return explicit;
  if (event.kind.startsWith("agent.")) return fieldString(data, "id");
  return "";
}

function cleanToolLabel(tool: string): string {
  return tool.replace(/[_\-]+/g, " ").trim();
}

export function stepSummaryFromEvent(event: V2Event): string {
  const data = event.data || {};
  const direct = fieldString(data, "summary", "text", "message");
  if (direct) return truncateSingleLine(direct, 140);
  const kind = fieldString(data, "kind");
  if (kind === "advisor") {
    const decision = fieldString(data, "decision");
    const askKind = fieldString(data, "ask_kind");
    if (decision) return `Advisor ${decision}${askKind ? ` for ${askKind}` : ""}`;
  }
  const tool = fieldString(data, "tool", "step_name", "phase");
  if (tool) {
    const status = fieldString(data, "status");
    const output = fieldString(data, "output", "detail", "reason");
    const parts = [cleanToolLabel(tool), status].filter(Boolean);
    if (output) parts.push(truncateSingleLine(output, 90));
    return parts.join("  ");
  }
  const output = fieldString(data, "output", "detail", "reason", "status");
  if (output) return truncateSingleLine(output, 90);
  return event.kind;
}

export function eventNarration(event: V2Event): string {
  const data = event.data || {};
  switch (event.kind) {
    case "agent.started": {
      const name = fieldString(data, "name") || "Agent";
      const rest = fieldString(data, "intent", "purpose");
      return `Started ${name}${rest ? `  ${truncateSingleLine(rest, 120)}` : ""}`;
    }
    case "agent.step":
      return `Step  ${stepSummaryFromEvent(event)}`;
    case "agent.waiting":
      return `Waiting  ${fieldString(data, "wait_reason", "reason") || stepSummaryFromEvent(event)}`;
    case "agent.stalled":
      return `Stalled  ${fieldString(data, "reason") || stepSummaryFromEvent(event)}`;
    case "agent.steered":
      return `Steered  ${fieldString(data, "message", "steer")}`;
    case "agent.finished":
      return `Finished  ${fieldString(data, "status") || "done"}`;
    case "preview.ready":
    case "preview.updated":
    case "preview.expired": {
      const status = fieldString(data, "status") || event.kind.replace("preview.", "");
      const url = fieldString(data, "url");
      return `Preview  ${status}${url ? `  ${url}` : ""}`;
    }
    case "blocked.opened":
      return `Blocked  ${fieldString(data, "title") || "Needs your answer"}`;
    case "blocked.closed":
      return `Unblocked  ${fieldString(data, "title") || "Answered"}`;
    case "result.ready":
      return "Result  ready";
    case "result.landed":
      return "Result  landed";
    case "result.published":
      return "Result  published";
    case "result.deployed":
      return "Result  deployed";
    case "result.undone":
      return "Result  undone";
    case "msg.user":
      return `You  ${truncateSingleLine(fieldString(data, "text"), 140)}`;
    case "msg.agent":
      return `Agent  ${truncateSingleLine(fieldString(data, "text"), 140)}`;
    case "msg.mirror":
      return `Note  ${truncateSingleLine(fieldString(data, "text"), 140)}`;
    case "msg.reveal":
      return `Reveal  ${truncateSingleLine(fieldString(data, "text"), 140)}`;
    default:
      return event.kind;
  }
}

export function normalizeOrderedEvent(event: OrderedEventV2): V2Event {
  const data = isRecord(event.data) ? event.data : {};
  return {
    seq: typeof event.seq === "number" ? event.seq : 0,
    id: event.id,
    kind: event.kind,
    space_id: typeof event.space_id === "string" ? event.space_id : undefined,
    agent_id: typeof event.agent_id === "string" ? event.agent_id : fieldString(data, "agent_id", "run_id") || undefined,
    data,
    created_at: event.created_at,
  };
}

function emptyAgent(id: string, spaceID: string, startedAt: string): AgentV2 {
  return { id, space_id: spaceID, name: "Agent", purpose: "", intent: "", status: "running", model: "", started_at: startedAt };
}

function mergeAgent(base: AgentV2, patch: Partial<AgentV2>): AgentV2 {
  const merged: AgentV2 = { ...base, ...patch };
  merged.name = agentDisplayName(merged);
  merged.purpose = merged.purpose || base.purpose || "";
  merged.intent = merged.intent || base.intent || "";
  merged.model = merged.model || base.model || "";
  merged.status = merged.status || base.status || "running";
  merged.space_id = merged.space_id || base.space_id || "";
  merged.started_at = merged.started_at || base.started_at || new Date().toISOString();
  return merged;
}

export function applyAgentEvent(agents: AgentV2[], event: V2Event): AgentV2[] {
  if (!event.kind.startsWith("agent.")) return agents;
  const id = eventAgentID(event) || fieldString(event.data, "id");
  if (!id) return agents;
  const data = event.data || {};
  const index = agents.findIndex((agent) => (agent.id || agent.name) === id || (agent.name && agent.name.toLowerCase() === id.toLowerCase()));
  const existing = index >= 0 ? agents[index] : null;
  const nowISO = event.created_at || new Date().toISOString();
  let next: AgentV2;
  if (event.kind === "agent.started") {
    const started: Partial<AgentV2> = {
      id,
      space_id: fieldString(data, "space_id") || event.space_id || existing?.space_id || "",
      parent_id: fieldString(data, "parent_id") || existing?.parent_id,
      name: fieldString(data, "name") || existing?.name || "",
      purpose: fieldString(data, "purpose") || existing?.purpose || "",
      intent: fieldString(data, "intent") || existing?.intent || "",
      status: fieldString(data, "status") || "running",
      model: fieldString(data, "model") || existing?.model || "",
      started_at: fieldString(data, "started_at") || existing?.started_at || nowISO,
      latest_step_summary: fieldString(data, "summary") || existing?.latest_step_summary || "",
    };
    next = existing
      ? mergeAgent(existing, started)
      : mergeAgent(emptyAgent(id, started.space_id || "", started.started_at || nowISO), started);
  } else if (event.kind === "agent.step" || event.kind === "agent.waiting" || event.kind === "agent.stalled") {
    const summary = stepSummaryFromEvent(event);
    const status = event.kind === "agent.waiting" ? "waiting" : event.kind === "agent.stalled" ? "stalled" : "running";
    const patch: Partial<AgentV2> = {
      id,
      status,
      latest_step_summary: summary,
      space_id: event.space_id || existing?.space_id || "",
    };
    if (event.kind === "agent.waiting") patch.wait_reason = fieldString(data, "wait_reason", "reason") || summary;
    if (event.kind === "agent.stalled") patch.wait_reason = fieldString(data, "reason") || summary;
    next = existing
      ? mergeAgent(existing, patch)
      : mergeAgent(emptyAgent(id, patch.space_id || "", nowISO), patch);
  } else if (event.kind === "agent.steered") {
    const message = fieldString(data, "message", "steer");
    const patch: Partial<AgentV2> = {
      id,
      latest_step_summary: message ? `Steered: ${truncateSingleLine(message, 90)}` : "Steered",
    };
    next = existing
      ? mergeAgent(existing, patch)
      : mergeAgent(emptyAgent(id, event.space_id || "", nowISO), patch);
  } else if (event.kind === "agent.finished") {
    const status = fieldString(data, "status") || "succeeded";
    const summary = fieldString(data, "summary");
    const patch: Partial<AgentV2> = {
      id,
      status,
      finished_at: fieldString(data, "finished_at") || nowISO,
    };
    if (summary) patch.latest_step_summary = summary;
    next = existing
      ? mergeAgent(existing, patch)
      : mergeAgent(emptyAgent(id, event.space_id || "", nowISO), patch);
  } else {
    return agents;
  }
  if (index >= 0) {
    const copy = agents.slice();
    copy[index] = next;
    return copy;
  }
  return [...agents, next];
}

export function previewFromEvent(event: V2Event): PreviewV2 | null {
  if (!event.kind.startsWith("preview.")) return null;
  const data = event.data || {};
  const agentID = fieldString(data, "agent_id") || event.agent_id || "";
  const id = fieldString(data, "id", "preview_id") || (event.seq > 0 ? `preview-${event.seq}` : agentID ? `agent:${agentID}` : "");
  if (!id) return null;
  const expired = event.kind === "preview.expired";
  const nowISO = event.created_at || new Date().toISOString();
  const preview: PreviewV2 = {
    id,
    agent_id: agentID,
    space_id: fieldString(data, "space_id") || event.space_id,
    kind: fieldString(data, "kind") || "preview",
    url: fieldString(data, "url") || (agentID ? `/preview/${encodeURIComponent(agentID)}/` : ""),
    artifact_id: fieldString(data, "artifact_id", "screenshot_artifact_id"),
    status: expired ? "expired" : fieldString(data, "status") || "ready",
    created_at: fieldString(data, "created_at") || nowISO,
    updated_at: fieldString(data, "updated_at") || nowISO,
    expires_at: fieldString(data, "expires_at") || undefined,
  };
  return normalizePreview(preview);
}

export function applyPreviewEvent(previews: PreviewV2[], event: V2Event): PreviewV2[] {
  const incoming = previewFromEvent(event);
  if (!incoming) return previews;
  const keyOf = (preview: PreviewV2) => preview.id || `${preview.agent_id}:${preview.url || ""}`;
  const incomingKey = keyOf(incoming);
  if (event.kind === "preview.expired" || incoming.status.toLowerCase() === "expired") {
    return previews.filter((preview) => {
      if (keyOf(preview) === incomingKey) return false;
      if (incoming.agent_id && preview.agent_id === incoming.agent_id) return false;
      return true;
    });
  }
  const index = previews.findIndex((preview) => keyOf(preview) === incomingKey || (incoming.id && preview.id === incoming.id));
  if (index >= 0) {
    const copy = previews.slice();
    copy[index] = incoming;
    return copy;
  }
  return [...previews, incoming];
}

export function blockedItemFromEvent(event: V2Event): BlockedItemV2 | null {
  if (event.kind !== "blocked.opened") return null;
  const data = event.data || {};
  const id = fieldString(data, "blocked_id", "id") || (event.seq > 0 ? `blocked-${event.seq}` : "");
  if (!id) return null;
  const title = fieldString(data, "title") || "Needs your answer";
  const resume = fieldString(data, "resume", "body");
  const kind = fieldString(data, "kind") || "question";
  const agentID = fieldString(data, "agent_id") || event.agent_id || undefined;
  return {
    id,
    space_id: fieldString(data, "space_id") || event.space_id || "",
    agent_id: agentID,
    kind,
    title,
    body: fieldString(data, "body") || undefined,
    resume: resume || undefined,
    opened_at: fieldString(data, "opened_at") || event.created_at || new Date().toISOString(),
    closed_at: undefined,
    answer_json: undefined,
    options: Array.isArray(data.options) ? data.options.filter((option): option is string => typeof option === "string") : undefined,
    default: fieldString(data, "default") || undefined,
  };
}

export function applyBlockedEvent(blocked: BlockedItemV2[], event: V2Event): BlockedItemV2[] {
  if (event.kind === "blocked.closed") {
    const id = fieldString(event.data, "id", "blocked_id");
    if (!id) return blocked;
    return blocked.filter((item) => item.id !== id);
  }
  if (event.kind !== "blocked.opened") return blocked;
  const incoming = blockedItemFromEvent(event);
  if (!incoming) return blocked;
  const index = blocked.findIndex((item) => item.id === incoming.id);
  if (index >= 0) {
    const copy = blocked.slice();
    copy[index] = incoming;
    return copy;
  }
  return [...blocked, incoming].sort((a, b) => (a.opened_at || "").localeCompare(b.opened_at || "") || a.id.localeCompare(b.id));
}

export function applyProjectEvent(projects: Project[], event: V2Event): Project[] {
  if (!event.kind.startsWith("space.")) return projects;
  const data = event.data || {};
  const id = fieldString(data, "id", "space_id") || event.space_id || "";
  if (!id) return projects;
  const index = projects.findIndex((project) => project.id === id);
  const base = index >= 0 ? projects[index] : null;
  const incoming = (isRecord(data.project) ? data.project : data) as Partial<Project>;
  const fallback: Project = {
    id,
    name: id,
    stage: "idea",
    stage_label: "Idea",
    live_url: "",
    default_branch: "main",
    delivery: "auto",
    manifest: {},
    last_touched_at: new Date().toISOString(),
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
  };
  const next: Project = {
    ...(base || fallback),
    ...(incoming.id ? { id: incoming.id } : {}),
    ...(incoming.name ? { name: incoming.name } : {}),
    ...(incoming.stage ? { stage: incoming.stage } : {}),
    ...(incoming.stage_label ? { stage_label: incoming.stage_label } : {}),
    ...(incoming.live_url !== undefined ? { live_url: incoming.live_url } : {}),
    ...(incoming.default_branch ? { default_branch: incoming.default_branch } : {}),
    ...(incoming.repo_url !== undefined ? { repo_url: incoming.repo_url } : {}),
    ...(incoming.wake_condition !== undefined ? { wake_condition: incoming.wake_condition } : {}),
    ...(incoming.resume ? { resume: incoming.resume } : {}),
    ...(incoming.updated_at ? { updated_at: incoming.updated_at } : {}),
  };
  if (index >= 0) {
    const copy = projects.slice();
    copy[index] = next;
    return copy;
  }
  if (!incoming.name && !incoming.stage && !incoming.updated_at) return projects;
  return [...projects, next];
}

// formatTokenCount renders a token count the way the TUI footer does.
export function formatTokenCount(n?: number): string {
  if (!n || n <= 0) return "";
  if (n < 1000) return `${n} tok`;
  if (n < 1_000_000) return `${(n / 1000).toFixed(1)}k tok`;
  return `${(n / 1_000_000).toFixed(2)}M tok`;
}

// formatCacheHitPct is the share of input tokens served from the cache.
export function formatCacheHitPct(input?: number, cached?: number): string {
  if (!input || input <= 0 || !cached || cached <= 0) return "";
  const pct = Math.min(100, Math.round((cached / input) * 100));
  return `${pct}% cached`;
}

// authoritativeLiveURL prefers the Space record and never falls back once a Space exists.
export function authoritativeLiveURL(space?: Project, fallback?: string): string {
  if (space) return (space.live_url || "").trim();
  return (fallback || "").trim();
}
