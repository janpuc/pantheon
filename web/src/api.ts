export interface AuthInfo {
  mode: "none" | "token" | "oidc";
  authenticated: boolean;
  identity?: { subject: string; email?: string; name?: string; method: string };
  login_url: string;
}

export interface QuotaWindow {
  label: string;
  remaining_pct: number;
  used_pct: number;
  reset_at?: string;
  length_sec?: number;
  model_scope?: string;
}

export interface PlanQuota {
  pool: string;
  label: string;
  plan?: string;
  windows?: QuotaWindow[];
  effective_remaining_pct: number;
  effective_used_pct: number;
  next_reset_at?: string;
  status: "ok" | "stale" | "parse_error" | "unconfigured";
  stale?: boolean;
  last_ok_at?: string;
  checked_at: string;
  limited_until?: string;
  error?: string;
}

export interface TankUsageLedger {
  logical_model: string;
  requests: number;
  input_tokens: number;
  cached_tokens: number;
  output_tokens: number;
  cost_usd: number;
  list_cost_usd: number;
  saved_usd: number;
  updated_at: string;
}

export interface Tank {
  id: string;
  logical_model: string;
  engine_adapter: string;
  cost_tier: string;
  window_type: string;
  remaining_pct: number;
  reset_at?: string;
  enabled: boolean;
  pool?: string;
  probe_status?: string;
  stale?: boolean;
  windows?: QuotaWindow[];
  quota_note?: string;
}

export interface SensorVerdict {
  name: string;
  passed: boolean;
  exit_code: number;
  duration_ms: number;
  output?: string;
}

export interface CardOption {
  key: string;
  label: string;
  description?: string;
  style?: string;
}

export interface ArtifactMeta {
  id: string;
  project_id?: string;
  run_id?: string;
  filename: string;
  mime_type: string;
  content_type?: string;
  size_bytes: number;
  sha256?: string;
  download_url: string;
  created_at?: string;
}

export interface AuditReport {
  model: string;
  role: string;
  route_reason?: string;
  summary: string;
  blockers?: string[];
  clean: boolean;
  duration_ms?: number;
  created_at: string;
}

export interface InboxCard {
  summary: string;
  body?: string;
  files_created?: string[];
  run_id?: string;
  artifact_id?: string;
  artifacts?: ArtifactMeta[];
  diff_summary?: string;
  role?: string;
  model?: string;
  route_reason?: string;
  audit?: AuditReport;
  pr_url?: string;
  pr_number?: number;
  ship_branch?: string;
  commit_sha?: string;
  sensors?: SensorVerdict[];
  options?: CardOption[];
  chosen_option?: string;
}

export interface TaskItem {
  id: string;
  project_id: string;
  title: string;
  brief: string;
  kind: string;
  status: string;
  priority: number;
  card?: InboxCard;
  created_at: string;
}

export interface ProjectResume {
  current_state: string;
  last_verified_artifact?: string;
  next_suggested_action: string;
  updated_at?: string;
}

export interface ProjectRepo {
  name: string;
  url: string;
  default_branch?: string;
  role?: string;
}

export interface Project {
  id: string;
  name: string;
  stage: "spark" | "shaping" | "building" | "shipping" | "maintaining" | "parked" | "archived";
  repo_url?: string;
  default_branch: string;
  manifest?: { repos?: ProjectRepo[] };
  resume?: ProjectResume;
  wake_condition?: string;
  last_touched_at: string;
}

export interface VAPIDInfo {
  enabled: boolean;
  public_key: string;
  subject?: string;
  subscriptions: number;
}

export interface RunItem {
  id: string;
  project_id: string;
  engine: string;
  role?: string;
  model: string;
  route_reason?: string;
  worker_driver: string;
  status: string;
  steps: number;
  started_at: string;
  finished_at?: string;
  verdict?: {
    success: boolean;
    summary: string;
    artifact_id?: string;
    files_created?: string[];
    sensors?: SensorVerdict[];
  };
}

export interface RunStep {
  id: string;
  run_id: string;
  project_id?: string;
  seq: number;
  step_name: string;
  phase: string;
  status: "running" | "done" | "failed";
  role?: string;
  model?: string;
  route_reason?: string;
  summary?: string;
  files_touched?: string[];
  stdout_tail?: string;
  stderr_tail?: string;
  tokens_per_sec?: number;
  elapsed_ms?: number;
  started_at: string;
  finished_at?: string;
}

export interface RunSteer {
  id: string;
  run_id: string;
  message: string;
  created_at: string;
  applied_at?: string;
  applied_step?: string;
}

export interface ModelPolicyView {
  scope: string;
  role: "chat" | "code" | "fast" | "deep" | "review";
  primary_model: string;
  fallbacks: string[];
  enabled: boolean;
  is_override: boolean;
  description: string;
}

export interface ScoreboardRow {
  role: string;
  model: string;
  runs: number;
  passes: number;
  pass_rate: number;
  avg_steps: number;
  avg_tok_per_sec: number;
  avg_ttft_ms: number;
  compare_wins: number;
  actual_spend_usd: number;
  list_value_usd: number;
  savings_usd: number;
  updated_at: string;
}

export interface ScoreboardResponse {
  rows: ScoreboardRow[];
  totals: {
    actual_spend_usd: number;
    list_value_usd: number;
    savings_usd: number;
  };
}

export interface SubCLIStatus {
  name: string;
  adapter: string;
  installed: boolean;
  binary_path?: string;
  version?: string;
  authenticated: boolean;
  login_command: string;
}

export interface SubRunnerStatus {
  enabled: boolean;
  reachable: boolean;
  endpoint?: string;
  clis?: SubCLIStatus[];
  error?: string;
}

export interface ArtifactBundle {
  run_id?: string;
  project_id?: string;
  repo_url?: string;
  branch?: string;
  summary?: string;
  diff_stat?: string;
  diff_patch?: string;
  files?: Record<string, string>;
  sensors?: SensorVerdict[];
}

export interface ClaimItem {
  id: string;
  scope: string;
  layer: string;
  statement: string;
  status: string;
  confidence: number;
  score?: number;
  created_at: string;
}

export interface CompareSide {
  model: string;
  text: string;
  duration_ms: number;
  tokens: number;
  cost_usd: number;
  tool_traces?: ToolTrace[];
  error?: string;
}

export interface CompareResponse {
  prompt: string;
  a: CompareSide;
  b: CompareSide;
}

export interface StatusResponse {
  version: string;
  namespace?: string;
  database_driver: string;
  restate_enabled: boolean;
  foreground_model: string;
  status_line: string;
  tanks: Tank[];
  quotas?: PlanQuota[];
  usage?: TankUsageLedger[];
  policies?: ModelPolicyView[];
  mcp_servers: string[];
  project_count: number;
  inbox_open_count: number;
  active_runs: number;
  active_run_steps?: Record<string, RunStep>;
  recent_runs: RunItem[];
  subscription_runner?: SubRunnerStatus;
}

export interface ToolTrace {
  name: string;
  arguments?: unknown;
  output: string;
  duration_ms?: number;
  is_error?: boolean;
}

export interface StreamEventRecord {
  id: string;
  session_id: string;
  project_id?: string;
  kind: string;
  payload: {
    text?: string;
    thinking?: string;
    role?: string;
    model?: string;
    route_reason?: string;
    quota_warning?: string;
    engine?: string;
    input_tokens?: number;
    cached_tokens?: number;
    output_tokens?: number;
    cost_usd?: number;
    ttft_ms?: number;
    duration_ms?: number;
    tokens_per_sec?: number;
    tool_traces?: ToolTrace[];
    attachments?: ArtifactMeta[];
  };
  created_at: string;
}

export interface ProjectDetail {
  project: Project;
  tasks: TaskItem[];
  claims: Array<{ id: string; layer: string; statement: string; confidence: number }>;
  runs: RunItem[];
  recipes: Array<{ id: string; name: string; description: string; typescript_sig: string }>;
  compiled_context?: { version: number; packet_markdown: string; token_count: number; compiled_at: string };
  policies?: ModelPolicyView[];
}

const TOKEN_KEY = "pantheon_bearer_token";

export function getSavedToken(): string {
  return localStorage.getItem(TOKEN_KEY) || "";
}

export function setSavedToken(tok: string): void {
  if (tok) localStorage.setItem(TOKEN_KEY, tok);
  else localStorage.removeItem(TOKEN_KEY);
}

export async function apiFetch<T>(path: string, init?: RequestInit): Promise<T> {
  const token = getSavedToken();
  const headers = new Headers(init?.headers || {});
  if (init?.body && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  if (token) {
    headers.set("Authorization", `Bearer ${token}`);
  }
  const resp = await fetch(path, { ...init, headers, credentials: "same-origin" });
  if (!resp.ok) {
    const text = await resp.text();
    throw new Error(text || `HTTP ${resp.status}`);
  }
  if (resp.status === 204) return undefined as T;
  return resp.json() as Promise<T>;
}

export async function uploadArtifact(file: File, projectId?: string): Promise<ArtifactMeta> {
  const form = new FormData();
  form.append("file", file, file.name);
  if (projectId) form.append("project_id", projectId);
  const token = getSavedToken();
  const headers = new Headers();
  if (token) headers.set("Authorization", `Bearer ${token}`);
  const resp = await fetch("/api/v1/artifacts", {
    method: "POST",
    headers,
    body: form,
    credentials: "same-origin",
  });
  if (!resp.ok) {
    throw new Error((await resp.text()) || `HTTP ${resp.status}`);
  }
  return resp.json() as Promise<ArtifactMeta>;
}

export function artifactDownloadUrl(idOrUrl: string, inline = false): string {
  const token = getSavedToken();
  let path = idOrUrl;
  if (!path.startsWith("/api/v1/artifacts/")) {
    const raw = idOrUrl.replace(/^artifact:\/\//, "");
    path = `/api/v1/artifacts/${encodeURIComponent(raw)}/download`;
  }
  const params = new URLSearchParams();
  if (inline) params.set("inline", "1");
  if (token) params.set("token", token);
  const q = params.toString();
  return q ? `${path}?${q}` : path;
}
