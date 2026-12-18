export interface AuthInfo {
  mode: "none" | "token" | "oidc";
  authenticated: boolean;
  identity?: { subject: string; email?: string; name?: string; method: string };
  login_url: string;
}

export interface QuotaWindow { label: string; remaining_pct: number; reset_at?: string; model_scope?: string; }
export interface PlanQuota { pool: string; label: string; plan?: string; windows?: QuotaWindow[]; effective_remaining_pct?: number; status: "ok" | "stale" | "parse_error" | "unconfigured"; stale?: boolean; limited_until?: string; error?: string; }
export interface TankUsageLedger { logical_model: string; display_name?: string; requests: number; input_tokens: number; cached_tokens: number; output_tokens: number; cost_usd: number; saved_usd: number; }
export interface Tank { id: string; logical_model: string; display_name?: string; cost_tier: string; tier?: string; remaining_pct: number; reset_at?: string; enabled: boolean; pool?: string; stale?: boolean; windows?: QuotaWindow[]; }
export interface SensorVerdict { name: string; passed: boolean; exit_code: number; duration_ms: number; output?: string; }
export interface CardOption { key: string; label: string; description?: string; style?: string; }
export interface ArtifactMeta { id: string; project_id?: string; run_id?: string; filename: string; mime_type: string; content_type?: string; size_bytes: number; download_url: string; created_at?: string; }
export interface AuditReport { model: string; role: string; route_reason?: string; summary: string; blockers?: string[]; clean: boolean; duration_ms?: number; created_at: string; }

export interface InboxCard {
  summary: string; body?: string; files_created?: string[]; run_id?: string; artifact_id?: string;
  artifacts?: ArtifactMeta[]; diff_summary?: string; role?: string; model?: string; route_reason?: string;
  audit?: AuditReport; pr_url?: string; pr_number?: number; ship_branch?: string; sensors?: SensorVerdict[]; options?: CardOption[];
}

export interface TaskItem { id: string; project_id: string; title: string; brief: string; kind: string; status: string; card?: InboxCard; created_at: string; }
export interface ProjectResume { current_state: string; last_verified_artifact?: string; next_suggested_action: string; }
export interface ProjectRepo { name: string; url: string; default_branch?: string; role?: string; }
export type SpaceStage = "idea" | "building" | "live" | "parked";
export type LegacySpaceStage = "spark" | "shaping" | "shipping" | "maintaining" | "archived";
export interface Project {
  id: string; name: string; stage: SpaceStage | LegacySpaceStage; stage_label?: string;
  default_branch: string; manifest?: { repos?: ProjectRepo[] }; resume?: ProjectResume; wake_condition?: string;
  repo_url?: string; delivery?: "auto" | "review" | string; last_touched_at?: string; created_at?: string; updated_at?: string;
}
export interface VAPIDInfo { enabled: boolean; public_key: string; subject?: string; subscriptions: number; }
export interface RunItem {
  id: string; project_id: string; engine: string; role?: string; model: string; route_reason?: string;
  worker_driver: string; status: string; steps: number; started_at: string;
  verdict?: { success: boolean; summary: string; artifact_id?: string; files_created?: string[]; sensors?: SensorVerdict[] };
}
export interface RunStep {
  id: string; run_id: string; project_id?: string; seq: number; step_name: string; phase: string; status: "running" | "done" | "failed" | "cancelled";
  role?: string; model?: string; route_reason?: string; summary?: string; thinking?: string; files_touched?: string[];
  detail?: string; stdout_tail?: string; stderr_tail?: string; output_tokens?: number; tokens_per_sec?: number; elapsed_ms?: number; started_at: string;
}
export interface RunSteer { id: string; run_id: string; message: string; immediate?: boolean; created_at: string; applied_at?: string; applied_step?: string; }
export interface ModelPolicyView { scope: string; role: "chat" | "code" | "fast" | "deep" | "review"; primary_model: string; fallbacks: string[]; enabled: boolean; is_override: boolean; description: string; }
export interface ScoreboardRow {
  role: string; model: string; runs: number; pass_rate: number; avg_steps: number; avg_tok_per_sec: number;
  avg_ttft_ms: number; compare_wins: number; actual_spend_usd: number; list_value_usd: number; savings_usd: number;
}
export interface ScoreboardResponse { rows: ScoreboardRow[]; totals: { actual_spend_usd: number; list_value_usd: number; savings_usd: number }; }
export interface SubCLIStatus { name: string; installed: boolean; version?: string; authenticated: boolean; login_command: string; }
export interface SubRunnerStatus { enabled: boolean; reachable: boolean; endpoint?: string; clis?: SubCLIStatus[]; error?: string; }
export interface ArtifactBundle { run_id?: string; project_id?: string; branch?: string; summary?: string; diff_patch?: string; files?: Record<string, string>; sensors?: SensorVerdict[]; }
export interface ClaimItem { id: string; scope: string; layer: string; statement: string; status: string; confidence: number; score?: number; created_at: string; }
export interface CompareSide { model: string; text: string; duration_ms: number; tokens: number; cost_usd: number; tool_traces?: ToolTrace[]; error?: string; }
export interface CompareResponse { prompt: string; a: CompareSide; b: CompareSide; }
export interface StatusResponse {
  version: string; namespace?: string; foreground_model: string; display_name?: string; status_line: string; tanks: Tank[];
  quotas?: PlanQuota[]; usage?: TankUsageLedger[]; policies?: ModelPolicyView[];
  active_runs: number; active_run_steps?: Record<string, RunStep>; recent_runs: RunItem[]; subscription_runner?: SubRunnerStatus;
}
export interface ToolTrace { name: string; arguments?: unknown; output: string; duration_ms?: number; is_error?: boolean; }
export interface StreamEventRecord {
  id: string; session_id: string; project_id?: string; kind: string; created_at: string;
  payload: {
    text?: string; thinking?: string; role?: string; model?: string; route_reason?: string; quota_warning?: string;
    engine?: string; input_tokens?: number; cached_tokens?: number; output_tokens?: number; cost_usd?: number;
    ttft_ms?: number; duration_ms?: number; tokens_per_sec?: number; tool_traces?: ToolTrace[]; attachments?: ArtifactMeta[];
    dispatches?: DispatchRef[];
  };
}
// DispatchRef is work the Mouth started in a turn, sent at once as the dispatch event.
export interface DispatchRef { run_id: string; change_id?: string; display_id?: string; space_id?: string; title?: string; model?: string }

export interface AgentV2 {
  id: string;
  space_id: string;
  parent_id?: string;
  name: string;
  purpose: string;
  intent: string;
  status: string;
  wait_reason?: string;
  model: string;
  started_at: string;
  finished_at?: string;
  preview_url?: string;
  screenshot_artifact_id?: string;
  latest_step_summary?: string;
}

export interface BlockedItemV2 {
  id: string;
  space_id: string;
  agent_id?: string;
  kind: string;
  title: string;
  body?: string;
  resume?: string;
  command?: string;
  rule?: string;
  opened_at: string;
  closed_at?: string;
  answer_json?: unknown;
}

export interface PreviewV2 {
  id: string;
  agent_id: string;
  space_id?: string;
  kind: string;
  url?: string;
  artifact_id?: string;
  status: string;
  created_at: string;
  updated_at: string;
  expires_at?: string;
}

export interface WhereWeAreCard {
  space_id: string;
  stage: SpaceStage | LegacySpaceStage | string;
  last_landed?: string;
  active_agents: string[];
  open_blocked: number;
  latest_preview?: string;
  summary: string;
  updated_at?: string;
}

export interface MorningRevealQuota {
  input_tokens: number;
  output_tokens: number;
  tokens: number;
  cost_usd: number;
  pool_used_pct?: Record<string, number>;
}

export interface MorningReveal {
  space_id?: string;
  goal?: string;
  shipped: string[];
  previews: string[];
  rolled_back: string[];
  parked_notes: string[];
  quota_spent: MorningRevealQuota;
  myth_discovery?: string;
  summary: string;
  generated_at?: string;
}

export interface CookInput {
  space_id: string;
  goal: string;
  until_at?: string;
  max_pool_used_pct?: number;
  max_runs?: number;
}

export interface MakeLiveInput {
  slug?: string;
  apps_domain?: string;
  registry?: string;
  port?: number;
  needs_postgres?: boolean;
  health_path?: string;
  dry_run?: boolean;
}

export interface MakeLiveResult {
  space_id: string;
  slug: string;
  url: string;
  image: string;
  deploy_path: string;
  manifests?: Record<string, string>;
  watcher_id?: string;
  commit?: string;
  built: boolean;
  verified: boolean;
  dry_run: boolean;
  stage?: SpaceStage | LegacySpaceStage | string;
}

export interface CheckedRule {
  id: string;
  space_id?: string;
  title: string;
  kind: string;
  spec?: unknown;
  enabled: boolean;
  created_at?: string;
  updated_at?: string;
}

export interface RuleInput {
  space_id?: string;
  title: string;
  kind: string;
  spec: Record<string, unknown>;
}

export interface Watcher {
  id: string;
  space_id: string;
  kind: string;
  config?: unknown;
  every_sec?: number;
  next_at?: string;
  cooldown_sec?: number;
  max_attempts?: number;
  enabled: boolean;
}

export interface WatcherInput {
  space_id: string;
  kind: string;
  config?: Record<string, unknown>;
  every_sec?: number;
  next_at?: string;
  cooldown_sec?: number;
  max_attempts?: number;
  enabled?: boolean;
}

export interface V2Snapshot {
  watermark_seq: number;
  spaces: Project[];
  agents: AgentV2[];
  blocked: BlockedItemV2[];
  previews: PreviewV2[];
  usage: Record<string, PlanQuota>;
  latest_reveal?: MorningReveal;
}

export interface Sketch {
  id: string;
  agent_id: string;
  name: string;
  space_id?: string;
  prompt?: string;
  model?: string;
  kind?: string;
  status: string;
  summary?: string;
  files?: Record<string, string>;
  preview_id?: string;
  preview_url?: string;
  screenshot_artifact_id?: string;
  promoted_space_id?: string;
  promoted_commit?: string;
  promoted_change_id?: string;
  promoted_space?: Project;
  created_at?: string;
  updated_at?: string;
}

export interface SketchInput {
  prompt: string;
  model?: string;
  kind?: "static" | "dynamic";
}

export interface PromoteSketchInput {
  space_id?: string;
  name?: string;
  stage?: SpaceStage;
}

export interface ArenaVariant {
  agent_id: string;
  label?: string;
  name?: string;
  model?: string;
  family?: string;
  status?: string;
  summary?: string;
  preview_id?: string;
  preview_url?: string;
  screenshot_artifact_id?: string;
  forge_change_id?: string;
  commit?: string;
}

export interface Arena {
  id: string;
  space_id?: string;
  prompt?: string;
  status?: string;
  variants: ArenaVariant[];
  winner_agent_id?: string;
  winner_model?: string;
  remix_agent_id?: string;
  remix_preview_url?: string;
  remixes?: ArenaVariant[];
  created_at?: string;
  updated_at?: string;
}

export interface ArenaInput {
  space_id: string;
  prompt: string;
  models?: string[];
  count?: number;
}

export interface ArenaPickInput {
  winner_agent_id?: string;
  remix_prompt?: string;
  source_agent_ids?: string[];
}

export interface GuardOverrideInput {
  space_id?: string;
  agent_id: string;
  blocked_id?: string;
  command: string;
  rule?: string;
  reason: string;
}

export interface GuardOverrideResult {
  granted: boolean;
  command_hash?: string;
  agent_id?: string;
  space_id?: string;
  blocked_id?: string;
  reason?: string;
}

export interface OrderedEventV2 {
  seq?: number;
  id?: string;
  kind: string;
  space_id?: string;
  agent_id?: string;
  data?: unknown;
  created_at?: string;
}

export interface V2Event {
  seq: number;
  id?: string;
  kind: string;
  space_id?: string;
  agent_id?: string;
  data: Record<string, unknown>;
  created_at?: string;
}

export interface AgentDetailV2 {
  agent: AgentV2;
  events: OrderedEventV2[];
  steps: RunStep[];
  previews: PreviewV2[];
  result?: RunItem | null;
}
export interface ProjectDetail {
  project: Project; tasks: TaskItem[];
  claims: Array<{ id: string; layer: string; statement: string; confidence: number }>;
  runs: RunItem[];
  compiled_context?: { version: number; packet_markdown: string; token_count: number; compiled_at: string };
  policies?: ModelPolicyView[];
}

export type ForgeChangeStatus = "forging" | "frozen" | "gate" | "ready" | "landed" | "abandoned" | "conflict" | "failed" | "declined";

export interface ForgeGateOption {
  key: string;
  label: string;
  model?: string;
  tier?: string;
  description?: string;
}

export interface ForgeGateCause {
  model: string;
  attempts: number;
  reason: string;
}

export interface ForgeGate {
  question: string;
  causes?: ForgeGateCause[];
  options?: ForgeGateOption[];
  at_stake?: string;
  task_id?: string;
}

export interface ForgeChange {
  id: string;
  space_id: string;
  change_id: string;
  number: number;
  display_id: string;
  commit_id?: string;
  parent_ids?: string[];
  run_id?: string;
  title: string;
  summary?: string;
  brief?: string;
  status: ForgeChangeStatus;
  has_conflict: boolean;
  behavior_changed: boolean;
  diff_ast?: string;
  diff_text?: string;
  additions: number;
  deletions: number;
  preview_url?: string;
  screenshot_artifact_id?: string;
  pre_land_op_id?: string;
  post_land_op_id?: string;
  files?: Record<string, string>;
  gate?: ForgeGate;
  created_at: string;
  updated_at: string;
  file_count?: number;
  model?: string;
  tier?: string;
  route_reason?: string;
  step_done?: number;
  step_total?: number;
  current_step?: string;
  elapsed_ms?: number;
}

export interface SpaceSymbol {
  id: string;
  space_id: string;
  file_path: string;
  symbol_name: string;
  kind: string;
  signature?: string;
  line: number;
  callers?: string[];
  updated_at: string;
}

export interface LandForgeChangeResult {
  change: ForgeChange;
  symbols_indexed: number;
  mirrored: boolean;
  mirror_error?: string;
}

export type ForgeXRaySource = "tetragon" | "kernel" | "worker" | string;
export type ForgeXRayKind = "exec" | "file" | "net" | "blocked";

export interface ForgeXRayEvent {
  id: string;
  change_id: string;
  run_id?: string;
  source: ForgeXRaySource;
  kind: ForgeXRayKind;
  binary?: string;
  target?: string;
  detail?: string;
  created_at: string;
}

export interface ForgeCheckpoint {
  id: string;
  change_id: string;
  run_id?: string;
  step_num: number;
  kind: "criu" | "workspace" | string;
  blake3_hash?: string;
  jj_op_id?: string;
  commit_id?: string;
  state_json?: string;
  size_bytes: number;
  created_at: string;
}

export interface ForgeCheckpointResult {
  change: ForgeChange;
  checkpoint: ForgeCheckpoint;
}

export interface ForkForgeChangeRequest {
  step_num?: number;
  model?: string;
  title?: string;
  prompt_note?: string;
}

export interface TraceSpan {
  id: string;
  trace_id: string;
  span_id: string;
  parent_span_id?: string;
  run_id?: string;
  space_id?: string;
  op: string;
  service: string;
  status: string;
  started_at: string;
  duration_ms: number;
  attrs?: Record<string, unknown>;
}

export interface PasskeyCredential {
  id: string;
  user_id: string;
  credential_id: string;
  sign_count: number;
  name: string;
  prf_supported: boolean;
  created_at: string;
  last_used_at?: string;
}

export interface SyncSnapshot {
  version: string;
  etag?: string;
  spaces: Project[];
  forge_changes: ForgeChange[];
  events: StreamEventRecord[];
  status: StatusResponse | null;
}

const TOKEN_KEY = "pantheon_bearer_token";
const GET_RETRY_DELAYS_MS = [350, 1000];

export class ApiError extends Error {
  code: string;
  detail?: string;
  retryable: boolean;
  status: number;
  constructor(message: string, opts?: { code?: string; detail?: string; retryable?: boolean; status?: number }) {
    super(message);
    this.name = "ApiError";
    this.code = opts?.code || "request_failed";
    this.detail = opts?.detail;
    this.retryable = Boolean(opts?.retryable);
    this.status = opts?.status || 0;
  }
}

const unauthorizedListeners = new Set<() => void>();
const connectivityListeners = new Set<(reconnecting: boolean) => void>();
let connectivityReconnecting = false;

export const onUnauthorized = (fn: () => void) => { unauthorizedListeners.add(fn); return () => { unauthorizedListeners.delete(fn); }; };
export const onConnectivityChange = (fn: (reconnecting: boolean) => void) => {
  connectivityListeners.add(fn);
  fn(connectivityReconnecting);
  return () => { connectivityListeners.delete(fn); };
};
const emitUnauthorized = () => unauthorizedListeners.forEach((fn) => { try { fn(); } catch { /* ignore */ } });
export function setConnectivityReconnecting(reconnecting: boolean): void {
  if (connectivityReconnecting === reconnecting) return;
  connectivityReconnecting = reconnecting;
  connectivityListeners.forEach((fn) => { try { fn(reconnecting); } catch { /* ignore */ } });
}

const STATUS_MESSAGES: Record<number, { message: string; code: string; retryable: boolean }> = {
  401: { message: "Authentication required", code: "auth_expired", retryable: false },
  403: { message: "Permission denied", code: "forbidden", retryable: false },
  404: { message: "Requested resource not found", code: "not_found", retryable: false },
  409: { message: "Request conflicted with current state", code: "conflict", retryable: false },
  429: { message: "Rate limit reached. Try again shortly", code: "rate_limited", retryable: true },
  502: { message: "Pantheon server is temporarily unavailable", code: "server_unavailable", retryable: true },
  503: { message: "Pantheon server is temporarily unavailable", code: "server_unavailable", retryable: true },
  504: { message: "Pantheon server is temporarily unavailable", code: "server_unavailable", retryable: true },
};

export function parseApiErrorResponse(status: number, rawText: string): ApiError {
  const trimmed = (rawText || "").trim();
  const fallback = STATUS_MESSAGES[status] || (status >= 500
    ? { message: "Server encountered an internal error", code: "internal_error", retryable: true }
    : { message: `Request failed (HTTP ${status})`, code: "request_failed", retryable: false });
  if (trimmed.startsWith("{")) {
    try {
      const p = JSON.parse(trimmed) as { error?: string; code?: string; detail?: string; retryable?: boolean };
      if (p && typeof p.error === "string" && p.error.trim()) {
        return new ApiError(p.error.trim(), { code: p.code || fallback.code, detail: p.detail, retryable: typeof p.retryable === "boolean" ? p.retryable : fallback.retryable, status });
      }
    } catch { /* fall through */ }
  }
  const message = !trimmed || /^<!doctype html|^<html/i.test(trimmed) || trimmed.length > 220 ? fallback.message : trimmed;
  return new ApiError(message, { code: fallback.code, detail: trimmed && trimmed !== message ? trimmed : undefined, retryable: fallback.retryable, status });
}

export function formatApiError(err: unknown, fallback = "Request failed"): { message: string; detail?: string; retryable: boolean; code?: string; status?: number } {
  if (err instanceof ApiError) return { message: err.message || fallback, detail: err.detail, retryable: err.retryable, code: err.code, status: err.status };
  if (err instanceof Error) {
    const msg = err.message || fallback;
    if (/failed to fetch|networkerror|load failed/i.test(msg)) return { message: "Cannot reach Pantheon server. Retrying connection", detail: msg, retryable: true, code: "network_error" };
    return { message: msg, retryable: false };
  }
  return { message: fallback, retryable: false };
}

export function sleepAbortable(ms: number, signal?: AbortSignal | null): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) { reject(new DOMException("Aborted", "AbortError")); return; }
    const onAbort = () => { window.clearTimeout(timer); reject(new DOMException("Aborted", "AbortError")); };
    const timer = window.setTimeout(() => { signal?.removeEventListener("abort", onAbort); resolve(); }, ms);
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

export const isTransientStatus = (status: number) => status === 502 || status === 503 || status === 504;
export const getSavedToken = () => localStorage.getItem(TOKEN_KEY) || "";
export const setSavedToken = (tok: string) => { if (tok) localStorage.setItem(TOKEN_KEY, tok); else localStorage.removeItem(TOKEN_KEY); };

export function authHeaders(extra?: HeadersInit): Headers {
  const headers = new Headers(extra || {});
  const token = getSavedToken();
  if (token) headers.set("Authorization", `Bearer ${token}`);
  const zone = clientTimeZone();
  if (zone) headers.set("X-Client-Timezone", zone);
  return headers;
}

// clientTimeZone is the browser time zone. The server renders every instant in it.
export function clientTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "";
  } catch {
    return "";
  }
}

export interface ApiFetchOptions extends RequestInit { json?: unknown; }

export async function apiFetch<T = unknown>(path: string, init?: ApiFetchOptions): Promise<T> {
  const { json, ...reqInit } = init || {};
  const body = json !== undefined ? JSON.stringify(json) : reqInit.body;
  const headers = authHeaders(reqInit.headers);
  if (body && !(body instanceof FormData) && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
  const method = (reqInit.method || "GET").toUpperCase();
  const maxAttempts = method === "GET" || method === "HEAD" ? GET_RETRY_DELAYS_MS.length + 1 : 1;

  for (let attempt = 0; attempt < maxAttempts; attempt++) {
    let resp: Response;
    try {
      resp = await fetch(path, { ...reqInit, method, body, headers, credentials: "same-origin" });
    } catch (err) {
      if (reqInit.signal?.aborted) throw err;
      setConnectivityReconnecting(true);
      if (attempt < maxAttempts - 1) { await sleepAbortable(GET_RETRY_DELAYS_MS[attempt], reqInit.signal); continue; }
      throw new ApiError("Cannot reach Pantheon server. Check your connection", { code: "network_error", detail: err instanceof Error ? err.message : String(err), retryable: true });
    }
    if (isTransientStatus(resp.status)) {
      setConnectivityReconnecting(true);
      if (attempt < maxAttempts - 1) { await sleepAbortable(GET_RETRY_DELAYS_MS[attempt], reqInit.signal); continue; }
      throw parseApiErrorResponse(resp.status, await resp.text());
    }
    setConnectivityReconnecting(false);
    if (!resp.ok) {
      const text = await resp.text();
      if (resp.status === 401 && !path.startsWith("/api/v1/auth/me")) emitUnauthorized();
      throw parseApiErrorResponse(resp.status, text);
    }
    return resp.status === 204 ? (undefined as T) : (resp.json() as Promise<T>);
  }
  throw new ApiError("Pantheon server is temporarily unavailable", { code: "server_unavailable", retryable: true, status: 503 });
}

export type RealtimePulseKind = "stream_event" | "run_updated" | "run_step" | "inbox_updated" | "project_updated" | "forge_updated";

export interface RealtimePulse {
  kind: RealtimePulseKind;
  project_id?: string;
  id?: string;
  ts: number;
}

export type PulseEvent = RealtimePulse;

export async function readSSEStream(body: ReadableStream<Uint8Array>, onEvent: (event: string, payload: Record<string, unknown>) => void): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  let curEvent = "";
  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });
    const lines = buf.split("\n");
    buf = lines.pop() || "";
    for (const rawLine of lines) {
      const line = rawLine.trimEnd();
      if (line.startsWith("event:")) { curEvent = line.slice(6).trim(); continue; }
      if (!line.startsWith("data:")) continue;
      const payloadStr = line.slice(5).trim();
      if (!payloadStr) continue;
      try { onEvent(curEvent, JSON.parse(payloadStr) as Record<string, unknown>); } catch { /* ignore */ }
    }
  }
}

export function subscribeRealtime(
  onPulse: (pulse: RealtimePulse) => void,
  onConnectedChange?: (connected: boolean) => void
): () => void {
  const controller = new AbortController();
  const { signal } = controller;
  let connected = false;
  const setConn = (next: boolean) => {
    if (connected === next) return;
    connected = next;
    onConnectedChange?.(next);
  };

  void (async () => {
    let backoffMs = 1000;
    const maxBackoffMs = 20000;
    while (!signal.aborted) {
      try {
        const resp = await fetch("/api/v1/realtime", {
          headers: authHeaders({ Accept: "text/event-stream" }),
          signal,
          credentials: "same-origin",
        });
        if (resp.status === 401) {
          setConn(false);
          emitUnauthorized();
          return;
        }
        if (!resp.ok || !resp.body) {
          throw new Error(`realtime stream HTTP ${resp.status}`);
        }
        backoffMs = 1000;
        setConn(true);
        await readSSEStream(resp.body, (event, payload) => {
          if (event && event !== "pulse") return;
          if (typeof payload.kind !== "string") return;
          onPulse({
            kind: payload.kind as RealtimePulseKind,
            project_id: typeof payload.project_id === "string" ? payload.project_id : undefined,
            id: typeof payload.id === "string" ? payload.id : undefined,
            ts: typeof payload.ts === "number" ? payload.ts : Date.now(),
          });
        });
      } catch {
        // Reconnect with backoff below unless aborted.
      }
      setConn(false);
      if (signal.aborted) return;
      try {
        await sleepAbortable(backoffMs, signal);
      } catch {
        return;
      }
      backoffMs = Math.min(backoffMs * 2, maxBackoffMs);
    }
  })();

  return () => {
    controller.abort();
    setConn(false);
  };
}

export async function uploadArtifact(file: File, projectId?: string): Promise<ArtifactMeta> {
  const form = new FormData();
  form.append("file", file, file.name);
  if (projectId) form.append("project_id", projectId);
  return apiFetch<ArtifactMeta>("/api/v1/artifacts", { method: "POST", body: form });
}

export function artifactDownloadUrl(idOrUrl: string, inline = false): string {
  const token = getSavedToken();
  const path = idOrUrl.startsWith("/api/v1/artifacts/") ? idOrUrl : `/api/v1/artifacts/${encodeURIComponent(idOrUrl.replace(/^artifact:\/\//, ""))}/download`;
  const params = new URLSearchParams();
  if (inline) params.set("inline", "1");
  if (token) params.set("token", token);
  const q = params.toString();
  return q ? `${path}?${q}` : path;
}

export async function listForgeChanges(opts?: { space_id?: string; status?: ForgeChangeStatus | "" }): Promise<ForgeChange[]> {
  const params = new URLSearchParams();
  if (opts?.space_id) params.set("space_id", opts.space_id);
  if (opts?.status) params.set("status", opts.status);
  const q = params.toString();
  const res = await apiFetch<{ changes?: ForgeChange[] }>(`/api/v1/forge/changes${q ? `?${q}` : ""}`);
  return res.changes || [];
}

export async function getForgeChange(id: string): Promise<ForgeChange> {
  return apiFetch<ForgeChange>(`/api/v1/forge/changes/${encodeURIComponent(id)}`);
}

// decideForgeChange answers the decision of a change that needs you.
export async function decideForgeChange(id: string, choice: "approve" | "retry" | "decline"): Promise<ForgeChange> {
  const res = await apiFetch<{ change?: ForgeChange }>(`/api/v1/forge/changes/${encodeURIComponent(id)}/decide`, {
    method: "POST",
    json: { choice },
  });
  return (res.change || {}) as ForgeChange;
}

export async function retryForgeChange(id: string, model?: string): Promise<ForgeChange> {
  const res = await apiFetch<{ change?: ForgeChange }>(`/api/v1/forge/changes/${encodeURIComponent(id)}/retry`, {
    method: "POST",
    json: model && model.trim() ? { model: model.trim() } : {},
  });
  return (res.change || {}) as ForgeChange;
}

export async function landForgeChange(id: string): Promise<LandForgeChangeResult> {
  return apiFetch<LandForgeChangeResult>(`/api/v1/forge/changes/${encodeURIComponent(id)}/land`, { method: "POST" });
}

export async function undoForgeChange(id: string): Promise<ForgeChange> {
  const res = await apiFetch<{ change: ForgeChange }>(`/api/v1/forge/changes/${encodeURIComponent(id)}/undo`, { method: "POST" });
  return res.change;
}

export async function abandonForgeChange(id: string): Promise<ForgeChange> {
  const res = await apiFetch<{ change: ForgeChange }>(`/api/v1/forge/changes/${encodeURIComponent(id)}/abandon`, { method: "POST" });
  return res.change;
}

export async function resolveForgeChange(id: string, notes?: string): Promise<ForgeChange> {
  const init: ApiFetchOptions = notes && notes.trim() ? { method: "POST", json: { notes: notes.trim() } } : { method: "POST" };
  const res = await apiFetch<{ change: ForgeChange }>(`/api/v1/forge/changes/${encodeURIComponent(id)}/resolve`, init);
  return res.change;
}

export async function searchSpaceSymbols(spaceId: string, q?: string): Promise<SpaceSymbol[]> {
  const params = new URLSearchParams();
  if (q && q.trim()) params.set("q", q.trim());
  const qs = params.toString();
  const res = await apiFetch<{ symbols?: SpaceSymbol[] }>(`/api/v1/spaces/${encodeURIComponent(spaceId)}/symbols${qs ? `?${qs}` : ""}`);
  return res.symbols || [];
}

export async function listForgeXRay(changeId: string): Promise<ForgeXRayEvent[]> {
  const id = changeId.trim();
  if (!id) return [];
  const res = await apiFetch<{ events?: ForgeXRayEvent[] }>(`/api/v1/forge/changes/${encodeURIComponent(id)}/xray`);
  return res.events || [];
}

export async function freezeForgeChange(id: string): Promise<ForgeCheckpointResult> {
  return apiFetch<ForgeCheckpointResult>(`/api/v1/forge/changes/${encodeURIComponent(id)}/freeze`, { method: "POST" });
}

export async function resumeForgeChange(id: string): Promise<ForgeCheckpointResult> {
  return apiFetch<ForgeCheckpointResult>(`/api/v1/forge/changes/${encodeURIComponent(id)}/resume`, { method: "POST" });
}

export async function listForgeCheckpoints(id: string): Promise<ForgeCheckpoint[]> {
  const trimmed = id.trim();
  if (!trimmed) return [];
  const res = await apiFetch<{ checkpoints?: ForgeCheckpoint[] }>(`/api/v1/forge/changes/${encodeURIComponent(trimmed)}/checkpoints`);
  return res.checkpoints || [];
}

export async function forkForgeChange(id: string, req: ForkForgeChangeRequest): Promise<ForgeChange> {
  const res = await apiFetch<{ change: ForgeChange }>(`/api/v1/forge/changes/${encodeURIComponent(id)}/fork`, {
    method: "POST",
    json: req,
  });
  return res.change;
}

export async function listPasskeys(): Promise<PasskeyCredential[]> {
  const res = await apiFetch<{ credentials?: PasskeyCredential[] }>("/api/v1/auth/passkey/credentials");
  return res.credentials || [];
}

export async function deletePasskey(id: string): Promise<{ deleted: boolean }> {
  return apiFetch<{ deleted: boolean }>(`/api/v1/auth/passkey/credentials/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export async function steerRun(
  runId: string,
  message: string,
  immediate?: boolean
): Promise<{ steer?: RunSteer; immediate?: boolean }> {
  return apiFetch<{ steer?: RunSteer; immediate?: boolean }>(
    `/api/v1/runs/${encodeURIComponent(runId)}/steer`,
    {
      method: "POST",
      json: { message, immediate: Boolean(immediate) },
    }
  );
}

export async function getRunSteps(runId: string): Promise<{ steps: RunStep[]; steers: RunSteer[] }> {
  const id = runId.trim();
  if (!id) return { steps: [], steers: [] };
  const res = await apiFetch<{ steps?: RunStep[]; steers?: RunSteer[] }>(
    `/api/v1/runs/${encodeURIComponent(id)}/steps`
  );
  return { steps: res.steps || [], steers: res.steers || [] };
}

export async function getRunTrace(runId: string): Promise<{ trace_id?: string; spans: TraceSpan[] }> {
  const id = runId.trim();
  if (!id) return { spans: [] };
  const res = await apiFetch<{ trace_id?: string; spans?: TraceSpan[] }>(
    `/api/v1/runs/${encodeURIComponent(id)}/trace`
  );
  return { trace_id: res.trace_id, spans: res.spans || [] };
}

export async function getTrace(traceId: string): Promise<{ trace_id?: string; spans: TraceSpan[] }> {
  const id = traceId.trim();
  if (!id) return { spans: [] };
  const res = await apiFetch<{ trace_id?: string; spans?: TraceSpan[] }>(
    `/api/v1/traces/${encodeURIComponent(id)}`
  );
  return { trace_id: res.trace_id, spans: res.spans || [] };
}

// V2 snapshot, commit-ordered events, Agent diving, and Blocked answer helpers.
export function fetchSnapshotV2(): Promise<V2Snapshot> {
  return apiFetch<V2Snapshot>("/api/v1/snapshot");
}

// Flow helpers for resume, Overnight Cook, Morning Reveal, Spark-to-Live, rules, and watchers.
export function resumeSpace(spaceId: string): Promise<WhereWeAreCard> {
  return apiFetch<WhereWeAreCard>(`/api/v1/spaces/${encodeURIComponent(spaceId.trim())}/resume`);
}

export function startCook(input: CookInput): Promise<MorningReveal> {
  return apiFetch<MorningReveal>("/api/v1/cook", { method: "POST", json: input });
}

export function getLatestReveal(spaceId?: string): Promise<MorningReveal> {
  const params = new URLSearchParams();
  if (spaceId && spaceId.trim()) params.set("space_id", spaceId.trim());
  const query = params.toString();
  return apiFetch<MorningReveal>(`/api/v1/reveal/latest${query ? `?${query}` : ""}`);
}

export function makeSpaceLive(spaceId: string, input: MakeLiveInput = {}): Promise<MakeLiveResult> {
  return apiFetch<MakeLiveResult>(`/api/v1/spaces/${encodeURIComponent(spaceId.trim())}/make-live`, { method: "POST", json: input });
}

export async function listRules(spaceId?: string): Promise<CheckedRule[]> {
  const params = new URLSearchParams();
  if (spaceId && spaceId.trim()) params.set("space_id", spaceId.trim());
  const query = params.toString();
  const res = await apiFetch<{ rules?: CheckedRule[] }>(`/api/v1/rules${query ? `?${query}` : ""}`);
  return res.rules || [];
}

export async function createRule(input: RuleInput): Promise<CheckedRule> {
  const res = await apiFetch<{ rule: CheckedRule }>("/api/v1/rules", { method: "POST", json: input });
  return res.rule;
}

export async function setRuleEnabled(id: string, enabled: boolean): Promise<CheckedRule> {
  const res = await apiFetch<{ rule: CheckedRule }>(`/api/v1/rules/${encodeURIComponent(id.trim())}`, { method: "PATCH", json: { enabled } });
  return res.rule;
}

export async function listWatchers(spaceId?: string): Promise<Watcher[]> {
  const params = new URLSearchParams();
  if (spaceId && spaceId.trim()) params.set("space_id", spaceId.trim());
  const query = params.toString();
  const res = await apiFetch<{ watchers?: Watcher[] }>(`/api/v1/watchers${query ? `?${query}` : ""}`);
  return res.watchers || [];
}

export async function createWatcher(input: WatcherInput): Promise<Watcher> {
  const res = await apiFetch<{ watcher: Watcher }>("/api/v1/watchers", { method: "POST", json: input });
  return res.watcher;
}

export async function listAgentsV2(spaceID?: string, limit?: number): Promise<AgentV2[]> {
  const params = new URLSearchParams();
  if (spaceID && spaceID.trim()) params.set("space_id", spaceID.trim());
  if (limit && limit > 0) params.set("limit", String(limit));
  const query = params.toString();
  const res = await apiFetch<{ agents?: AgentV2[] }>(`/api/v1/agents${query ? `?${query}` : ""}`);
  return res.agents || [];
}

export function getAgentV2(idOrName: string, spaceID?: string): Promise<AgentDetailV2> {
  const ref = idOrName.trim();
  const params = new URLSearchParams();
  if (spaceID && spaceID.trim()) params.set("space_id", spaceID.trim());
  const query = params.toString();
  return apiFetch<AgentDetailV2>(`/api/v1/agents/${encodeURIComponent(ref)}${query ? `?${query}` : ""}`);
}

export function steerAgentV2(
  id: string,
  message: string,
  immediate?: boolean
): Promise<{ agent_id: string; steer?: RunSteer; immediate?: boolean }> {
  return apiFetch<{ agent_id: string; steer?: RunSteer; immediate?: boolean }>(
    `/api/v1/agents/${encodeURIComponent(id.trim())}/steer`,
    { method: "POST", json: { message, immediate: Boolean(immediate) } }
  );
}

export function stopAgentV2(
  id: string,
  reason?: string
): Promise<{ agent_id: string; run?: RunItem | null; cancelled: boolean }> {
  const body = reason && reason.trim() ? { reason: reason.trim() } : {};
  return apiFetch<{ agent_id: string; run?: RunItem | null; cancelled: boolean }>(
    `/api/v1/agents/${encodeURIComponent(id.trim())}/stop`,
    { method: "POST", json: body }
  );
}

export function answerBlockedV2(id: string, answer: unknown): Promise<BlockedItemV2> {
  return apiFetch<BlockedItemV2>(`/api/v1/blocked/${encodeURIComponent(id.trim())}/answer`, {
    method: "POST",
    json: { answer },
  });
}

// Play surfaces: throwaway Sketches, N-way Creative Arenas, and single-use guard overrides.
export function createSketch(input: SketchInput): Promise<Sketch> {
  return apiFetch<Sketch>("/api/v1/sketches", { method: "POST", json: input });
}

export async function listSketches(): Promise<Sketch[]> {
  const res = await apiFetch<{ sketches?: Sketch[] }>("/api/v1/sketches");
  return res.sketches || [];
}

export function iterateSketch(id: string, message: string): Promise<Sketch> {
  return apiFetch<Sketch>(`/api/v1/sketches/${encodeURIComponent(id.trim())}/iterate`, {
    method: "POST",
    json: { message },
  });
}

export function promoteSketch(id: string, input: PromoteSketchInput = {}): Promise<Sketch> {
  return apiFetch<Sketch>(`/api/v1/sketches/${encodeURIComponent(id.trim())}/promote`, {
    method: "POST",
    json: input,
  });
}

export function discardSketch(id: string): Promise<Sketch> {
  return apiFetch<Sketch>(`/api/v1/sketches/${encodeURIComponent(id.trim())}`, { method: "DELETE" });
}

export function startArena(input: ArenaInput): Promise<Arena> {
  return apiFetch<Arena>("/api/v1/arenas", { method: "POST", json: input });
}

export function getArena(id: string): Promise<Arena> {
  return apiFetch<Arena>(`/api/v1/arenas/${encodeURIComponent(id.trim())}`);
}

export function pickArena(id: string, input: ArenaPickInput): Promise<Arena> {
  return apiFetch<Arena>(`/api/v1/arenas/${encodeURIComponent(id.trim())}/pick`, { method: "POST", json: input });
}

export function remixArena(id: string, remixPrompt: string, sourceAgentIDs?: string[]): Promise<Arena> {
  return pickArena(id, { remix_prompt: remixPrompt, source_agent_ids: sourceAgentIDs });
}

export function guardOverride(input: GuardOverrideInput): Promise<GuardOverrideResult> {
  return apiFetch<GuardOverrideResult>("/api/v1/guard/override", { method: "POST", json: input });
}

export interface V2EventHandlers {
  onEvent: (event: V2Event) => void;
  onConnectedChange?: (connected: boolean) => void;
  onError?: (err: unknown) => void;
}

interface OrderedSSEMessage {
  id: string;
  event: string;
  data: string;
}

async function readOrderedSSEStream(
  body: ReadableStream<Uint8Array>,
  onMessage: (message: OrderedSSEMessage) => void
): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let id = "";
  let event = "";
  let dataLines: string[] = [];
  const dispatch = () => {
    if (id === "" && event === "" && dataLines.length === 0) return;
    onMessage({ id, event, data: dataLines.join("\n") });
    id = "";
    event = "";
    dataLines = [];
  };
  const handleLine = (raw: string) => {
    const line = raw.endsWith("\r") ? raw.slice(0, -1) : raw;
    if (line === "") {
      dispatch();
      return;
    }
    if (line.startsWith(":")) return;
    if (line.startsWith("id:")) {
      id = line.slice(3).trim();
      return;
    }
    if (line.startsWith("event:")) {
      event = line.slice(6).trim();
      return;
    }
    if (line.startsWith("data:")) {
      dataLines.push(line.slice(5).replace(/^ /, ""));
    }
  };
  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    let newline = buffer.indexOf("\n");
    while (newline >= 0) {
      handleLine(buffer.slice(0, newline));
      buffer = buffer.slice(newline + 1);
      newline = buffer.indexOf("\n");
    }
  }
  buffer += decoder.decode();
  if (buffer) handleLine(buffer);
  dispatch();
}

// subscribeEventsV2 replays commit-ordered events after afterSeq and keeps the cursor on reconnect.
export function subscribeEventsV2(afterSeq: number, handlers: V2EventHandlers): () => void {
  const controller = new AbortController();
  const { signal } = controller;
  let lastSeq = Number.isFinite(afterSeq) && afterSeq > 0 ? Math.floor(afterSeq) : 0;
  let connected = false;
  const setConnected = (next: boolean) => {
    if (connected === next) return;
    connected = next;
    handlers.onConnectedChange?.(next);
  };

  void (async () => {
    let delayMs = 500;
    const maxDelayMs = 10000;
    while (!signal.aborted) {
      try {
        const headers = authHeaders({ Accept: "text/event-stream" });
        if (lastSeq > 0) headers.set("Last-Event-ID", String(lastSeq));
        const resp = await fetch(`/api/v1/events?after=${lastSeq}`, {
          method: "GET",
          headers,
          signal,
          credentials: "same-origin",
        });
        if (resp.status === 401) {
          setConnected(false);
          emitUnauthorized();
          return;
        }
        if (!resp.ok || !resp.body) {
          throw new ApiError(`Event stream failed (HTTP ${resp.status})`, {
            status: resp.status,
            retryable: isTransientStatus(resp.status),
          });
        }
        delayMs = 500;
        setConnected(true);
        await readOrderedSSEStream(resp.body, ({ id, event, data }) => {
          const parsedSeq = Number.parseInt(id, 10);
          const seq = Number.isFinite(parsedSeq) ? parsedSeq : 0;
          if (seq > 0) {
            if (seq <= lastSeq) return;
            lastSeq = seq;
          }
          let payload: Record<string, unknown> = {};
          if (data.trim()) {
            try {
              const parsed = JSON.parse(data) as unknown;
              payload = parsed && typeof parsed === "object" && !Array.isArray(parsed)
                ? parsed as Record<string, unknown>
                : { value: parsed };
            } catch {
              payload = { raw: data };
            }
          }
          const kind = event || (typeof payload.kind === "string" ? payload.kind : "");
          if (!kind) return;
          handlers.onEvent({
            seq,
            id,
            kind,
            space_id: typeof payload.space_id === "string" ? payload.space_id : undefined,
            agent_id: typeof payload.agent_id === "string" ? payload.agent_id : typeof payload.run_id === "string" ? payload.run_id : undefined,
            data: payload,
            created_at: typeof payload.created_at === "string" ? payload.created_at : undefined,
          });
        });
      } catch (err) {
        if (signal.aborted) {
          setConnected(false);
          return;
        }
        handlers.onError?.(err);
      }
      setConnected(false);
      if (signal.aborted) return;
      try {
        await sleepAbortable(delayMs, signal);
      } catch {
        return;
      }
      delayMs = Math.min(delayMs * 2, maxDelayMs);
    }
  })();

  return () => {
    controller.abort();
    setConnected(false);
  };
}

// authenticatedPreviewUrl returns a same-origin Preview URL carrying the saved token when needed.
export function authenticatedPreviewUrl(rawURL?: string, agentID?: string): string {
  let raw = (rawURL || "").trim();
  if (!raw && agentID) raw = `/preview/${encodeURIComponent(agentID)}/`;
  if (!raw) return "";
  if (/^https?:\/\//i.test(raw)) return raw;
  if (!raw.startsWith("/")) raw = `/${raw}`;
  const hashAt = raw.indexOf("#");
  let base = hashAt >= 0 ? raw.slice(0, hashAt) : raw;
  const hash = hashAt >= 0 ? raw.slice(hashAt) : "";
  if (base.startsWith("/preview/") && !base.endsWith("/") && !base.includes("?")) base += "/";
  const token = getSavedToken();
  if (!token) return base + hash;
  const sep = base.includes("?") ? "&" : "?";
  return `${base}${sep}token=${encodeURIComponent(token)}${hash}`;
}

export function previewDisplayUrl(rawURL?: string): string {
  const raw = (rawURL || "").trim();
  if (!raw) return "";
  const withoutToken = raw.replace(/([?&])token=[^&#]*&?/i, "$1").replace(/[?&]$/, "");
  return withoutToken;
}
