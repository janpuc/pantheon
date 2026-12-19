import { ArtifactBundle, ArtifactMeta, ClaimItem, DispatchRef, formatApiError, Project, SpaceStage, ToolTrace } from "./api";
import type { RunCard } from "./runCards";

// canonicalSpaceStage maps a stage to one of the four stages of a Space. The server writes the
// new values. The older values are read as their new equivalent.
export function canonicalSpaceStage(stage?: string): SpaceStage {
  switch ((stage || "").trim().toLowerCase()) {
    case "building":
      return "building";
    case "live":
    case "shipping":
    case "maintaining":
      return "live";
    case "parked":
    case "archived":
      return "parked";
    case "idea":
    case "spark":
    case "shaping":
    default:
      return "idea";
  }
}

// spaceStageLabel prefers the label the server sends and falls back to the stage itself.
export function spaceStageLabel(project: Project): string {
  const label = (project.stage_label || "").trim();
  if (label) return label;
  return canonicalSpaceStage(project.stage);
}

export interface ChatMessage {
  id: string;
  role: "user" | "assistant" | "run";
  text: string;
  run?: RunCard;
  liveURL?: string;
  dispatches?: DispatchRef[];
  thinking?: string;
  think_duration_ms?: number;
  work_role?: string;
  model?: string;
  route_reason?: string;
  quota_warning?: string;
  project_id?: string;
  fork?: boolean;
  input_tokens?: number;
  cached_tokens?: number;
  output_tokens?: number;
  cost_usd?: number;
  ttft_ms?: number;
  duration_ms?: number;
  tokens_per_sec?: number;
  streaming?: boolean;
  started_at?: number;
  tool_traces?: ToolTrace[];
  attachments?: ArtifactMeta[];
  is_error?: boolean;
  error_code?: string;
  error_detail?: string;
  error_retryable?: boolean;
}

export function formatRouteBadge(role?: string, model?: string, reason?: string): string {
  const shortModel = model ? model.split("/").pop() || model : "";
  const head = [role, shortModel].filter(Boolean).join(" / ");
  if (!head) return "";
  return reason ? `${head} (${reason})` : head;
}

export function formatElapsed(ms?: number, startedAt?: string): string {
  let val = ms || 0;
  if (val <= 0 && startedAt) val = Math.max(0, Date.now() - new Date(startedAt).getTime());
  if (val < 1000) return `${Math.round(val)}ms`;
  const secs = Math.floor(val / 1000);
  return secs < 60 ? `${secs}s` : `${Math.floor(secs / 60)}m ${secs % 60}s`;
}

export function formatFileSize(n?: number): string {
  if (!n || n <= 0) return "";
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MiB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KiB`;
  return `${n} B`;
}

export function formatHumanDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return "0ms";
  return ms < 1000 ? `${Math.round(ms)}ms` : `${(ms / 1000).toFixed(1)}s`;
}

export function formatRelativeTime(iso?: string): string {
  if (!iso) return "";
  const mins = Math.floor(Math.max(0, Date.now() - new Date(iso).getTime()) / 60000);
  if (mins < 1) return "just now";
  if (mins < 60) return `${mins}m ago`;
  const hours = Math.floor(mins / 60);
  return hours < 24 ? `${hours}h ago` : `${Math.floor(hours / 24)}d ago`;
}

export function formatResetCountdown(iso?: string): string {
  if (!iso) return "";
  const diffMs = new Date(iso).getTime() - Date.now();
  if (Number.isNaN(diffMs)) return "";
  if (diffMs <= 60_000) return "resets soon";
  const mins = Math.floor(diffMs / 60_000);
  const days = Math.floor(mins / 1440);
  const hours = Math.floor((mins % 1440) / 60);
  const remMins = mins % 60;
  if (days > 0) return `resets in ${days}d ${hours}h`;
  return hours > 0 ? `resets in ${hours}h ${remMins}m` : `resets in ${remMins}m`;
}

export function sanitizeHumanText(raw?: string): string {
  if (!raw) return "";
  return raw
    .replace(/artifact:\/\/[0-9A-Za-z_-]{8,}/g, "verified bundle")
    .replace(/\b01[0-9A-HJKMNP-TV-Z]{24}\b/g, "latest run")
    .replace(/Run latest run/g, "Latest run")
    .replace(/produced artifact verified bundle/g, "produced a verified bundle")
    .replace(/verification sensors/gi, "checks")
    .replace(/\bsensors\b/gi, "checks")
    .replace(/\bsensor\b/gi, "check")
    .trim();
}

export function extractArtifactRefs(text?: string): string[] {
  if (!text) return [];
  const matches = text.match(/(?:artifact:\/\/[A-Za-z0-9_-]{8,}|\/api\/v1\/artifacts\/[A-Za-z0-9_-]{8,}\/download)/g);
  if (!matches) return [];
  const ids = new Set<string>();
  for (const m of matches) {
    if (m.startsWith("artifact://")) ids.add(m);
    else {
      const raw = m.replace(/^\/api\/v1\/artifacts\//, "").replace(/\/download$/, "");
      if (raw) ids.add(`artifact://${raw}`);
    }
  }
  return Array.from(ids);
}

export function extractTraceCode(tr: ToolTrace): string {
  if (!tr.arguments) return "";
  try {
    const raw = typeof tr.arguments === "string" ? JSON.parse(tr.arguments) : tr.arguments;
    if (raw && typeof raw === "object") {
      const obj = raw as { code?: string; query?: string };
      return typeof obj.code === "string" ? obj.code : typeof obj.query === "string" ? obj.query : "";
    }
  } catch { /* ignore malformed args */ }
  return "";
}

export function downloadArtifactBundle(id: string, bundle: ArtifactBundle): void {
  const url = URL.createObjectURL(new Blob([JSON.stringify(bundle, null, 2)], { type: "application/json" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = `${(bundle.project_id || "pantheon").replace(/[^a-z0-9-_]/gi, "_")}_${id.replace("artifact://", "")}.json`;
  a.click();
  URL.revokeObjectURL(url);
}

const RELATED_STOPWORDS = new Set(
  "about after again all also build check checks claim default file files from have into just latest make more need only over passed project ready should some that their there these this using verified when with work".split(" ")
);

export function computeRelatedClaims(list: ClaimItem[]): Map<string, ClaimItem[]> {
  const tokenMap = new Map<string, Set<string>>();
  for (const c of list) {
    const tokens = new Set<string>();
    for (const tok of c.statement.toLowerCase().match(/[a-z0-9][a-z0-9_-]{3,}/g) || []) {
      if (!RELATED_STOPWORDS.has(tok) && !/^\d+$/.test(tok)) tokens.add(tok);
    }
    tokenMap.set(c.id, tokens);
  }
  const result = new Map<string, ClaimItem[]>();
  for (const c of list) {
    const cTokens = tokenMap.get(c.id)!;
    const scored: Array<{ item: ClaimItem; weight: number }> = [];
    for (const other of list) {
      if (other.id === c.id) continue;
      let weight = c.scope && c.scope !== "global" && c.scope === other.scope ? 2 : 0;
      const oTokens = tokenMap.get(other.id)!;
      let shared = 0;
      for (const tok of cTokens) if (oTokens.has(tok)) shared++;
      if (shared >= 2) weight += shared;
      else if (shared === 1 && weight > 0) weight += 1;
      if (weight >= 2) scored.push({ item: other, weight });
    }
    if (scored.length) {
      scored.sort((a, b) => b.weight - a.weight);
      result.set(c.id, scored.slice(0, 4).map((s) => s.item));
    }
  }
  return result;
}

export const MAX_REALISTIC_TOK_PER_SEC = 500;

export function computeOutputTokensPerSec(opts: {
  outputTokens?: number;
  durationMs?: number;
  ttftMs?: number;
  reportedTokPerSec?: number;
}): number | undefined {
  const out = opts.outputTokens;
  const dur = opts.durationMs;
  if (
    typeof out === "number" &&
    Number.isFinite(out) &&
    out > 0 &&
    typeof dur === "number" &&
    Number.isFinite(dur) &&
    dur > 0
  ) {
    const ttft =
      typeof opts.ttftMs === "number" && Number.isFinite(opts.ttftMs) && opts.ttftMs > 0 && opts.ttftMs < dur
        ? opts.ttftMs
        : 0;
    const genSeconds = Math.max(0.1, (dur - ttft) / 1000);
    const rate = out / genSeconds;
    return Number.isFinite(rate) && rate > 0 && rate <= MAX_REALISTIC_TOK_PER_SEC ? rate : undefined;
  }
  const rep = opts.reportedTokPerSec;
  if (typeof rep === "number" && Number.isFinite(rep) && rep > 0 && rep <= MAX_REALISTIC_TOK_PER_SEC) {
    return rep;
  }
  return undefined;
}

const RAW_ULID_RE = /^(?:chg[_-])?[0-9A-HJKMNP-TV-Z]{20,}$/i;

export function sanitizeChangeTitle(raw?: string, spaceId?: string, maxLen = 72): string {
  const fallback = spaceId ? `${spaceId} change` : "Untitled change";
  if (!raw) return fallback;
  const cleaned = raw
    .replace(/[\r\n\t]+/g, " ")
    .replace(/```[a-z0-9_-]*/gi, " ")
    .replace(/`/g, "")
    .replace(/(^|\s)#+\s*/g, "$1")
    .replace(/\*\*|__/g, "")
    .replace(/[\u2014\u2013]/g, "-")
    .replace(/\u00b7/g, "/")
    .replace(/\u2026|\.{3}/g, "")
    .replace(/\s+/g, " ")
    .trim();
  if (!cleaned || RAW_ULID_RE.test(cleaned)) return fallback;
  if (cleaned.length <= maxLen) return cleaned;
  const slice = cleaned.slice(0, maxLen).trimEnd();
  const lastSpace = slice.lastIndexOf(" ");
  const cut = lastSpace >= Math.floor(maxLen * 0.6) ? slice.slice(0, lastSpace) : slice;
  return cut.replace(/[,:;/-]+$/, "").trimEnd() || slice;
}

export async function runWithToast(
  fn: () => Promise<void>,
  errPrefix: string,
  showToast: (msg: string) => void
): Promise<boolean> {
  try {
    await fn();
    return true;
  } catch (err) {
    showToast(`${errPrefix}: ${formatApiError(err).message}`);
    return false;
  }
}
