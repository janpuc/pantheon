import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Activity,
  ArrowUp,
  Brain,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Code2,
  Command,
  Copy,
  Cpu,
  Download,
  FileText,
  FolderKanban,
  GitBranch,
  Inbox as InboxIcon,
  KeyRound,
  Layers,
  Menu,
  MessageSquare,
  Moon,
  MoreHorizontal,
  Paperclip,
  Play,
  Plus,
  RefreshCw,
  Scale,
  Search,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Sun,
  Terminal,
  Trash2,
  X,
  XCircle,
} from "lucide-react";
import { Markdown } from "./Markdown";
import { localGhostMatch, nextWordFromSuffix } from "./suggest";
import {
  apiFetch,
  ArtifactBundle,
  artifactDownloadUrl,
  ArtifactMeta,
  AuthInfo,
  ClaimItem,
  CompareResponse,
  getSavedToken,
  Project,
  ProjectDetail,
  RunItem,
  RunSteer,
  RunStep,
  setSavedToken,
  StatusResponse,
  StreamEventRecord,
  TaskItem,
  ToolTrace,
  uploadArtifact,
} from "./api";
import { formatRouteBadge, NowRunningBar, StepRailModal } from "./StepRail";
import { PolicyDrawer } from "./PolicyDrawer";
import { LiveActionRail } from "./ActionRail";
import {
  buildGroupedModelOptions,
  Button,
  SegmentedTabs,
  Select,
  shortModelName,
  SlideDrawer,
  Switch,
} from "./ui";

type View = "inbox" | "stream" | "projects";

interface ChatMessage {
  id: string;
  role: "user" | "assistant";
  text: string;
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
}

function formatFileSize(n?: number): string {
  if (!n || n <= 0) return "";
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MiB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KiB`;
  return `${n} B`;
}

function extractArtifactRefs(text?: string): string[] {
  if (!text) return [];
  const matches = text.match(/(?:artifact:\/\/[A-Za-z0-9_-]{8,}|\/api\/v1\/artifacts\/[A-Za-z0-9_-]{8,}\/download)/g);
  if (!matches) return [];
  const ids = new Set<string>();
  for (const m of matches) {
    if (m.startsWith("artifact://")) {
      ids.add(m);
    } else {
      const raw = m.replace(/^\/api\/v1\/artifacts\//, "").replace(/\/download$/, "");
      if (raw) ids.add(`artifact://${raw}`);
    }
  }
  return Array.from(ids);
}

function extractTraceCode(tr: ToolTrace): string {
  if (!tr.arguments) return "";
  if (typeof tr.arguments === "string") {
    try {
      const parsed = JSON.parse(tr.arguments) as { code?: string; query?: string };
      return parsed.code || parsed.query || tr.arguments;
    } catch {
      return tr.arguments;
    }
  }
  if (typeof tr.arguments === "object") {
    const obj = tr.arguments as { code?: string; query?: string };
    return obj.code || obj.query || JSON.stringify(tr.arguments, null, 2);
  }
  return "";
}

function countRLMCalls(traces?: ToolTrace[]): number {
  if (!traces) return 0;
  let count = 0;
  for (const tr of traces) {
    const code = extractTraceCode(tr);
    const matches = code.match(/llm\.(query|map)\s*\(/g);
    if (matches) count += matches.length;
  }
  return count;
}

function formatResetCountdown(iso?: string): string {
  if (!iso) return "";
  const diffMs = new Date(iso).getTime() - Date.now();
  if (Number.isNaN(diffMs)) return "";
  if (diffMs <= 60_000) return "resets soon";
  const mins = Math.floor(diffMs / 60_000);
  const days = Math.floor(mins / 1440);
  const hours = Math.floor((mins % 1440) / 60);
  const remMins = mins % 60;
  if (days > 0) return `resets in ${days}d ${hours}h`;
  if (hours > 0) return `resets in ${hours}h ${remMins}m`;
  return `resets in ${remMins}m`;
}

const SIGN_IN_MOTIF_PHRASES = [
  "every frontier mind, united.",
  "memory that never forgets.",
  "work that outlasts the night.",
  "glass, never a black box.",
  "sovereign, on your metal.",
  "for you.",
];

const RELATED_STOPWORDS = new Set([
  "about",
  "after",
  "again",
  "all",
  "also",
  "build",
  "check",
  "checks",
  "claim",
  "default",
  "file",
  "files",
  "from",
  "have",
  "into",
  "just",
  "latest",
  "make",
  "more",
  "need",
  "only",
  "over",
  "passed",
  "project",
  "ready",
  "should",
  "some",
  "that",
  "their",
  "there",
  "these",
  "this",
  "using",
  "verified",
  "when",
  "with",
  "work",
]);

function extractClaimTokens(text: string): Set<string> {
  const tokens = new Set<string>();
  const raw = text.toLowerCase().match(/[a-z0-9][a-z0-9_-]{3,}/g) || [];
  for (const tok of raw) {
    if (!RELATED_STOPWORDS.has(tok) && !/^\d+$/.test(tok)) {
      tokens.add(tok);
    }
  }
  return tokens;
}

function computeRelatedClaims(list: ClaimItem[]): Map<string, ClaimItem[]> {
  const tokenMap = new Map<string, Set<string>>();
  for (const c of list) {
    tokenMap.set(c.id, extractClaimTokens(c.statement));
  }
  const result = new Map<string, ClaimItem[]>();
  for (const c of list) {
    const cTokens = tokenMap.get(c.id) || new Set<string>();
    const scored: Array<{ item: ClaimItem; weight: number }> = [];
    for (const other of list) {
      if (other.id === c.id) continue;
      let weight = 0;
      if (c.scope && c.scope !== "global" && c.scope === other.scope) {
        weight += 2;
      }
      const oTokens = tokenMap.get(other.id) || new Set<string>();
      let shared = 0;
      for (const tok of cTokens) {
        if (oTokens.has(tok)) shared++;
      }
      if (shared >= 2) {
        weight += shared;
      } else if (shared === 1 && weight > 0) {
        weight += 1;
      }
      if (weight >= 2) {
        scored.push({ item: other, weight });
      }
    }
    scored.sort((a, b) => b.weight - a.weight);
    if (scored.length > 0) {
      result.set(c.id, scored.slice(0, 4).map((s) => s.item));
    }
  }
  return result;
}

function SignInMotif() {
  const reducedMotion =
    typeof window !== "undefined" &&
    window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
  const [index, setIndex] = useState(reducedMotion ? SIGN_IN_MOTIF_PHRASES.length - 1 : 0);
  const [visible, setVisible] = useState(true);

  useEffect(() => {
    if (reducedMotion || index >= SIGN_IN_MOTIF_PHRASES.length - 1) return;
    const fadeTimer = window.setTimeout(() => setVisible(false), 1850);
    const nextTimer = window.setTimeout(() => {
      setIndex((i) => Math.min(i + 1, SIGN_IN_MOTIF_PHRASES.length - 1));
      setVisible(true);
    }, 2300);
    return () => {
      window.clearTimeout(fadeTimer);
      window.clearTimeout(nextTimer);
    };
  }, [index, reducedMotion]);

  const settled = index === SIGN_IN_MOTIF_PHRASES.length - 1;
  return (
    <p className="text-xs text-zinc-400 mt-0.5 min-h-[1.125rem]">
      Pantheon is{" "}
      <span
        className={`cr-motif inline-block ${
          visible ? "opacity-100" : "opacity-0"
        } ${settled ? "text-[#f4f4f6] font-medium" : "text-zinc-300"}`}
      >
        {SIGN_IN_MOTIF_PHRASES[index]}
      </span>
    </p>
  );
}

export default function App() {
  const [dark, setDark] = useState<boolean>(() => {
    const saved = localStorage.getItem("pantheon_theme");
    if (saved) return saved === "dark";
    return true;
  });

  const [view, setView] = useState<View>("inbox");
  const [auth, setAuth] = useState<AuthInfo | null>(null);
  const [tokenInput, setTokenInput] = useState("");
  const [authError, setAuthError] = useState("");

  const [status, setStatus] = useState<StatusResponse | null>(null);
  const [inbox, setInbox] = useState<TaskItem[]>([]);
  const [inboxCursor, setInboxCursor] = useState<number>(0);
  const [projects, setProjects] = useState<Project[]>([]);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [mountedProject, setMountedProject] = useState<string>("");
  const [forkMode, setForkMode] = useState(false);
  const [composer, setComposer] = useState("");
  const [ghostSuffix, setGhostSuffix] = useState("");
  const [autocompleteEnabled, setAutocompleteEnabled] = useState<boolean>(() => {
    const saved = localStorage.getItem("pantheon_autocomplete");
    return saved === null ? true : saved !== "false";
  });
  const [sending, setSending] = useState(false);
  const [sseConnected, setSseConnected] = useState(false);

  const [drawerRunsOpen, setDrawerRunsOpen] = useState(false);
  const [policyDrawerOpen, setPolicyDrawerOpen] = useState(false);
  const [inspectedRun, setInspectedRun] = useState<RunItem | null>(null);
  const [inspectedSteps, setInspectedSteps] = useState<RunStep[]>([]);
  const [inspectedSteers, setInspectedSteers] = useState<RunSteer[]>([]);
  const [liveActiveSteps, setLiveActiveSteps] = useState<Record<string, RunStep>>({});
  const [auditingId, setAuditingId] = useState("");
  const [shippingId, setShippingId] = useState("");
  const [shipBanner, setShipBanner] = useState<Record<string, string>>({});
  const [expandedMeta, setExpandedMeta] = useState<Record<string, boolean>>({});
  const [toast, setToast] = useState<string>("");
  const streamAbortRef = useRef<AbortController | null>(null);
  const showToast = useCallback((msg: string) => {
    setToast(msg);
    window.setTimeout(() => {
      setToast((cur) => (cur === msg ? "" : cur));
    }, 2400);
  }, []);
  const [refreshingQuotas, setRefreshingQuotas] = useState(false);
  const [brainDrawerOpen, setBrainDrawerOpen] = useState(false);
  const [claims, setClaims] = useState<ClaimItem[]>([]);
  const [recallQuery, setRecallQuery] = useState("");
  const [newClaimText, setNewClaimText] = useState("");
  const [newClaimLayer, setNewClaimLayer] = useState<"decision" | "constraint" | "world_fact" | "experience">("decision");
  const [brainAddOpen, setBrainAddOpen] = useState(false);
  const [brainProjectFilter, setBrainProjectFilter] = useState<string>("");
  const [brainLayerFilter, setBrainLayerFilter] = useState<string>("all");
  const [expandedRelatedClaims, setExpandedRelatedClaims] = useState<Record<string, boolean>>({});
  const [highlightedClaimId, setHighlightedClaimId] = useState<string>("");
  const [projectAddRepoOpen, setProjectAddRepoOpen] = useState(false);
  const [projectWakeOpen, setProjectWakeOpen] = useState(false);
  const [projectManageOpen, setProjectManageOpen] = useState(false);

  const [compareOpen, setCompareOpen] = useState(false);
  const [comparePrompt, setComparePrompt] = useState("");
  const [compareModelA, setCompareModelA] = useState("");
  const [compareModelB, setCompareModelB] = useState("");
  const [compareMode, setCompareMode] = useState<"chat" | "race">("chat");
  const [raceProjectId, setRaceProjectId] = useState("");
  const [raceOutcome, setRaceOutcome] = useState<{ winner_model?: string; winner_run_id?: string; card_id?: string; duration_ms_a?: number; duration_ms_b?: number } | null>(null);
  const [compareBusy, setCompareBusy] = useState(false);
  const [compareResult, setCompareResult] = useState<CompareResponse | null>(null);
  const [compareVoted, setCompareVoted] = useState("");

  const [cmdOpen, setCmdOpen] = useState(false);
  const [cmdQuery, setCmdQuery] = useState("");
  const [peekOpen, setPeekOpen] = useState(false);
  const [peekInput, setPeekInput] = useState("");
  const [peekSending, setPeekSending] = useState(false);
  const [peekTurns, setPeekTurns] = useState<
    Array<{ id: string; question: string; answer: string; model?: string; work_role?: string; streaming?: boolean }>
  >([]);
  const peekAbortRef = useRef<AbortController | null>(null);
  const peekInputRef = useRef<HTMLInputElement | null>(null);
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false);
  const [openCardMenuId, setOpenCardMenuId] = useState("");
  const [copiedMsgId, setCopiedMsgId] = useState("");
  const [wakeInput, setWakeInput] = useState("");
  const [newRepoAlias, setNewRepoAlias] = useState("");
  const [newRepoUrl, setNewRepoUrl] = useState("");
  const [newRepoBranch, setNewRepoBranch] = useState("main");
  const [splitId, setSplitId] = useState("");
  const [splitName, setSplitName] = useState("");
  const [projectActionBusy, setProjectActionBusy] = useState(false);

  const [selectedProject, setSelectedProject] = useState<ProjectDetail | null>(null);
  const [sparkModalOpen, setSparkModalOpen] = useState(false);
  const [sparkTitle, setSparkTitle] = useState("");
  const [sparkIdea, setSparkIdea] = useState("");
  const [sparkAutoBuild, setSparkAutoBuild] = useState(false);
  const [busyId, setBusyId] = useState<string>("");
  const [artifactModal, setArtifactModal] = useState<{
    id: string;
    bundle: ArtifactBundle;
    activeTab: string;
  } | null>(null);
  const [copiedCmd, setCopiedCmd] = useState<string>("");
  const [pendingAttachments, setPendingAttachments] = useState<ArtifactMeta[]>([]);
  const [uploadingFiles, setUploadingFiles] = useState(false);
  const [dragOverStream, setDragOverStream] = useState(false);

  const streamEndRef = useRef<HTMLDivElement | null>(null);
  const composerInputRef = useRef<HTMLInputElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const cmdInputRef = useRef<HTMLInputElement | null>(null);
  const gPressedRef = useRef<number>(0);
  const ghostAbortRef = useRef<AbortController | null>(null);
  const ghostTimerRef = useRef<number | null>(null);
  const ghostSeqRef = useRef<number>(0);
  const prevComposerRef = useRef<string>("");
  const undoRetryRef = useRef<(retryAfter?: boolean) => Promise<void>>(async () => {});

  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    localStorage.setItem("pantheon_theme", dark ? "dark" : "light");
  }, [dark]);

  const loadAuth = useCallback(async () => {
    try {
      const info = await apiFetch<AuthInfo>("/api/v1/auth/me");
      setAuth(info);
    } catch {
      setAuth({ mode: "token", authenticated: false, login_url: "/api/v1/auth/oidc/login" });
    }
  }, []);

  const refreshAll = useCallback(async () => {
    try {
      const [st, inb, projs, evs] = await Promise.all([
        apiFetch<StatusResponse>("/api/v1/status"),
        apiFetch<{ cards: TaskItem[] }>("/api/v1/inbox"),
        apiFetch<{ projects: Project[] }>("/api/v1/projects"),
        apiFetch<{ events: StreamEventRecord[] }>(
          `/api/v1/stream/events${mountedProject ? `?project_id=${encodeURIComponent(mountedProject)}` : ""}`
        ),
      ]);
      setStatus(st);
      if (st.active_run_steps) {
        setLiveActiveSteps((prev) => ({ ...prev, ...st.active_run_steps }));
      }
      setInbox(inb.cards || []);
      setProjects(projs.projects || []);
      const mapped: ChatMessage[] = (evs.events || [])
        .filter((e) => e.kind === "user_msg" || e.kind === "assistant_msg")
        .map((e) => ({
          id: e.id,
          role: e.kind === "user_msg" ? "user" : "assistant",
          text: e.payload?.text || "",
          work_role: e.payload?.role,
          model: e.payload?.model,
          route_reason: e.payload?.route_reason,
          quota_warning: e.payload?.quota_warning,
          project_id: e.project_id,
          input_tokens: e.payload?.input_tokens,
          cached_tokens: e.payload?.cached_tokens,
          output_tokens: e.payload?.output_tokens,
          cost_usd: e.payload?.cost_usd,
          ttft_ms: e.payload?.ttft_ms,
          duration_ms: e.payload?.duration_ms,
          tokens_per_sec: e.payload?.tokens_per_sec,
          tool_traces: e.payload?.tool_traces,
          attachments: e.payload?.attachments,
        }));
      setMessages(mapped);
    } catch (err) {
      console.error("refresh error:", err);
    }
  }, [mountedProject]);

  const loadClaims = useCallback(async () => {
    try {
      const res = await apiFetch<{ claims: ClaimItem[] }>("/api/v1/brain/claims");
      setClaims(res.claims || []);
    } catch (err) {
      console.error("load claims error:", err);
    }
  }, []);

  useEffect(() => {
    void loadAuth();
  }, [loadAuth]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    void refreshAll();
  }, [auth?.authenticated, refreshAll]);

  useEffect(() => {
    if (brainDrawerOpen && auth?.authenticated) {
      void loadClaims();
    }
  }, [brainDrawerOpen, auth?.authenticated, loadClaims]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    const tok = getSavedToken();
    const url = tok ? `/api/v1/agui/stream?token=${encodeURIComponent(tok)}` : "/api/v1/agui/stream";
    const es = new EventSource(url);
    es.onopen = () => setSseConnected(true);
    es.onerror = () => setSseConnected(false);
    const onRefresh = () => void refreshAll();
    const onStepEvent = (ev: MessageEvent) => {
      try {
        const parsed = JSON.parse(ev.data) as { data?: RunStep };
        const st = parsed?.data;
        if (!st || !st.run_id) return;
        setLiveActiveSteps((prev) => ({ ...prev, [st.run_id]: st }));
        setInspectedSteps((prev) => {
          if (inspectedRun && inspectedRun.id !== st.run_id) return prev;
          const idx = prev.findIndex((x) => x.id === st.id);
          if (idx >= 0) {
            const next = [...prev];
            next[idx] = st;
            return next;
          }
          return [...prev, st].sort((a, b) => a.seq - b.seq);
        });
      } catch {
        // ignore malformed step event
      }
    };
    es.addEventListener("INBOX_UPDATED", onRefresh);
    es.addEventListener("RUN_FINISHED", onRefresh);
    es.addEventListener("RUN_STARTED", onRefresh);
    es.addEventListener("STATE_DELTA", onRefresh);
    es.addEventListener("RUN_STEP_STARTED", onStepEvent);
    es.addEventListener("RUN_STEP_PROGRESS", onStepEvent);
    es.addEventListener("RUN_STEP_DONE", onStepEvent);
    es.addEventListener("RUN_STEER_QUEUED", onRefresh);
    return () => {
      es.close();
      setSseConnected(false);
    };
  }, [auth?.authenticated, refreshAll, inspectedRun]);

  useEffect(() => {
    streamEndRef.current?.scrollIntoView({ behavior: "smooth" });
  }, [messages.length, view]);

  // Linear + Things 3 keyboard shortcuts.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setCmdOpen((open) => {
          const next = !open;
          if (next) setTimeout(() => cmdInputRef.current?.focus(), 20);
          return next;
        });
        return;
      }
      if ((e.metaKey || e.ctrlKey) && e.key === "/") {
        e.preventDefault();
        setShortcutsOpen((open) => !open);
        return;
      }
      if (e.altKey && !e.metaKey && !e.ctrlKey && view === "stream") {
        const k = e.key.toLowerCase();
        if (e.code === "KeyF" || k === "f" || e.key === "ƒ") {
          e.preventDefault();
          setPeekOpen((open) => {
            const next = !open;
            if (next) setTimeout(() => peekInputRef.current?.focus(), 30);
            else {
              peekAbortRef.current?.abort();
              setPeekTurns([]);
              setPeekInput("");
              setPeekSending(false);
            }
            return next;
          });
          return;
        }
        if (e.code === "KeyZ" || k === "z" || e.key === "Ω") {
          e.preventDefault();
          void undoRetryRef.current(false);
          return;
        }
        if (e.code === "KeyR" || k === "r" || e.key === "®") {
          e.preventDefault();
          void undoRetryRef.current(true);
          return;
        }
      }
      if (e.key === "Escape") {
        if (peekOpen) {
          peekAbortRef.current?.abort();
          setPeekOpen(false);
          setPeekTurns([]);
          setPeekInput("");
          setPeekSending(false);
          return;
        }
        setCmdOpen(false);
        setShortcutsOpen(false);
        setMobileMenuOpen(false);
        setOpenCardMenuId("");
        setSparkModalOpen(false);
        setSelectedProject(null);
        setDrawerRunsOpen(false);
        setPolicyDrawerOpen(false);
        setInspectedRun(null);
        setBrainDrawerOpen(false);
        setCompareOpen(false);
        setArtifactModal(null);
        return;
      }
      const targetEl = e.target as HTMLElement | null;
      const tag = targetEl?.tagName;
      if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || targetEl?.isContentEditable || e.metaKey || e.ctrlKey || e.altKey) {
        return;
      }
      const now = Date.now();
      if (e.key === "g") {
        gPressedRef.current = now;
        return;
      }
      if (now - gPressedRef.current < 900) {
        if (e.key === "i") { setView("inbox"); gPressedRef.current = 0; return; }
        if (e.key === "s") { setView("stream"); gPressedRef.current = 0; return; }
        if (e.key === "p") { setView("projects"); gPressedRef.current = 0; return; }
      }
      if (e.key === "1") { setView("inbox"); return; }
      if (e.key === "2") { setView("stream"); return; }
      if (e.key === "3") { setView("projects"); return; }
      if (view === "inbox" && e.key === "j") {
        setInboxCursor((c) => Math.min(Math.max(inbox.length - 1, 0), c + 1));
        return;
      }
      if (view === "inbox" && e.key === "k") {
        setInboxCursor((c) => Math.max(0, c - 1));
        return;
      }
      if (e.key === "?") {
        e.preventDefault();
        if (view === "stream") {
          setPeekOpen(true);
          setTimeout(() => peekInputRef.current?.focus(), 30);
        } else {
          setShortcutsOpen((open) => !open);
        }
        return;
      }
      if (e.key === "f") {
        e.preventDefault();
        setView("stream");
        setPeekOpen(true);
        setTimeout(() => peekInputRef.current?.focus(), 30);
        return;
      }
      if (e.key === "n") {
        e.preventDefault();
        setSparkModalOpen(true);
      } else if (e.key === "/") {
        e.preventDefault();
        setView("stream");
        setTimeout(() => composerInputRef.current?.focus(), 30);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [view, inbox.length, peekOpen]);

  const openArtifactInspector = async (artifactId: string, preferredTab?: string) => {
    const rawId = artifactId.replace(/^artifact:\/\//, "");
    try {
      const bundle = await apiFetch<ArtifactBundle>(`/api/v1/artifacts/${encodeURIComponent(rawId)}`);
      const files = Object.keys(bundle.files || {}).sort();
      const firstTab =
        preferredTab && bundle.files && Object.prototype.hasOwnProperty.call(bundle.files, preferredTab)
          ? preferredTab
          : bundle.diff_patch
          ? "__diff__"
          : files[0] || "__sensors__";
      setArtifactModal({ id: artifactId, bundle, activeTab: firstTab });
    } catch (err) {
      console.error("load artifact error:", err);
    }
  };

  const formatHumanDuration = (ms: number): string => {
    if (!Number.isFinite(ms) || ms < 0) return "0ms";
    if (ms < 1000) return `${Math.round(ms)}ms`;
    return `${(ms / 1000).toFixed(1)}s`;
  };

  const formatRelativeTime = (iso?: string): string => {
    if (!iso) return "";
    const diffMs = Math.max(0, Date.now() - new Date(iso).getTime());
    const mins = Math.floor(diffMs / 60000);
    if (mins < 1) return "just now";
    if (mins < 60) return `${mins}m ago`;
    const hours = Math.floor(mins / 60);
    if (hours < 24) return `${hours}h ago`;
    const days = Math.floor(hours / 24);
    return `${days}d ago`;
  };

  const sanitizeHumanText = (raw?: string): string => {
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
  };

  const extractCardFiles = (card?: TaskItem["card"]): string[] => {
    if (!card) return [];
    if (card.files_created && card.files_created.length > 0) return card.files_created;
    if (card.body) {
      for (const line of card.body.split("\n")) {
        if (line.startsWith("Files:")) {
          return line
            .slice("Files:".length)
            .split(",")
            .map((f) => f.trim())
            .filter(Boolean);
        }
      }
    }
    return [];
  };

  const downloadArtifactBundle = (id: string, bundle: ArtifactBundle) => {
    const blob = new Blob([JSON.stringify(bundle, null, 2)], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${(bundle.project_id || "pantheon").replace(/[^a-z0-9-_]/gi, "_")}_${id.replace("artifact://", "")}.json`;
    a.click();
    URL.revokeObjectURL(url);
  };

  const copyCommand = async (cmd: string) => {
    try {
      await navigator.clipboard.writeText(cmd);
      setCopiedCmd(cmd);
      setTimeout(() => setCopiedCmd(""), 1800);
    } catch {
      // ignore clipboard errors
    }
  };

  const handleTokenSignIn = async (e: React.FormEvent) => {
    e.preventDefault();
    setAuthError("");
    setSavedToken(tokenInput.trim());
    try {
      const info = await apiFetch<AuthInfo>("/api/v1/auth/me");
      if (info.authenticated) {
        setAuth(info);
      } else {
        setSavedToken("");
        setAuthError("Token rejected by server.");
      }
    } catch {
      setSavedToken("");
      setAuthError("Unable to validate token.");
    }
  };

  const handleUploadFiles = async (files: FileList | File[]) => {
    const list = Array.from(files);
    if (list.length === 0) return;
    setUploadingFiles(true);
    try {
      const uploaded: ArtifactMeta[] = [];
      for (const file of list) {
        const meta = await uploadArtifact(file, mountedProject || undefined);
        uploaded.push(meta);
      }
      setPendingAttachments((prev) => [...prev, ...uploaded]);
    } catch (err) {
      console.error("upload error:", err);
      window.alert(`Upload failed: ${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setUploadingFiles(false);
    }
  };

  const handleComposerPaste = (e: React.ClipboardEvent) => {
    const files = e.clipboardData?.files;
    if (files && files.length > 0) {
      e.preventDefault();
      void handleUploadFiles(files);
    }
  };

  const dismissGhost = useCallback(() => {
    if (ghostTimerRef.current !== null) {
      window.clearTimeout(ghostTimerRef.current);
      ghostTimerRef.current = null;
    }
    if (ghostAbortRef.current) {
      ghostAbortRef.current.abort();
      ghostAbortRef.current = null;
    }
    ghostSeqRef.current += 1;
    setGhostSuffix("");
  }, []);

  const toggleAutocomplete = useCallback(() => {
    setAutocompleteEnabled((prev) => {
      const next = !prev;
      localStorage.setItem("pantheon_autocomplete", next ? "true" : "false");
      if (!next) {
        dismissGhost();
      }
      showToast(next ? "Autocomplete on" : "Autocomplete off");
      return next;
    });
  }, [dismissGhost, showToast]);

  const scheduleGhostFetch = useCallback(
    (prefix: string, delayMs = 160) => {
      if (ghostTimerRef.current !== null) {
        window.clearTimeout(ghostTimerRef.current);
        ghostTimerRef.current = null;
      }
      if (ghostAbortRef.current) {
        ghostAbortRef.current.abort();
        ghostAbortRef.current = null;
      }
      const trimmed = prefix.trim();
      if (!autocompleteEnabled || sending || trimmed.length < 1 || trimmed.startsWith("/")) {
        return;
      }
      const payloadPrefix = prefix.length > 2000 ? prefix.slice(-2000) : prefix;
      ghostSeqRef.current += 1;
      const seq = ghostSeqRef.current;
      const project = mountedProject;
      ghostTimerRef.current = window.setTimeout(async () => {
        ghostTimerRef.current = null;
        if (seq !== ghostSeqRef.current) return;
        const ac = new AbortController();
        ghostAbortRef.current = ac;
        try {
          const token = getSavedToken();
          const headers: Record<string, string> = { "Content-Type": "application/json" };
          if (token) headers.Authorization = `Bearer ${token}`;
          const resp = await fetch("/api/v1/stream/suggest", {
            method: "POST",
            signal: ac.signal,
            headers,
            credentials: "same-origin",
            body: JSON.stringify({ project_id: project, prefix: payloadPrefix }),
          });
          if (!resp.ok || seq !== ghostSeqRef.current) return;
          const data = (await resp.json()) as { suffix?: string };
          if (seq !== ghostSeqRef.current) return;
          if ((composerInputRef.current?.value ?? "") === prefix && data.suffix) {
            setGhostSuffix(data.suffix);
          }
        } catch {
          // Silently drop timeout/abort/network errors.
        } finally {
          if (ghostAbortRef.current === ac) {
            ghostAbortRef.current = null;
          }
        }
      }, delayMs);
    },
    [autocompleteEnabled, mountedProject, sending]
  );

  const composerHistory = useMemo(
    () => messages.filter((m) => m.role === "user" && m.text.trim()).map((m) => m.text),
    [messages]
  );

  const handleComposerChange = (nextVal: string) => {
    const prevVal = prevComposerRef.current;
    prevComposerRef.current = nextVal;
    setComposer(nextVal);

    if (ghostTimerRef.current !== null) {
      window.clearTimeout(ghostTimerRef.current);
      ghostTimerRef.current = null;
    }
    if (ghostAbortRef.current) {
      ghostAbortRef.current.abort();
      ghostAbortRef.current = null;
    }
    ghostSeqRef.current += 1;

    if (!autocompleteEnabled || !nextVal) {
      setGhostSuffix("");
      return;
    }

    // Tier 0a: 0ms Fish-shell local slice when typed text matches active ghost suffix.
    if (ghostSuffix && nextVal.startsWith(prevVal)) {
      const added = nextVal.slice(prevVal.length);
      if (added && ghostSuffix.startsWith(added)) {
        const remaining = ghostSuffix.slice(added.length);
        setGhostSuffix(remaining);
        if (!remaining) {
          scheduleGhostFetch(nextVal, 80);
        }
        return;
      }
    }

    // Tier 0b: Instant local history / project prefix match.
    const local = localGhostMatch(
      nextVal,
      composerHistory,
      projects.map((p) => p.id)
    );
    if (local) {
      setGhostSuffix(local);
      return;
    }

    setGhostSuffix("");
    scheduleGhostFetch(nextVal, 160);
  };

  const acceptFullGhost = () => {
    if (!ghostSuffix) return;
    const nextVal = composer + ghostSuffix;
    prevComposerRef.current = nextVal;
    setComposer(nextVal);
    dismissGhost();
    requestAnimationFrame(() => {
      const el = composerInputRef.current;
      if (el) {
        el.focus();
        el.setSelectionRange(nextVal.length, nextVal.length);
      }
    });
    scheduleGhostFetch(nextVal, 80);
  };

  const acceptNextGhostWord = () => {
    if (!ghostSuffix) return;
    const { accepted, rest } = nextWordFromSuffix(ghostSuffix);
    if (!accepted) return;
    const nextVal = composer + accepted;
    prevComposerRef.current = nextVal;
    setComposer(nextVal);
    setGhostSuffix(rest);
    requestAnimationFrame(() => {
      const el = composerInputRef.current;
      if (el) {
        el.focus();
        el.setSelectionRange(nextVal.length, nextVal.length);
      }
    });
    if (!rest) {
      scheduleGhostFetch(nextVal, 80);
    }
  };

  const handleComposerKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (!ghostSuffix) return;
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      dismissGhost();
      return;
    }
    if (e.key === "Tab" && !e.shiftKey) {
      if (composer.trim().startsWith("/")) return;
      e.preventDefault();
      acceptNextGhostWord();
      return;
    }
    if (e.key === "Tab" && e.shiftKey) {
      e.preventDefault();
      acceptFullGhost();
      return;
    }
    if (e.key === "ArrowRight") {
      const el = e.currentTarget;
      if (el.selectionStart === el.value.length && el.selectionEnd === el.value.length) {
        e.preventDefault();
        acceptFullGhost();
      }
    }
  };

  const closePeek = useCallback(() => {
    peekAbortRef.current?.abort();
    peekAbortRef.current = null;
    setPeekOpen(false);
    setPeekTurns([]);
    setPeekInput("");
    setPeekSending(false);
  }, []);

  const askInPeek = useCallback(
    async (rawQuestion: string) => {
      const cleanQ = rawQuestion.replace(/^\?\s*/, "").trim();
      if (!cleanQ || peekSending) return;
      setPeekOpen(true);
      setPeekInput("");
      const turnId = `peek-${Date.now()}`;
      const priorSummary = peekTurns
        .filter((t) => t.question.trim() && t.answer.trim())
        .map((t) => `User: ${t.question}\nAssistant: ${t.answer.slice(0, 600)}`)
        .join("\n\n");
      const messageToSend = priorSummary
        ? `Ephemeral side-question context:\n${priorSummary}\n\nFollow-up question: ${cleanQ}`
        : cleanQ;

      setPeekTurns((prev) => [
        ...prev,
        { id: turnId, question: cleanQ, answer: "", model: status?.foreground_model, work_role: "chat", streaming: true },
      ]);
      setPeekSending(true);
      const ac = new AbortController();
      peekAbortRef.current = ac;
      try {
        const token = getSavedToken();
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
          Accept: "text/event-stream",
        };
        if (token) headers.Authorization = `Bearer ${token}`;
        const resp = await fetch("/api/v1/stream/chat", {
          method: "POST",
          signal: ac.signal,
          headers,
          credentials: "same-origin",
          body: JSON.stringify({
            project_id: mountedProject,
            message: messageToSend,
            fork: true,
            stream: true,
          }),
        });
        if (!resp.ok || !resp.body) {
          throw new Error((await resp.text()) || `HTTP ${resp.status}`);
        }
        const reader = resp.body.getReader();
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
            if (line.startsWith("event:")) {
              curEvent = line.slice(6).trim();
              continue;
            }
            if (!line.startsWith("data:")) continue;
            const payloadStr = line.slice(5).trim();
            if (!payloadStr) continue;
            try {
              const p = JSON.parse(payloadStr) as Record<string, unknown>;
              if (curEvent === "start") {
                setPeekTurns((prev) =>
                  prev.map((t) =>
                    t.id === turnId
                      ? {
                          ...t,
                          model: String(p.model || t.model || ""),
                          work_role: String(p.role || t.work_role || "chat"),
                        }
                      : t
                  )
                );
              } else if (curEvent === "delta") {
                const chunk = String(p.text || "");
                setPeekTurns((prev) =>
                  prev.map((t) => (t.id === turnId ? { ...t, answer: t.answer + chunk } : t))
                );
              } else if (curEvent === "done") {
                setPeekTurns((prev) =>
                  prev.map((t) =>
                    t.id === turnId
                      ? {
                          ...t,
                          answer: String(p.text || t.answer),
                          model: String(p.model || t.model || ""),
                          work_role: String(p.role || t.work_role || "chat"),
                          streaming: false,
                        }
                      : t
                  )
                );
              } else if (curEvent === "error") {
                setPeekTurns((prev) =>
                  prev.map((t) =>
                    t.id === turnId
                      ? { ...t, answer: `Error: ${String(p.error || "unknown error")}`, streaming: false }
                      : t
                  )
                );
              }
            } catch {
              // ignore malformed chunk
            }
          }
        }
      } catch (err) {
        if (!ac.signal.aborted) {
          setPeekTurns((prev) =>
            prev.map((t) =>
              t.id === turnId
                ? { ...t, answer: `Error: ${err instanceof Error ? err.message : String(err)}`, streaming: false }
                : t
            )
          );
        }
      } finally {
        if (peekAbortRef.current === ac) peekAbortRef.current = null;
        setPeekSending(false);
        setPeekTurns((prev) => prev.map((t) => (t.id === turnId ? { ...t, streaming: false } : t)));
      }
    },
    [mountedProject, peekSending, peekTurns, status?.foreground_model]
  );

  const handlePromotePeek = async () => {
    const completed = peekTurns.filter((t) => t.question.trim() || t.answer.trim());
    if (completed.length === 0 || peekSending) return;
    try {
      await apiFetch("/api/v1/stream/promote", {
        method: "POST",
        body: JSON.stringify({
          session_id: "default",
          project_id: mountedProject,
          turns: completed.map((t) => ({
            question: t.question,
            answer: t.answer,
            model: t.model,
            role: t.work_role,
          })),
        }),
      });
      closePeek();
      await refreshAll();
      showToast("Promoted to Stream");
    } catch (err) {
      showToast(`Promote failed: ${err instanceof Error ? err.message : String(err)}`);
    }
  };

  const handleSavePeekToBrain = async () => {
    const latest = [...peekTurns].reverse().find((t) => t.answer.trim());
    if (!latest || peekSending) return;
    try {
      const scope = mountedProject ? `project:${mountedProject}` : "global";
      const statement = latest.question ? `${latest.question} -> ${latest.answer.trim()}` : latest.answer.trim();
      await apiFetch("/api/v1/brain/retain", {
        method: "POST",
        body: JSON.stringify({ scope, statement, confidence: 0.9, source: "side-peek" }),
      });
      closePeek();
      showToast("Saved to Brain");
    } catch (err) {
      showToast(`Save failed: ${err instanceof Error ? err.message : String(err)}`);
    }
  };

  const sendStreamPrompt = async (promptOverride?: string) => {
    const text = (promptOverride !== undefined ? promptOverride : composer).trim();
    const attachmentsToSend = promptOverride !== undefined ? [] : pendingAttachments;
    if ((!text && attachmentsToSend.length === 0) || sending) return;
    if (promptOverride === undefined) {
      prevComposerRef.current = "";
      setComposer("");
      setPendingAttachments([]);
    }
    dismissGhost();
    const effectiveText = text || "Please inspect the attached file(s).";
    if (attachmentsToSend.length === 0 && (forkMode || effectiveText.startsWith("? ") || effectiveText === "?")) {
      setForkMode(false);
      const q = effectiveText.replace(/^\?\s*/, "").trim();
      if (q) {
        await askInPeek(q);
      } else {
        setPeekOpen(true);
        setTimeout(() => peekInputRef.current?.focus(), 30);
      }
      return;
    }
    const isFork = false;
    const cleanText = effectiveText;
    const replyId = `rep-${Date.now()}`;
    setMessages((prev) => [
      ...prev,
      {
        id: `tmp-${Date.now()}`,
        role: "user",
        text: cleanText,
        project_id: mountedProject,
        fork: isFork,
        attachments: attachmentsToSend.length > 0 ? attachmentsToSend : undefined,
      },
      { id: replyId, role: "assistant", text: "", model: status?.foreground_model, project_id: mountedProject, fork: isFork, streaming: true, started_at: Date.now() },
    ]);
    setSending(true);
    const ac = new AbortController();
    streamAbortRef.current = ac;
    try {
      const token = getSavedToken();
      const headers: Record<string, string> = {
        "Content-Type": "application/json",
        Accept: "text/event-stream",
      };
      if (token) headers.Authorization = `Bearer ${token}`;
      const resp = await fetch("/api/v1/stream/chat", {
        method: "POST",
        signal: ac.signal,
        headers,
        credentials: "same-origin",
        body: JSON.stringify({
          project_id: mountedProject,
          message: cleanText,
          fork: isFork,
          stream: true,
          attachments: attachmentsToSend.map((a) => a.id),
        }),
      });
      if (!resp.ok || !resp.body) {
        throw new Error((await resp.text()) || `HTTP ${resp.status}`);
      }
      const reader = resp.body.getReader();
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
          if (line.startsWith("event:")) {
            curEvent = line.slice(6).trim();
            continue;
          }
          if (!line.startsWith("data:")) continue;
          const payloadStr = line.slice(5).trim();
          if (!payloadStr) continue;
          try {
            const p = JSON.parse(payloadStr) as Record<string, unknown>;
            if (curEvent === "start") {
              setMessages((prev) =>
                prev.map((m) =>
                  m.id === replyId
                    ? {
                        ...m,
                        work_role: String(p.role || m.work_role || ""),
                        model: String(p.model || m.model || ""),
                        route_reason: String(p.route_reason || m.route_reason || ""),
                        quota_warning: String(p.quota_warning || m.quota_warning || ""),
                      }
                    : m
                )
              );
            } else if (curEvent === "delta") {
              setMessages((prev) =>
                prev.map((m) =>
                  m.id === replyId
                    ? {
                        ...m,
                        text: m.text + String(p.text || ""),
                        ttft_ms: (p.ttft_ms as number) || m.ttft_ms,
                        tokens_per_sec: (p.tok_per_sec as number) || m.tokens_per_sec,
                      }
                    : m
                )
              );
            } else if (curEvent === "done") {
              setMessages((prev) =>
                prev.map((m) =>
                  m.id === replyId
                    ? {
                        ...m,
                        text: String(p.text || m.text),
                        work_role: String(p.role || m.work_role || ""),
                        model: String(p.model || m.model || ""),
                        route_reason: String(p.route_reason || m.route_reason || ""),
                        quota_warning: String(p.quota_warning || m.quota_warning || ""),
                        input_tokens: p.input_tokens as number | undefined,
                        cached_tokens: p.cached_tokens as number | undefined,
                        output_tokens: p.output_tokens as number | undefined,
                        cost_usd: p.cost_usd as number | undefined,
                        ttft_ms: p.ttft_ms as number | undefined,
                        duration_ms: p.duration_ms as number | undefined,
                        tokens_per_sec: p.tokens_per_sec as number | undefined,
                        tool_traces: p.tool_traces as ToolTrace[] | undefined,
                        streaming: false,
                      }
                    : m
                )
              );
            } else if (curEvent === "error") {
              setMessages((prev) =>
                prev.map((m) =>
                  m.id === replyId ? { ...m, text: `Error: ${String(p.error || "unknown error")}`, streaming: false } : m
                )
              );
            }
          } catch {
            // ignore malformed chunk
          }
        }
      }
      if (isFork) setForkMode(false);
    } catch (err) {
      setMessages((prev) =>
        prev.map((m) =>
          m.id === replyId
            ? { ...m, text: `Error: ${err instanceof Error ? err.message : String(err)}`, streaming: false }
            : m
        )
      );
    } finally {
      streamAbortRef.current = null;
      setSending(false);
    }
  };

  const handleSendChat = async (e: React.FormEvent) => {
    e.preventDefault();
    await sendStreamPrompt();
  };

  const handleRunCompare = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!comparePrompt.trim() || compareBusy) return;
    setCompareBusy(true);
    setCompareResult(null);
    setRaceOutcome(null);
    setCompareVoted("");
    try {
      if (compareMode === "race") {
        const pid = raceProjectId || mountedProject || projects[0]?.id || "spark-race";
        const res = await apiFetch<{ winner_model?: string; winner_run_id?: string; card_id?: string; duration_ms_a?: number; duration_ms_b?: number }>(
          "/api/v1/runs/race",
          {
            method: "POST",
            body: JSON.stringify({
              project_id: pid,
              prompt: comparePrompt.trim(),
              model_a: compareModelA,
              model_b: compareModelB,
            }),
          }
        );
        setRaceOutcome(res);
        showToast(`Race winner: ${(res.winner_model || "").split("/").pop() || "done"}`);
        await refreshAll();
      } else {
        const res = await apiFetch<CompareResponse>("/api/v1/stream/compare", {
          method: "POST",
          body: JSON.stringify({
            project_id: mountedProject,
            message: comparePrompt.trim(),
            model_a: compareModelA,
            model_b: compareModelB,
          }),
        });
        setCompareResult(res);
      }
    } finally {
      setCompareBusy(false);
    }
  };

  const handleVoteCompare = async (winner: "champion" | "challenger" | "tie") => {
    if (!compareResult) return;
    await apiFetch("/api/v1/evaluations", {
      method: "POST",
      body: JSON.stringify({
        project_id: mountedProject || "global",
        category: "stream-compare",
        champion_run_id: compareResult.a.model,
        challenger_run_id: compareResult.b.model,
        champion_sensors_ok: !compareResult.a.error,
        challenger_sensors_ok: !compareResult.b.error,
        human_winner: winner,
        notes: compareResult.prompt.slice(0, 140),
      }),
    });
    if (winner === "champion" || winner === "challenger") {
      const winModel = winner === "champion" ? compareResult.a.model : compareResult.b.model;
      await apiFetch("/api/v1/compare/vote", {
        method: "POST",
        body: JSON.stringify({ role: "chat", model: winModel }),
      });
    }
    setCompareVoted(winner);
  };

  const handleUndoLastTurn = async (retryAfter = false) => {
    if (sending) return;
    const lastUser = [...messages].reverse().find((m) => m.role === "user")?.text || "";
    if (!lastUser && messages.length === 0) return;
    try {
      await apiFetch("/api/v1/stream/undo", {
        method: "POST",
        body: JSON.stringify({ session_id: "default", project_id: mountedProject }),
      });
      await refreshAll();
      dismissGhost();
      if (retryAfter && lastUser) {
        showToast("Retrying last turn");
        await sendStreamPrompt(lastUser);
      } else if (lastUser) {
        prevComposerRef.current = lastUser;
        setComposer(lastUser);
        showToast("Undid last turn");
        setTimeout(() => {
          const el = composerInputRef.current;
          if (el) {
            el.focus();
            el.setSelectionRange(lastUser.length, lastUser.length);
          }
        }, 30);
      } else {
        showToast("Undid last turn");
      }
    } catch (err) {
      console.error("undo last turn error:", err);
    }
  };
  undoRetryRef.current = handleUndoLastTurn;

  const handleAuditCard = async (taskId: string) => {
    setAuditingId(taskId);
    try {
      await apiFetch(`/api/v1/inbox/${encodeURIComponent(taskId)}/audit`, { method: "POST", body: JSON.stringify({}) });
      await refreshAll();
    } finally {
      setAuditingId("");
    }
  };

  const handleShipCard = async (taskId: string) => {
    setShippingId(taskId);
    try {
      const res = await apiFetch<{ ship?: { pr_url?: string; pr_number?: number; dry_run?: boolean; message?: string } }>(
        `/api/v1/inbox/${encodeURIComponent(taskId)}/ship`,
        { method: "POST", body: JSON.stringify({}) }
      );
      if (res.ship?.pr_url) {
        setShipBanner((prev) => ({ ...prev, [taskId]: `Opened PR #${res.ship?.pr_number}: ${res.ship?.pr_url}` }));
      } else if (res.ship?.message) {
        setShipBanner((prev) => ({ ...prev, [taskId]: res.ship?.message || "Secret scan passed." }));
      }
      await refreshAll();
    } catch (err) {
      setShipBanner((prev) => ({ ...prev, [taskId]: String(err) }));
    } finally {
      setShippingId("");
    }
  };

  const openStepRail = async (run: RunItem) => {
    setInspectedRun(run);
    setInspectedSteps([]);
    setInspectedSteers([]);
    try {
      const res = await apiFetch<{ steps: RunStep[]; steers: RunSteer[] }>(
        `/api/v1/runs/${encodeURIComponent(run.id)}/steps`
      );
      setInspectedSteps(res.steps || []);
      setInspectedSteers(res.steers || []);
    } catch (err) {
      console.error("load run steps error:", err);
    }
  };

  const handleSteerRun = async (runId: string, message: string) => {
    await apiFetch(`/api/v1/runs/${encodeURIComponent(runId)}/steer`, {
      method: "POST",
      body: JSON.stringify({ message }),
    });
    if (inspectedRun && inspectedRun.id === runId) {
      const res = await apiFetch<{ steps: RunStep[]; steers: RunSteer[] }>(
        `/api/v1/runs/${encodeURIComponent(runId)}/steps`
      );
      setInspectedSteps(res.steps || []);
      setInspectedSteers(res.steers || []);
    }
    await refreshAll();
  };

  const handleCancelRun = async (runId: string) => {
    await apiFetch(`/api/v1/runs/${encodeURIComponent(runId)}/cancel`, {
      method: "POST",
      body: JSON.stringify({ reason: "cancelled from PWA" }),
    });
    if (inspectedRun && inspectedRun.id === runId) {
      setInspectedRun({ ...inspectedRun, status: "cancelled" });
    }
    await refreshAll();
  };

  const handleBrainRecall = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!recallQuery.trim()) {
      await loadClaims();
      return;
    }
    const res = await apiFetch<{ claims: ClaimItem[] }>("/api/v1/brain/recall", {
      method: "POST",
      body: JSON.stringify({ query: recallQuery.trim(), limit: 15 }),
    });
    setClaims(res.claims || []);
  };

  const handleBrainRetain = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!newClaimText.trim()) return;
    const scope =
      brainProjectFilter && brainProjectFilter !== ""
        ? brainProjectFilter
        : mountedProject
        ? `project:${mountedProject}`
        : "global";
    await apiFetch("/api/v1/brain/retain", {
      method: "POST",
      body: JSON.stringify({
        scope,
        layer: newClaimLayer,
        statement: newClaimText.trim(),
        confidence: 0.95,
      }),
    });
    setNewClaimText("");
    setBrainAddOpen(false);
    await loadClaims();
    showToast("Saved memory");
  };

  const handlePruneClaim = async (id: string) => {
    await apiFetch(`/api/v1/brain/claims/${encodeURIComponent(id)}/status`, {
      method: "POST",
      body: JSON.stringify({ status: "superseded" }),
    });
    await loadClaims();
  };

  const handleDecide = async (taskId: string, choice: string) => {
    setBusyId(taskId);
    try {
      await apiFetch(`/api/v1/inbox/${taskId}/decide`, {
        method: "POST",
        body: JSON.stringify({ choice }),
      });
      await refreshAll();
    } finally {
      setBusyId("");
    }
  };

  const handleCreateSpark = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!sparkIdea.trim()) return;
    setBusyId("spark");
    try {
      await apiFetch("/api/v1/sparks", {
        method: "POST",
        body: JSON.stringify({
          title: sparkTitle.trim(),
          idea: sparkIdea.trim(),
          auto_build: sparkAutoBuild,
        }),
      });
      setSparkTitle("");
      setSparkIdea("");
      setSparkAutoBuild(false);
      setSparkModalOpen(false);
      setView("inbox");
      await refreshAll();
    } finally {
      setBusyId("");
    }
  };

  const handleSelectModel = async (model: string) => {
    await apiFetch("/api/v1/tanks/select", {
      method: "POST",
      body: JSON.stringify({ model }),
    });
    await refreshAll();
  };

  const handleRefreshQuotas = async () => {
    if (refreshingQuotas) return;
    setRefreshingQuotas(true);
    try {
      await apiFetch("/api/v1/tanks/refresh", { method: "POST" });
      await refreshAll();
    } catch (err) {
      console.error("refresh quotas error:", err);
    } finally {
      setRefreshingQuotas(false);
    }
  };

  const openProjectDetail = async (id: string) => {
    const detail = await apiFetch<ProjectDetail>(`/api/v1/projects/${encodeURIComponent(id)}`);
    setSelectedProject(detail);
    setWakeInput(detail.project.wake_condition || "");
    setNewRepoAlias("");
    setNewRepoUrl("");
    setNewRepoBranch("main");
    setSplitId("");
    setSplitName("");
    setProjectAddRepoOpen(false);
    setProjectWakeOpen(Boolean(detail.project.wake_condition));
    setProjectManageOpen(false);
  };

  const handleSaveWakeCondition = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!selectedProject || projectActionBusy) return;
    setProjectActionBusy(true);
    try {
      const pid = selectedProject.project.id;
      const stage = wakeInput.trim() ? "parked" : selectedProject.project.stage;
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/stage`, {
        method: "POST",
        body: JSON.stringify({ stage, wake_condition: wakeInput.trim() }),
      });
      await openProjectDetail(pid);
      await refreshAll();
      showToast(wakeInput.trim() ? `Parked with wake: ${wakeInput.trim()}` : "Cleared wake condition");
    } finally {
      setProjectActionBusy(false);
    }
  };

  const handleAddProjectRepo = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!selectedProject || !newRepoUrl.trim() || projectActionBusy) return;
    setProjectActionBusy(true);
    try {
      const pid = selectedProject.project.id;
      const existing = selectedProject.project.manifest?.repos || [];
      const name = newRepoAlias.trim() || newRepoUrl.trim().split("/").pop()?.replace(/\.git$/, "") || `repo-${existing.length + 1}`;
      const next = [...existing, { name, url: newRepoUrl.trim(), default_branch: newRepoBranch.trim() || "main" }];
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/repos`, {
        method: "PUT",
        body: JSON.stringify({ repos: next }),
      });
      await openProjectDetail(pid);
      await refreshAll();
      showToast(`Added repo ${name}`);
    } finally {
      setProjectActionBusy(false);
    }
  };

  const handleRemoveProjectRepo = async (repoName: string) => {
    if (!selectedProject || projectActionBusy) return;
    setProjectActionBusy(true);
    try {
      const pid = selectedProject.project.id;
      const existing = selectedProject.project.manifest?.repos || [];
      const next = existing.filter((r) => r.name !== repoName);
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/repos`, {
        method: "PUT",
        body: JSON.stringify({ repos: next }),
      });
      await openProjectDetail(pid);
      await refreshAll();
      showToast(`Removed repo ${repoName}`);
    } finally {
      setProjectActionBusy(false);
    }
  };

  const handleSplitProject = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!selectedProject || !splitId.trim() || projectActionBusy) return;
    setProjectActionBusy(true);
    try {
      const pid = selectedProject.project.id;
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/split`, {
        method: "POST",
        body: JSON.stringify({
          new_id: splitId.trim(),
          new_name: splitName.trim() || splitId.trim(),
        }),
      });
      await openProjectDetail(splitId.trim());
      await refreshAll();
      showToast(`Split into ${splitId.trim()}`);
    } finally {
      setProjectActionBusy(false);
    }
  };

  const stageGroups = useMemo(() => {
    const waitingProjectIds = new Set(inbox.map((c) => c.project_id));
    return {
      active: projects.filter((p) => ["shaping", "building", "shipping"].includes(p.stage)),
      waiting: projects.filter((p) => waitingProjectIds.has(p.id)),
      autopilot: projects.filter((p) => p.stage === "maintaining"),
      parked: projects.filter((p) => ["spark", "parked", "archived"].includes(p.stage)),
    };
  }, [projects, inbox]);

  const distinctModels = useMemo(() => {
    const set = new Set<string>();
    if (status?.foreground_model) set.add(status.foreground_model);
    for (const t of status?.tanks || []) {
      if (t.enabled) set.add(t.logical_model);
    }
    return Array.from(set);
  }, [status]);

  useEffect(() => {
    if (distinctModels.length === 0) return;
    setCompareModelA((cur) => (cur && distinctModels.includes(cur) ? cur : distinctModels[0]));
    setCompareModelB((cur) =>
      cur && distinctModels.includes(cur) ? cur : distinctModels[1] || distinctModels[0]
    );
  }, [distinctModels]);

  const groupedModelOptions = useMemo(
    () => buildGroupedModelOptions(distinctModels, status?.tanks),
    [distinctModels, status?.tanks]
  );

  const headerProjectOptions = useMemo(
    () => [
      { value: "", label: "global", title: "Global stream" },
      ...projects.map((p) => ({
        value: p.id,
        label: `/in ${p.id}`,
        sublabel: p.name !== p.id ? p.name : undefined,
        title: `${p.id} (${p.name})`,
      })),
    ],
    [projects]
  );

  const raceProjectOptions = useMemo(
    () =>
      projects.map((p) => ({
        value: p.id,
        label: p.id,
        sublabel: p.name !== p.id ? p.name : undefined,
        title: `${p.id} (${p.name})`,
      })),
    [projects]
  );

  const brainScopeOptions = useMemo(() => {
    const seen = new Set<string>();
    const opts: Array<{ value: string; label: string; sublabel?: string; title?: string }> = [
      { value: "", label: "All scopes", title: "Show memories across all scopes" },
      { value: "global", label: "global", title: "Global memories" },
    ];
    seen.add("global");
    for (const p of projects) {
      const sc = `project:${p.id}`;
      if (!seen.has(sc)) {
        seen.add(sc);
        opts.push({ value: sc, label: p.id, sublabel: sc, title: `${p.name} (${sc})` });
      }
    }
    for (const c of claims) {
      if (c.scope && !seen.has(c.scope)) {
        seen.add(c.scope);
        opts.push({
          value: c.scope,
          label: c.scope.replace(/^project:/, ""),
          sublabel: c.scope,
          title: c.scope,
        });
      }
    }
    return opts;
  }, [projects, claims]);

  const relatedClaimsMap = useMemo(() => computeRelatedClaims(claims), [claims]);

  const filteredClaims = useMemo(() => {
    return claims.filter((c) => {
      if (brainProjectFilter && c.scope !== brainProjectFilter) return false;
      if (brainLayerFilter !== "all") {
        const norm = c.layer.toLowerCase();
        if (brainLayerFilter === "fact") {
          if (norm !== "world_fact" && norm !== "fact") return false;
        } else if (norm !== brainLayerFilter) {
          return false;
        }
      }
      return true;
    });
  }, [claims, brainProjectFilter, brainLayerFilter]);

  const commandActions = useMemo(() => {
    const items: Array<{ label: string; group: string; run: () => void }> = [
      { label: "Go to Inbox (1)", group: "Navigation", run: () => setView("inbox") },
      { label: "Go to Stream (2)", group: "Navigation", run: () => setView("stream") },
      { label: "Go to Projects (3)", group: "Navigation", run: () => setView("projects") },
      { label: "Keyboard Shortcuts (?)", group: "Help", run: () => setShortcutsOpen(true) },
      { label: "Capture New Spark (n)", group: "Actions", run: () => setSparkModalOpen(true) },
      { label: "Compare Two Models Side by Side", group: "Actions", run: () => setCompareOpen(true) },
      { label: "Open Brain Inspector", group: "Actions", run: () => setBrainDrawerOpen(true) },
      { label: "Open 5-Role Policy & Scoreboard", group: "Actions", run: () => setPolicyDrawerOpen(true) },
      { label: "Open Quotas, Workers and Subscription CLIs", group: "Actions", run: () => setDrawerRunsOpen(true) },
      { label: "Refresh Subscription and Flat-Rate Quotas", group: "Actions", run: () => void handleRefreshQuotas() },
      { label: "Toggle Light / Dark Theme", group: "Actions", run: () => setDark((d) => !d) },
      { label: `Toggle Autocomplete (${autocompleteEnabled ? "on" : "off"})`, group: "Actions", run: () => toggleAutocomplete() },
      {
        label: "Refresh project memory",
        group: "Brain",
        run: () => void apiFetch("/api/v1/brain/reflect", { method: "POST", body: JSON.stringify({ project_id: mountedProject }) }),
      },
      ...distinctModels.map((m) => ({
        label: `Switch Foreground Model -> ${m}`,
        group: "Models",
        run: () => void handleSelectModel(m),
      })),
    ];
    const q = cmdQuery.trim().toLowerCase();
    if (!q) return items;
    return items.filter((i) => i.label.toLowerCase().includes(q) || i.group.toLowerCase().includes(q));
  }, [autocompleteEnabled, cmdQuery, distinctModels, mountedProject, toggleAutocomplete]);

  if (auth && !auth.authenticated) {
    return (
      <div className="relative min-h-dvh flex items-center justify-center p-6 bg-[#07080b] text-[#f4f4f6] overflow-hidden">
        <img
          src="/hero-backdrop.jpg"
          alt=""
          aria-hidden="true"
          className="absolute inset-0 w-full h-full object-cover object-center opacity-55 select-none pointer-events-none"
        />
        <div
          aria-hidden="true"
          className="absolute inset-0 bg-gradient-to-b from-[#07080b]/80 via-[#07080b]/60 to-[#07080b]/92 pointer-events-none"
        />
        <div className="relative z-10 w-full max-w-sm rounded-xl border border-white/10 bg-[#111319]/90 backdrop-blur-md p-7 shadow-2xl">
          <div className="flex items-center gap-3 mb-6">
            <img src="/icon.svg" alt="Pantheon" className="w-9 h-9" />
            <div>
              <h1 className="font-display text-lg font-semibold tracking-tight text-[#f4f4f6]">Pantheon</h1>
              <SignInMotif />
            </div>
          </div>

          {auth.mode === "oidc" && (
            <a
              href={auth.login_url}
              className="w-full mb-5 flex items-center justify-center gap-2 bg-[#22d3ee] text-[#061318] cr-chamfer text-sm font-semibold py-2.5 px-4 hover:opacity-90 transition"
            >
              <ShieldCheck className="w-4 h-4" />
              Continue with SSO
            </a>
          )}

          <form onSubmit={handleTokenSignIn} className="space-y-3">
            <label className="block text-xs font-medium text-zinc-400">
              {auth.mode === "oidc" ? "Or sign in with an API token" : "API token"}
            </label>
            <input
              type="password"
              value={tokenInput}
              onChange={(e) => setTokenInput(e.target.value)}
              placeholder="Paste token"
              className="w-full rounded-md border border-white/10 bg-[#0a0b0e]/90 px-3 py-2 text-sm text-[#f4f4f6] placeholder:text-zinc-500 focus:outline-none focus:border-[#22d3ee]"
            />
            {authError && <p className="text-xs text-red-400">{authError}</p>}
            <button
              type="submit"
              className={
                auth.mode === "oidc"
                  ? "w-full rounded-md border border-white/12 py-2 text-sm font-medium text-[#f4f4f6] hover:bg-white/6 transition cursor-pointer"
                  : "w-full bg-[#22d3ee] text-[#061318] cr-chamfer text-sm font-semibold py-2.5 px-4 hover:opacity-90 transition cursor-pointer"
              }
            >
              Sign in with token
            </button>
          </form>
        </div>
      </div>
    );
  }

  const navItems: Array<{ id: View; label: string; keyHint: string; icon: React.ReactNode; badge?: number }> = [
    { id: "inbox", label: "Inbox", keyHint: "1", icon: <InboxIcon className="w-4 h-4" />, badge: inbox.length },
    { id: "stream", label: "Stream", keyHint: "2", icon: <MessageSquare className="w-4 h-4" /> },
    { id: "projects", label: "Projects", keyHint: "3", icon: <FolderKanban className="w-4 h-4" /> },
  ];

  return (
    <div className="h-[100dvh] w-full overflow-hidden flex flex-col md:flex-row bg-[#f7f7f5] dark:bg-[#0a0b0e] text-[#111319] dark:text-[#f4f4f6]">
      {/* Desktop Left Rail */}
      <aside className="hidden md:flex md:w-58 md:flex-col border-r border-[var(--cr-border)] bg-white dark:bg-[#111319] p-3.5 justify-between">
        <div>
          <div className="flex items-center justify-between px-2 py-1.5 mb-3 border-b border-[var(--cr-border)] pb-3">
            <div className="flex items-center gap-2.5">
              <img src="/icon.svg" alt="Pantheon" className="w-6 h-6" />
              <span className="font-display text-sm font-semibold tracking-tight">Pantheon</span>
            </div>
            {!sseConnected && (
              <span className="text-[10px] font-mono text-[#d97706] dark:text-[#f59e0b]">
                Reconnecting
              </span>
            )}
          </div>

          <div className="flex gap-1.5 mb-4">
            <button
              onClick={() => setSparkModalOpen(true)}
              title="Capture Spark (n)"
              className="flex-1 flex items-center justify-center gap-1.5 rounded-md bg-[#0891b2] dark:bg-[#22d3ee] text-white dark:text-[#061318] text-xs font-semibold py-2 px-3 hover:opacity-90 transition cursor-pointer"
            >
              <Sparkles className="w-3.5 h-3.5" />
              Spark
            </button>
            <button
              onClick={() => {
                setCmdOpen(true);
                setTimeout(() => cmdInputRef.current?.focus(), 20);
              }}
              title="Command Palette (Cmd/Ctrl+K)"
              className="rounded-md px-2.5 border border-[var(--cr-border)] text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] transition cursor-pointer"
            >
              <Command className="w-3.5 h-3.5" />
            </button>
            <button
              onClick={() => setShortcutsOpen(true)}
              title="Keyboard Shortcuts (Cmd/Ctrl+/ or ?)"
              className="rounded-md px-2.5 border border-[var(--cr-border)] text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] text-xs font-mono transition cursor-pointer"
            >
              ?
            </button>
          </div>

          <nav className="space-y-0.5">
            {navItems.map((item) => (
              <button
                key={item.id}
                onClick={() => setView(item.id)}
                title={`${item.label} (${item.keyHint})`}
                className={`w-full flex items-center justify-between rounded-r-md px-2.5 py-2 text-sm font-medium border-l-2 transition cursor-pointer ${
                  view === item.id
                    ? "border-[#0891b2] dark:border-[#22d3ee] bg-[#f0f0ed] dark:bg-[#171a22] text-[#111319] dark:text-[#f4f4f6]"
                    : "border-transparent text-[var(--cr-muted)] hover:bg-[var(--cr-elevated)]/60 hover:text-[var(--cr-text)]"
                }`}
              >
                <span className="flex items-center gap-2.5">
                  {item.icon}
                  {item.label}
                </span>
                {item.badge !== undefined && item.badge > 0 && (
                  <span className="rounded-sm text-[11px] font-mono tabular-nums px-1.5 py-0.5 border border-amber-500/35 bg-amber-500/15 text-[#d97706] dark:text-[#f59e0b]">
                    {item.badge}
                  </span>
                )}
              </button>
            ))}
          </nav>

          <div className="mt-5 pt-4 border-t border-zinc-200/70 dark:border-zinc-800/70 space-y-1">
            <button
              onClick={() => setBrainDrawerOpen(true)}
              className="w-full flex items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-xs font-medium text-zinc-600 dark:text-zinc-400 hover:bg-zinc-100/60 dark:hover:bg-zinc-800/40 cursor-pointer"
            >
              <Brain className="w-3.5 h-3.5" /> Brain Inspector
            </button>
            <button
              onClick={() => setCompareOpen(true)}
              className="w-full flex items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-xs font-medium text-zinc-600 dark:text-zinc-400 hover:bg-zinc-100/60 dark:hover:bg-zinc-800/40 cursor-pointer"
            >
              <Scale className="w-3.5 h-3.5" /> Compare Models
            </button>
            <button
              onClick={() => setPolicyDrawerOpen(true)}
              className="w-full flex items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-xs font-medium text-zinc-600 dark:text-zinc-400 hover:bg-zinc-100/60 dark:hover:bg-zinc-800/40 cursor-pointer"
            >
              <SlidersHorizontal className="w-3.5 h-3.5" /> Policy & Scoreboard
            </button>
            <button
              onClick={() => setDrawerRunsOpen(true)}
              className="w-full flex items-center justify-between rounded-lg px-2.5 py-1.5 text-xs font-medium text-zinc-600 dark:text-zinc-400 hover:bg-zinc-100/60 dark:hover:bg-zinc-800/40 cursor-pointer"
            >
              <span className="flex items-center gap-2.5">
                <Activity className="w-3.5 h-3.5" /> Quotas & Workers
              </span>
              {(status?.active_runs || 0) > 0 && (
                <span className="font-mono text-[10px] px-1.5 py-0.5 border border-[var(--cr-border-accent)] bg-[var(--cr-accent-dim)] text-[#0891b2] dark:text-[#22d3ee]">
                  {status?.active_runs}
                </span>
              )}
            </button>
            <div className="w-full flex items-center justify-between rounded-lg px-2.5 py-1.5 text-xs font-medium text-zinc-600 dark:text-zinc-400">
              <span>Inline autocomplete</span>
              <Switch
                checked={autocompleteEnabled}
                onChange={() => toggleAutocomplete()}
                ariaLabel="Toggle inline autocomplete"
              />
            </div>
          </div>
        </div>

        <div className="space-y-2 pt-3 border-t border-[var(--cr-border)]">
          <div className="px-2 text-[11px] text-[var(--cr-muted)] space-y-1">
            {status?.foreground_model && (
              <div className="flex items-center gap-1.5 font-mono truncate">
                <Cpu className="w-3 h-3 shrink-0" />
                <span className="truncate">{status.foreground_model}</span>
              </div>
            )}
            {status?.version && (
              <div className="font-mono text-[10px] text-[var(--cr-muted)]">
                <span>{status.version}</span>
              </div>
            )}
          </div>
          <div className="flex items-center justify-between px-2">
            <span className="text-[10px] font-mono text-[var(--cr-muted)]">Cmd+K</span>
            <button
              onClick={() => setDark((d) => !d)}
              className="cr-press p-1.5 text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] cursor-pointer"
              aria-label="Toggle theme"
            >
              {dark ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />}
            </button>
          </div>
        </div>
      </aside>

      {/* Main Content */}
      <div className="flex-1 flex flex-col min-h-0 h-full overflow-hidden">
        <header className="cr-safe-top shrink-0 border-b border-[var(--cr-border)] bg-[var(--cr-surface)] px-3 sm:px-4">
          <div className="h-12 flex items-center justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0">
              <img src="/icon.svg" alt="Pantheon" className="md:hidden w-5 h-5 shrink-0" />
              <h2 className="font-display text-sm font-semibold capitalize">{view}</h2>
              {view === "stream" && (
                <Select
                  size="sm"
                  value={mountedProject}
                  onChange={setMountedProject}
                  options={headerProjectOptions}
                  className="w-36 sm:w-44"
                  ariaLabel="Mounted project"
                />
              )}
            </div>

            <div className="flex items-center gap-1 sm:gap-2">
              {distinctModels.length > 0 && (
                <>
                  <button
                    type="button"
                    onClick={() => {
                      setCmdOpen(true);
                      setTimeout(() => cmdInputRef.current?.focus(), 20);
                    }}
                    className="sm:hidden cr-press h-8 inline-flex items-center gap-1.5 rounded-md text-[11px] font-mono border border-[var(--cr-border)] bg-[var(--cr-bg)] px-2.5 text-[var(--cr-text)] max-w-36 truncate"
                  >
                    <Cpu className="w-3 h-3 text-[#0891b2] dark:text-[#22d3ee] shrink-0" />
                    <span className="truncate">{shortModelName(status?.foreground_model)}</span>
                  </button>
                  <Select
                    size="sm"
                    align="right"
                    value={status?.foreground_model || ""}
                    onChange={(val) => {
                      void handleSelectModel(val);
                      showToast(`Voice: ${shortModelName(val)}`);
                    }}
                    options={groupedModelOptions}
                    className="hidden sm:block w-52"
                    title={status?.status_line}
                    ariaLabel="Foreground model"
                  />
                </>
              )}
              <button
                type="button"
                onClick={() => setSparkModalOpen(true)}
                className="md:hidden cr-press min-w-[44px] min-h-[44px] inline-flex items-center justify-center text-[#0891b2] dark:text-[#22d3ee] cursor-pointer"
                aria-label="New Spark"
              >
                <Plus className="w-5 h-5" />
              </button>
              <button
                type="button"
                onClick={() => setMobileMenuOpen(true)}
                className="md:hidden cr-press min-w-[44px] min-h-[44px] inline-flex items-center justify-center text-[var(--cr-muted)] hover:text-[var(--cr-text)] cursor-pointer"
                aria-label="Controls and settings"
              >
                <Menu className="w-5 h-5" />
              </button>
              <Button
                variant="secondary"
                size="sm"
                onClick={() => setCompareOpen(true)}
                className="hidden sm:inline-flex"
              >
                <Scale className="w-3.5 h-3.5" /> Compare
              </Button>
              <Button
                variant="ghost"
                size="sm"
                onClick={() => void refreshAll()}
                className="hidden sm:inline-flex px-2"
                title="Refresh"
              >
                <RefreshCw className="w-3.5 h-3.5" />
              </Button>
            </div>
          </div>
        </header>

        <NowRunningBar
          runs={status?.recent_runs || []}
          activeSteps={liveActiveSteps}
          onInspect={(run) => void openStepRail(run)}
          onSteer={handleSteerRun}
          onCancel={handleCancelRun}
        />

        <main className="flex-1 overflow-y-auto pb-20 md:pb-6">
          {/* VIEW 1: INBOX */}
          {view === "inbox" && (
            <div className="cr-view-enter max-w-3xl mx-auto p-4 sm:p-6 space-y-4">
              <div className="flex items-center justify-between">
                <h1 className="font-display text-lg font-semibold tracking-tight">Inbox</h1>
                <Button
                  variant="primary"
                  onClick={() => setSparkModalOpen(true)}
                  className="md:hidden"
                >
                  <Plus className="w-3.5 h-3.5" /> Spark
                </Button>
              </div>

              {inbox.length === 0 ? (
                <div className="border border-dashed border-[var(--cr-border)] p-12 text-center">
                  <CheckCircle2 className="w-8 h-8 mx-auto mb-3 text-[#0891b2] dark:text-[#22d3ee]" />
                  <p className="text-sm font-medium">Inbox zero</p>
                  <p className="text-xs text-[var(--cr-muted)] mt-1">
                    No waiting decisions. Capture a Spark or open Stream.
                  </p>
                </div>
              ) : (
                inbox.map((item, idx) => {
                  const files = extractCardFiles(item.card);
                  const primaryOpt =
                    item.card?.options?.find((o) => o.style === "primary") || item.card?.options?.[0];
                  const secondaryOpt = item.card?.options?.find(
                    (o) => o.key !== primaryOpt?.key && (o.key === "iterate" || o.key === "revise" || o.key === "changes")
                  );
                  const overflowOpts = (item.card?.options || []).filter(
                    (o) => o.key !== primaryOpt?.key && o.key !== secondaryOpt?.key
                  );
                  const menuOpen = openCardMenuId === item.id;
                  const cleanDiffSummary =
                    item.card?.diff_summary && !item.card.diff_summary.includes("isolated ")
                      ? item.card.diff_summary
                      : "";
                  const cleanBody =
                    item.card?.body && !item.card.body.includes("Artifact:") && !item.card.body.startsWith("Files:")
                      ? sanitizeHumanText(item.card.body)
                      : "";

                  return (
                    <article
                      key={item.id}
                      style={{ animationDelay: `${Math.min(idx * 35, 180)}ms` }}
                      onClick={() => setInboxCursor(idx)}
                      className={`cr-card-enter rounded-lg border bg-[var(--cr-surface)] p-4 sm:p-5 space-y-3.5 transition ${
                        idx === inboxCursor
                          ? "border-[#0891b2] dark:border-[#22d3ee]/60 ring-1 ring-cyan-500/20"
                          : "border-[var(--cr-border)]"
                      }`}
                    >
                      <div className="flex items-start justify-between gap-3">
                        <div className="space-y-1">
                          <div className="flex items-center gap-2 flex-wrap">
                            <span className="text-[11px] font-mono px-2 py-0.5 rounded-sm bg-cyan-500/10 text-[#0891b2] dark:text-[#22d3ee]">
                              {item.project_id}
                            </span>
                            {(item.card?.role || item.card?.model) && (
                              <span className="text-[11px] font-mono px-2 py-0.5 rounded-sm bg-[var(--cr-bg)] border border-[var(--cr-border)] text-[var(--cr-muted)]">
                                {formatRouteBadge(item.card.role, item.card.model, item.card.route_reason)}
                              </span>
                            )}
                          </div>
                          <h3 className="text-sm font-semibold">{item.title}</h3>
                        </div>
                        <span className="text-[11px] text-[var(--cr-muted)] font-mono shrink-0">
                          {formatRelativeTime(item.created_at)}
                        </span>
                      </div>

                      {item.card?.summary && (
                        <p className="text-sm text-[var(--cr-text)]/85 leading-relaxed">
                          {sanitizeHumanText(item.card.summary)}
                        </p>
                      )}

                      {cleanDiffSummary && (
                        <div className="text-xs font-mono text-[var(--cr-muted)] bg-[var(--cr-bg)] rounded-md px-3 py-1.5 border border-[var(--cr-border)]">
                          {cleanDiffSummary}
                        </div>
                      )}

                      {cleanBody && (
                        <pre className="text-xs font-mono whitespace-pre-wrap rounded-md bg-[var(--cr-bg)] border border-[var(--cr-border)] p-3 text-[var(--cr-text)]/85 max-h-48 overflow-y-auto">
                          {cleanBody}
                        </pre>
                      )}

                      {(files.length > 0 || (item.card?.sensors && item.card.sensors.length > 0)) && (
                        <div className="flex flex-wrap items-center gap-1.5">
                          {(item.card?.sensors || []).map((s) => (
                            <span
                              key={s.name}
                              className={`inline-flex items-center gap-1.5 text-xs font-mono px-2 py-1 rounded-sm border ${
                                s.passed
                                  ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                                  : "border-red-500/30 bg-red-500/10 text-red-700 dark:text-red-300"
                              }`}
                            >
                              {s.passed ? <CheckCircle2 className="w-3.5 h-3.5" /> : <XCircle className="w-3.5 h-3.5" />}
                              {s.name} · {formatHumanDuration(s.duration_ms)}
                            </span>
                          ))}
                          {files.map((fname) =>
                            item.card?.artifact_id ? (
                              <button
                                key={fname}
                                type="button"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void openArtifactInspector(item.card!.artifact_id!, fname);
                                }}
                                className="cr-press inline-flex items-center gap-1 text-xs font-mono px-2 py-1 rounded-sm border border-[var(--cr-border)] bg-[var(--cr-bg)] text-[var(--cr-text)] hover:border-[var(--cr-border-accent)] transition cursor-pointer"
                              >
                                <FileText className="w-3 h-3 text-[#0891b2] dark:text-[#22d3ee]" />
                                {fname}
                              </button>
                            ) : (
                              <span
                                key={fname}
                                className="inline-flex items-center gap-1 text-xs font-mono px-2 py-1 rounded-sm border border-[var(--cr-border)] bg-[var(--cr-bg)] text-[var(--cr-muted)]"
                              >
                                <FileText className="w-3 h-3" />
                                {fname}
                              </span>
                            )
                          )}
                        </div>
                      )}

                      {item.card?.artifacts && item.card.artifacts.length > 0 && (
                        <div className="flex flex-wrap gap-1.5">
                          {item.card.artifacts.map((art) => (
                            <a
                              key={art.id}
                              href={artifactDownloadUrl(art.download_url || art.id)}
                              download={art.filename}
                              className="inline-flex items-center gap-1.5 text-xs font-mono px-2 py-1 rounded-sm border border-[var(--cr-border)] bg-[var(--cr-bg)] hover:border-[var(--cr-border-accent)] transition"
                            >
                              <Download className="w-3.5 h-3.5 text-[#0891b2] dark:text-[#22d3ee]" />
                              <span>{art.filename}</span>
                              <span className="text-[var(--cr-muted)]">({formatFileSize(art.size_bytes)})</span>
                            </a>
                          ))}
                        </div>
                      )}

                      {item.card?.audit && (
                        <div
                          className={`rounded-md border p-3 text-xs space-y-1.5 ${
                            item.card.audit.clean
                              ? "border-emerald-500/30 bg-emerald-500/5"
                              : "border-amber-500/35 bg-amber-500/8"
                          }`}
                        >
                          <div className="flex items-center justify-between gap-2 font-mono text-[10px]">
                            <span
                              className={
                                item.card.audit.clean
                                  ? "text-emerald-600 dark:text-emerald-400 font-semibold"
                                  : "text-amber-600 dark:text-amber-400 font-semibold"
                              }
                            >
                              {item.card.audit.clean
                                ? "AUDIT CLEAN (0 blockers)"
                                : `AUDIT BLOCKERS (${item.card.audit.blockers?.length || 0})`}
                            </span>
                            <span className="text-[var(--cr-muted)]">
                              {formatRouteBadge(item.card.audit.role, item.card.audit.model, item.card.audit.route_reason)}
                            </span>
                          </div>
                          <p className="text-[var(--cr-text)]/85">{item.card.audit.summary}</p>
                          {item.card.audit.blockers && item.card.audit.blockers.length > 0 && (
                            <ul className="list-disc pl-4 space-y-0.5 text-amber-700 dark:text-amber-300">
                              {item.card.audit.blockers.map((b, bi) => (
                                <li key={bi}>{b}</li>
                              ))}
                            </ul>
                          )}
                        </div>
                      )}

                      {item.card?.pr_url && (
                        <div className="rounded-md border border-[var(--cr-border-accent)] bg-[var(--cr-accent-dim)] px-3 py-2 text-xs flex items-center justify-between gap-2">
                          <span className="font-mono text-[#0891b2] dark:text-[#22d3ee]">
                            Shipped PR #{item.card.pr_number} ({item.card.ship_branch})
                          </span>
                          <a
                            href={item.card.pr_url}
                            target="_blank"
                            rel="noreferrer"
                            className="font-mono underline text-[#0891b2] dark:text-[#22d3ee]"
                          >
                            Open PR
                          </a>
                        </div>
                      )}
                      {shipBanner[item.id] && !item.card?.pr_url && (
                        <div className="rounded-md border border-[var(--cr-border)] bg-[var(--cr-bg)] px-3 py-2 text-xs font-mono text-[var(--cr-muted)]">
                          {shipBanner[item.id]}
                        </div>
                      )}

                      {item.card?.options && item.card.options.length > 0 && (
                        <div className="relative flex items-center gap-2 pt-1">
                          {primaryOpt && (
                            <Button
                              variant="primary"
                              disabled={busyId === item.id}
                              onClick={(e) => {
                                e.stopPropagation();
                                void handleDecide(item.id, primaryOpt.key);
                              }}
                            >
                              {primaryOpt.label}
                            </Button>
                          )}
                          {secondaryOpt && (
                            <button
                              type="button"
                              disabled={busyId === item.id}
                              onClick={(e) => {
                                e.stopPropagation();
                                void handleDecide(item.id, secondaryOpt.key);
                              }}
                              className="cr-press min-h-[36px] text-xs font-medium px-3 py-1.5 rounded-md border border-[var(--cr-border)] hover:bg-[var(--cr-elevated)] transition cursor-pointer disabled:opacity-50"
                            >
                              {secondaryOpt.label}
                            </button>
                          )}
                          {item.card.artifact_id && (
                            <button
                              type="button"
                              onClick={(e) => {
                                e.stopPropagation();
                                void openArtifactInspector(item.card!.artifact_id!);
                              }}
                              className="cr-press min-h-[36px] inline-flex items-center gap-1.5 text-xs font-medium px-3 py-1.5 rounded-md border border-[var(--cr-border)] hover:bg-[var(--cr-elevated)] transition cursor-pointer"
                            >
                              <Code2 className="w-3.5 h-3.5 text-[#0891b2] dark:text-[#22d3ee]" />
                              Inspect
                            </button>
                          )}

                          <div className="relative ml-auto">
                            <button
                              type="button"
                              aria-label="More actions"
                              onClick={(e) => {
                                e.stopPropagation();
                                setOpenCardMenuId(menuOpen ? "" : item.id);
                              }}
                              className="cr-press min-w-[36px] min-h-[36px] inline-flex items-center justify-center rounded-md border border-[var(--cr-border)] text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] transition cursor-pointer"
                            >
                              <MoreHorizontal className="w-4 h-4" />
                            </button>
                            {menuOpen && (
                              <div
                                onClick={(e) => e.stopPropagation()}
                                className="absolute right-0 bottom-11 z-30 w-48 rounded-lg border border-[var(--cr-border)] bg-[var(--cr-surface)] shadow-xl py-1 text-xs"
                              >
                                {item.card.artifact_id && !item.card.pr_url && (
                                  <button
                                    type="button"
                                    disabled={shippingId === item.id}
                                    onClick={() => {
                                      setOpenCardMenuId("");
                                      void handleShipCard(item.id);
                                    }}
                                    className="w-full px-3 py-2 flex items-center gap-2 text-left hover:bg-[var(--cr-elevated)] cursor-pointer disabled:opacity-50"
                                  >
                                    <GitBranch className="w-3.5 h-3.5 text-[var(--cr-muted)]" />
                                    {shippingId === item.id ? "Shipping" : "Ship PR"}
                                  </button>
                                )}
                                <button
                                  type="button"
                                  disabled={auditingId === item.id}
                                  onClick={() => {
                                    setOpenCardMenuId("");
                                    void handleAuditCard(item.id);
                                  }}
                                  className="w-full px-3 py-2 flex items-center gap-2 text-left hover:bg-[var(--cr-elevated)] cursor-pointer disabled:opacity-50"
                                >
                                  <ShieldCheck className="w-3.5 h-3.5 text-[var(--cr-muted)]" />
                                  {auditingId === item.id ? "Auditing" : item.card.audit ? "Re-run Audit" : "Run Audit"}
                                </button>
                                {item.card.run_id && item.card.artifact_id && (
                                  <a
                                    href={`/preview/${encodeURIComponent(item.card.run_id)}/`}
                                    target="_blank"
                                    rel="noreferrer"
                                    onClick={() => setOpenCardMenuId("")}
                                    className="w-full px-3 py-2 flex items-center gap-2 text-left hover:bg-[var(--cr-elevated)]"
                                  >
                                    <Play className="w-3.5 h-3.5 text-[var(--cr-muted)]" />
                                    Preview
                                  </a>
                                )}
                                {item.card.run_id && (
                                  <button
                                    type="button"
                                    onClick={() => {
                                      setOpenCardMenuId("");
                                      const found = (status?.recent_runs || []).find((r) => r.id === item.card?.run_id);
                                      void openStepRail(
                                        found || {
                                          id: item.card!.run_id!,
                                          project_id: item.project_id,
                                          engine: "api",
                                          role: item.card?.role,
                                          model: item.card?.model || "",
                                          route_reason: item.card?.route_reason,
                                          worker_driver: "k8s-job",
                                          status: "succeeded",
                                          steps: 0,
                                          started_at: item.created_at,
                                        }
                                      );
                                    }}
                                    className="w-full px-3 py-2 flex items-center gap-2 text-left hover:bg-[var(--cr-elevated)] cursor-pointer"
                                  >
                                    <Activity className="w-3.5 h-3.5 text-[var(--cr-muted)]" />
                                    Step Rail
                                  </button>
                                )}
                                {overflowOpts.map((opt) => (
                                  <button
                                    key={opt.key}
                                    type="button"
                                    disabled={busyId === item.id}
                                    onClick={() => {
                                      setOpenCardMenuId("");
                                      void handleDecide(item.id, opt.key);
                                    }}
                                    className="w-full px-3 py-2 flex items-center gap-2 text-left text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] border-t border-[var(--cr-border)] cursor-pointer"
                                  >
                                    {opt.label}
                                  </button>
                                ))}
                              </div>
                            )}
                          </div>
                        </div>
                      )}
                    </article>
                  );
                })
              )}
            </div>
          )}

          {/* VIEW 2: STREAM */}
          {view === "stream" && (
            <div
              className="relative max-w-3xl mx-auto h-full flex flex-col px-4 sm:px-6 pt-4"
              onDragOver={(e) => {
                e.preventDefault();
                setDragOverStream(true);
              }}
              onDragLeave={(e) => {
                if (e.currentTarget === e.target) setDragOverStream(false);
              }}
              onDrop={(e) => {
                e.preventDefault();
                setDragOverStream(false);
                if (e.dataTransfer?.files?.length) {
                  void handleUploadFiles(e.dataTransfer.files);
                }
              }}
            >
              {dragOverStream && (
                <div className="fixed inset-0 z-50 bg-cyan-500/12  border-2 border-dashed border-[#0891b2] dark:border-[#22d3ee] flex items-center justify-center pointer-events-none">
                  <div className="rounded-xs bg-white dark:bg-[#111319] px-6 py-4 shadow-xl border border-[#0891b2] dark:border-[#22d3ee]/40 text-center space-y-1">
                    <Paperclip className="w-6 h-6 mx-auto text-[#0891b2] dark:text-[#22d3ee]" />
                    <p className="text-sm font-semibold">Drop files to upload to Pantheon</p>
                    <p className="text-xs text-zinc-500">Attached immediately as downloadable artifacts (up to 50 MiB)</p>
                  </div>
                </div>
              )}
              <div className="flex-1 space-y-4 pb-6">
                {messages.length === 0 && (
                  <div className="py-16 text-center space-y-2">
                    <Terminal className="w-7 h-7 mx-auto text-zinc-400" />
                    <p className="text-sm font-medium">
                      {mountedProject ? `Mounted /in ${mountedProject}` : "Pantheon Stream"}
                    </p>
                    <p className="text-xs text-[var(--cr-muted)] max-w-md mx-auto">
                      Ask a question, drop a file, or press ? for a quick question.
                    </p>
                  </div>
                )}

                {messages.map((m, idx) => {
                  const metaOpen = Boolean(expandedMeta[m.id]);
                  const hasMetaDetails = Boolean(
                    m.input_tokens || m.output_tokens || m.ttft_ms || (m.cost_usd !== undefined && m.cost_usd > 0)
                  );
                  const prevAsst =
                    m.role === "assistant"
                      ? [...messages.slice(0, idx)].reverse().find((x) => x.role === "assistant")
                      : undefined;
                  const wRole = m.work_role || "chat";
                  const isNonDefaultRole = wRole !== "chat";
                  const isFailover = Boolean(
                    m.route_reason &&
                      !m.route_reason.startsWith("pinned") &&
                      m.route_reason !== "explicit" &&
                      m.route_reason !== "project pinned"
                  );
                  const modelChanged = Boolean(prevAsst?.model && m.model && m.model !== prevAsst.model);
                  const roleChanged = Boolean(prevAsst && (prevAsst.work_role || "chat") !== wRole);
                  const showRouteBadge = isNonDefaultRole || isFailover || modelChanged || roleChanged;
                  return (
                    <div key={m.id} className="cr-card-enter flex flex-col items-stretch">
                      <div
                        className={`px-4 py-3 text-sm leading-relaxed border-l-2 ${
                          m.role === "user"
                            ? "border-l-[#111319]/30 dark:border-l-[#f4f4f6]/30 bg-[#f0f0ed]/60 dark:bg-[#111319] text-[#111319] dark:text-[#f4f4f6]"
                            : "border-l-[#0891b2] dark:border-l-[#22d3ee] bg-white dark:bg-[#111319]/60 border-y border-r border-[var(--cr-border)] text-[#111319] dark:text-[#e4e6eb]"
                        }`}
                      >
                        {m.fork && (
                          <div className="text-[10px] font-mono text-[#d97706] dark:text-[#f59e0b] mb-1">
                            ? quick question
                          </div>
                        )}
                        {m.attachments && m.attachments.length > 0 && (
                          <div className="mb-2 flex flex-wrap gap-2">
                            {m.attachments.map((art) => {
                              const isImg = (art.content_type || art.mime_type || "").startsWith("image/");
                              return (
                                <div
                                  key={art.id}
                                  className="border border-[var(--cr-border)] bg-[var(--cr-bg)] p-2 flex items-center gap-2 text-xs"
                                >
                                  {isImg ? (
                                    <img
                                      src={artifactDownloadUrl(art.download_url || art.id, true)}
                                      alt={art.filename}
                                      className="w-10 h-10 object-cover border border-[var(--cr-border)]"
                                    />
                                  ) : (
                                    <FileText className="w-4 h-4 shrink-0 opacity-75" />
                                  )}
                                  <div className="min-w-0">
                                    <div className="font-mono text-[11px] truncate max-w-44">{art.filename}</div>
                                    <div className="font-mono text-[10px] text-[var(--cr-muted)]">{formatFileSize(art.size_bytes)}</div>
                                  </div>
                                  <a
                                    href={artifactDownloadUrl(art.download_url || art.id)}
                                    download={art.filename}
                                    className="cr-press p-2 hover:bg-[var(--cr-elevated)]"
                                    title="Download file"
                                  >
                                    <Download className="w-3.5 h-3.5" />
                                  </a>
                                </div>
                              );
                            })}
                          </div>
                        )}
                        {m.role === "assistant" ? (
                          <Markdown content={m.text} streaming={m.streaming} />
                        ) : (
                          <div className="whitespace-pre-wrap">{m.text}</div>
                        )}
                        {m.role === "assistant" &&
                          (() => {
                            const refs = extractArtifactRefs(m.text);
                            if (refs.length === 0) return null;
                            return (
                              <div className="mt-2.5 pt-2 border-t border-[var(--cr-border)] flex flex-wrap gap-2">
                                {refs.map((refId) => (
                                  <a
                                    key={refId}
                                    href={artifactDownloadUrl(refId)}
                                    download
                                    className="cr-press inline-flex items-center gap-1.5 text-xs font-mono px-3 py-1.5 rounded-md border border-[var(--cr-border-accent)] bg-[var(--cr-accent-dim)] text-[#0891b2] dark:text-[#22d3ee]"
                                  >
                                    <Download className="w-3.5 h-3.5" />
                                    <span>Download artifact</span>
                                  </a>
                                ))}
                              </div>
                            );
                          })()}
                        {m.role === "assistant" && (
                          <LiveActionRail
                            traces={m.tool_traces || []}
                            streaming={m.streaming}
                            startedAt={m.started_at}
                            tokensPerSec={m.tokens_per_sec}
                            durationMs={m.duration_ms}
                          />
                        )}
                      </div>
                      {m.role === "assistant" && !m.streaming && (
                        <div className="flex flex-wrap items-center gap-2 mt-1 px-1 text-[10px] font-mono text-[var(--cr-muted)]">
                          {showRouteBadge && (m.work_role || m.model) && (
                            <button
                              type="button"
                              onClick={() =>
                                hasMetaDetails && setExpandedMeta((prev) => ({ ...prev, [m.id]: !prev[m.id] }))
                              }
                              className={`text-left ${hasMetaDetails ? "hover:text-[var(--cr-text)] cursor-pointer" : ""}`}
                              title={hasMetaDetails ? "Tap to inspect token and latency details" : undefined}
                            >
                              {formatRouteBadge(wRole, m.model, m.route_reason)}
                            </button>
                          )}
                          {m.quota_warning && (
                            <span className="text-[#d97706] dark:text-[#f59e0b]">{m.quota_warning}</span>
                          )}
                          {(m.tokens_per_sec || m.duration_ms) ? (
                            <button
                              type="button"
                              onClick={() =>
                                hasMetaDetails && setExpandedMeta((prev) => ({ ...prev, [m.id]: !prev[m.id] }))
                              }
                              className={`text-left ${hasMetaDetails ? "hover:text-[var(--cr-text)] cursor-pointer" : ""}`}
                              title={hasMetaDetails ? "Tap to inspect token and latency details" : undefined}
                            >
                              {[
                                m.tokens_per_sec && m.tokens_per_sec > 0 ? `${Math.round(m.tokens_per_sec)} tok/s` : "",
                                m.duration_ms && m.duration_ms > 0 ? `${(m.duration_ms / 1000).toFixed(1)}s` : "",
                              ]
                                .filter(Boolean)
                                .join(" · ")}
                            </button>
                          ) : null}
                          {m.role === "assistant" && m.text.trim() && (
                            <button
                              type="button"
                              onClick={() => {
                                void navigator.clipboard?.writeText(m.text);
                                setCopiedMsgId(m.id);
                                setTimeout(() => setCopiedMsgId(""), 1500);
                              }}
                              className="inline-flex items-center gap-1 hover:text-[var(--cr-text)] cursor-pointer"
                              title="Copy response"
                            >
                              {copiedMsgId === m.id ? (
                                <Check className="w-3 h-3 text-[#059669] dark:text-[#34d399]" />
                              ) : (
                                <Copy className="w-3 h-3" />
                              )}
                              <span>{copiedMsgId === m.id ? "Copied" : "Copy"}</span>
                            </button>
                          )}
                          {metaOpen && (
                            <span className="inline-flex items-center gap-2 text-[var(--cr-muted)]">
                              {m.ttft_ms !== undefined && m.ttft_ms > 0 && (
                                <span>{(m.ttft_ms / 1000).toFixed(2)}s TTFT</span>
                              )}
                              {(m.input_tokens || m.output_tokens) ? (
                                <span>
                                  {(m.input_tokens || 0) + (m.output_tokens || 0)} tok
                                  {m.cached_tokens ? ` (${m.cached_tokens} cached)` : ""}
                                </span>
                              ) : null}
                              {m.cost_usd !== undefined && m.cost_usd > 0 && <span>${m.cost_usd.toFixed(4)}</span>}
                            </span>
                          )}
                          {!sending && idx === messages.length - 1 && (
                            <span className="ml-auto inline-flex items-center gap-3">
                              <button
                                onClick={() => void handleUndoLastTurn(false)}
                                title="Undo last turn (Alt+Z)"
                                className="cr-press py-1 text-[var(--cr-muted)] hover:text-[var(--cr-text)] cursor-pointer"
                              >
                                Undo
                              </button>
                              <button
                                onClick={() => void handleUndoLastTurn(true)}
                                title="Retry last turn (Alt+R)"
                                className="cr-press py-1 text-[#0891b2] dark:text-[#22d3ee] hover:underline cursor-pointer"
                              >
                                Retry
                              </button>
                            </span>
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
                <div ref={streamEndRef} />
              </div>

              <div className="sticky bottom-2 md:bottom-4 space-y-2">
                {(pendingAttachments.length > 0 || uploadingFiles) && (
                  <div className="flex flex-wrap items-center gap-2 px-1">
                    {uploadingFiles && (
                      <span className="inline-flex items-center gap-1.5 text-xs font-mono px-2.5 py-1 rounded-xs bg-cyan-500/10 text-[#0891b2] dark:text-[#22d3ee] border border-[#0891b2] dark:border-[#22d3ee]/20">
                        <RefreshCw className="w-3 h-3 animate-spin" /> Uploading
                      </span>
                    )}
                    {pendingAttachments.map((art) => {
                      const isImg = (art.content_type || art.mime_type || "").startsWith("image/");
                      return (
                        <div
                          key={art.id}
                          className="inline-flex items-center gap-2 text-xs font-mono px-2.5 py-1 rounded-xs bg-white dark:bg-[#111319] border border-zinc-200 dark:border-zinc-800 shadow-xs"
                        >
                          {isImg ? (
                            <img
                              src={artifactDownloadUrl(art.download_url || art.id, true)}
                              alt={art.filename}
                              className="w-5 h-5 object-cover rounded"
                            />
                          ) : (
                            <FileText className="w-3.5 h-3.5 text-[#0891b2] dark:text-[#22d3ee]" />
                          )}
                          <span className="truncate max-w-40">{art.filename}</span>
                          <span className="text-[10px] text-zinc-400">{formatFileSize(art.size_bytes)}</span>
                          <button
                            type="button"
                            onClick={() => setPendingAttachments((prev) => prev.filter((x) => x.id !== art.id))}
                            className="text-zinc-400 hover:text-red-500 cursor-pointer"
                            title="Remove attachment"
                          >
                            <X className="w-3 h-3" />
                          </button>
                        </div>
                      );
                    })}
                  </div>
                )}
                <form
                  onSubmit={handleSendChat}
                  className="bg-[var(--cr-surface)] border border-[var(--cr-border)] p-1.5 flex items-center gap-1.5"
                >
                  <input
                    ref={fileInputRef}
                    type="file"
                    multiple
                    className="hidden"
                    onChange={(e) => {
                      if (e.target.files?.length) {
                        void handleUploadFiles(e.target.files);
                        e.target.value = "";
                      }
                    }}
                  />
                  <button
                    type="button"
                    onClick={() => fileInputRef.current?.click()}
                    title="Attach files (or drag and drop / Cmd+V paste)"
                    className="cr-press min-w-[40px] min-h-[40px] inline-flex items-center justify-center text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] cursor-pointer"
                  >
                    <Paperclip className="w-4 h-4" />
                  </button>
                  <button
                    type="button"
                    onClick={() => {
                      setPeekOpen(true);
                      setTimeout(() => peekInputRef.current?.focus(), 30);
                    }}
                    title="Open Ephemeral Side-Peek (? or Alt+F)"
                    className={`cr-press min-w-[36px] min-h-[40px] inline-flex items-center justify-center text-xs font-mono font-semibold cursor-pointer ${
                      peekOpen
                        ? "bg-amber-500/15 text-[#d97706] dark:text-[#f59e0b] border border-amber-500/35"
                        : "text-[var(--cr-muted)] hover:bg-[var(--cr-elevated)]"
                    }`}
                  >
                    ?
                  </button>
                  <div className="relative flex-1 min-w-0 flex items-center">
                    {ghostSuffix && (
                      <div
                        aria-hidden="true"
                        className="pointer-events-none absolute inset-0 flex items-center px-1.5 py-2 text-[16px] sm:text-sm whitespace-pre overflow-hidden select-none"
                      >
                        <span className="invisible">{composer}</span>
                        <span className="text-[var(--cr-muted)] opacity-55 truncate">{ghostSuffix}</span>
                      </div>
                    )}
                    <input
                      ref={composerInputRef}
                      value={composer}
                      onChange={(e) => handleComposerChange(e.target.value)}
                      onKeyDown={handleComposerKeyDown}
                      onPaste={handleComposerPaste}
                      placeholder={
                        forkMode
                          ? "Quick question (not saved to thread)"
                          : mountedProject
                          ? `Message /in ${mountedProject}`
                          : "Message Pantheon"
                      }
                      className="relative z-10 w-full bg-transparent text-[16px] sm:text-sm px-1.5 py-2 focus:outline-none"
                    />
                  </div>
                  {ghostSuffix && !sending && (
                    <button
                      type="button"
                      onMouseDown={(e) => e.preventDefault()}
                      onClick={acceptFullGhost}
                      title="Accept suggestion (Right Arrow or Shift+Tab, Tab for next word)"
                      aria-label="Accept suggestion"
                      className="cr-press shrink-0 h-7 px-2 inline-flex items-center justify-center rounded-sm border border-[var(--cr-border)] bg-[var(--cr-elevated)] text-[11px] font-mono text-[var(--cr-muted)] hover:text-[#0891b2] dark:hover:text-[#22d3ee] cursor-pointer"
                    >
                      →
                    </button>
                  )}
                  {sending ? (
                    <Button
                      variant="danger"
                      onClick={() => {
                        streamAbortRef.current?.abort();
                        showToast("Stopped stream");
                      }}
                      title="Stop streaming"
                      className="min-w-[40px] min-h-[40px] px-0"
                    >
                      <X className="w-4 h-4" />
                    </Button>
                  ) : (
                    <Button
                      type="submit"
                      variant="primary"
                      disabled={!composer.trim() && pendingAttachments.length === 0}
                      className="min-w-[40px] min-h-[40px] px-0"
                    >
                      <ArrowUp className="w-4 h-4" />
                    </Button>
                  )}
                </form>
                {ghostSuffix && !sending && (
                  <div className="hidden sm:flex items-center justify-end px-2 text-[11px] font-mono text-[var(--cr-muted)]">
                    Tab word · → accept · Esc dismiss
                  </div>
                )}
              </div>
            </div>
          )}

          {/* VIEW 3: PROJECTS */}
          {view === "projects" && (
            <div className="cr-view-enter max-w-5xl mx-auto p-4 sm:p-6 space-y-6">
              <div className="flex items-center justify-between">
                <div>
                  <h1 className="font-display text-lg font-semibold tracking-tight">Projects</h1>
                  <p className="text-xs text-[var(--cr-muted)]">
                    Projects organized by current stage.
                  </p>
                </div>
                <Button variant="primary" onClick={() => setSparkModalOpen(true)}>
                  <Sparkles className="w-3.5 h-3.5" /> New Spark
                </Button>
              </div>

              <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-6">
                {(
                  [
                    { title: "Active", items: stageGroups.active, dot: "bg-[#0891b2] dark:bg-[#22d3ee]" },
                    { title: "Waiting on You", items: stageGroups.waiting, dot: "bg-[#d97706] dark:bg-[#f59e0b]" },
                    { title: "Autopilot", items: stageGroups.autopilot, dot: "bg-[#059669] dark:bg-[#34d399]" },
                    { title: "Sparks & Parked", items: stageGroups.parked, dot: "bg-zinc-400" },
                  ] as const
                ).map((col) => (
                  <section
                    key={col.title}
                    className="border-t border-[var(--cr-border)] pt-3 space-y-2.5"
                  >
                    <div className="flex items-center justify-between">
                      <span className="flex items-center gap-2 text-xs font-semibold">
                        <span className={`w-2 h-2 ${col.dot}`} />
                        {col.title}
                      </span>
                      {col.items.length > 0 && (
                        <span className="text-[11px] font-mono text-[var(--cr-muted)]">{col.items.length}</span>
                      )}
                    </div>

                    {col.items.length === 0 ? (
                      <p className="text-xs text-[var(--cr-muted)] py-3">None</p>
                    ) : (
                      col.items.map((p) => (
                        <button
                          key={p.id}
                          onClick={() => void openProjectDetail(p.id)}
                          className="cr-press w-full text-left border border-[var(--cr-border)] bg-[var(--cr-surface)] p-3 hover:border-[var(--cr-border-accent)] transition cursor-pointer"
                        >
                          <div className="flex items-center justify-between">
                            <span className="text-sm font-medium truncate">{p.name}</span>
                            <ChevronRight className="w-3.5 h-3.5 text-[var(--cr-muted)] shrink-0" />
                          </div>
                          <div className="flex items-center gap-2 mt-1.5 text-[11px] font-mono text-[var(--cr-muted)]">
                            <span>{p.stage}</span>
                            <span>{p.id}</span>
                          </div>
                        </button>
                      ))
                    )}
                  </section>
                ))}
              </div>
            </div>
          )}
        </main>

        {/* Mobile Bottom Tab Bar with iPhone safe area & 44px Apple HIG tap targets */}
        <nav className="md:hidden shrink-0 border-t border-[var(--cr-border)] bg-[var(--cr-surface)] flex justify-around cr-safe-bottom z-20">
          {navItems.map((item) => {
            const active = view === item.id;
            return (
              <button
                key={item.id}
                onClick={() => setView(item.id)}
                className={`cr-press relative flex-1 min-h-[52px] flex flex-col items-center justify-center gap-0.5 text-[11px] font-medium ${
                  active ? "text-[#0891b2] dark:text-[#22d3ee]" : "text-[var(--cr-muted)]"
                }`}
              >
                {active && <span className="absolute top-0 inset-x-6 h-[2px] bg-[#0891b2] dark:bg-[#22d3ee]" />}
                <span className="relative">
                  {item.icon}
                  {item.badge !== undefined && item.badge > 0 && (
                    <span className="absolute -top-1.5 -right-3 text-[9px] font-mono px-1 bg-[#0891b2] dark:bg-[#22d3ee] text-white dark:text-[#061318] font-semibold">
                      {item.badge}
                    </span>
                  )}
                </span>
                <span>{item.label}</span>
              </button>
            );
          })}
        </nav>

        {/* Smooth Toast Notification */}
        {toast && (
          <div className="cr-toast fixed bottom-20 md:bottom-6 left-1/2 z-50 border border-[var(--cr-border-accent)] bg-[var(--cr-surface)] px-3.5 py-2 text-xs font-mono text-[#0891b2] dark:text-[#22d3ee] shadow-lg">
            {toast}
          </div>
        )}
      </div>

      {/* Ephemeral Side-Peek '?' Overlay (never pollutes main Stream) */}
      {peekOpen && (
        <div
          onClick={closePeek}
          className="cr-backdrop fixed inset-0 z-50 bg-black/55 flex items-end md:items-center justify-center md:p-4"
        >
          <div
            onClick={(e) => e.stopPropagation()}
            className="cr-sheet cr-safe-bottom w-full max-h-[82dvh] md:max-w-2xl rounded-t-2xl md:rounded-xl border-t md:border border-[var(--cr-border)] bg-[var(--cr-surface)] shadow-2xl flex flex-col overflow-hidden"
          >
            <div className="md:hidden flex justify-center pt-2 pb-1">
              <div className="w-10 h-1 bg-[var(--cr-border)]" />
            </div>
            <div className="px-4 py-3 border-b border-[var(--cr-border)] flex items-center justify-between gap-3">
              <div className="flex items-center gap-2 min-w-0">
                <span className="font-mono text-xs font-semibold text-[#d97706] dark:text-[#f59e0b]">? Side-Peek</span>
                <span className="text-[11px] text-[var(--cr-muted)] truncate">
                  {mountedProject ? `/in ${mountedProject} · ephemeral` : "ephemeral · not saved to Stream"}
                </span>
              </div>
              <button
                type="button"
                onClick={closePeek}
                title="Dismiss (Esc)"
                className="p-1.5 text-[var(--cr-muted)] hover:text-[var(--cr-text)] cursor-pointer"
              >
                <X className="w-4 h-4" />
              </button>
            </div>

            <div className="flex-1 overflow-y-auto px-4 py-4 space-y-4 text-sm">
              {peekTurns.length === 0 ? (
                <p className="text-xs text-[var(--cr-muted)] py-6 text-center">
                  Ask a quick side question without polluting your main Stream. Dismiss with Esc, promote to Stream, or save to Brain.
                </p>
              ) : (
                peekTurns.map((t) => (
                  <div key={t.id} className="space-y-2">
                    <div className="text-xs font-medium text-[var(--cr-text)] flex items-start gap-2">
                      <span className="font-mono text-[#d97706] dark:text-[#f59e0b] shrink-0">?</span>
                      <span className="whitespace-pre-wrap">{t.question}</span>
                    </div>
                    <div className="pl-4 border-l border-[var(--cr-border)] text-sm leading-relaxed text-[var(--cr-text)]">
                      {t.streaming && !t.answer ? (
                        <span className="text-xs font-mono text-[var(--cr-muted)]">Thinking</span>
                      ) : (
                        <Markdown content={t.answer} streaming={t.streaming} />
                      )}
                    </div>
                  </div>
                ))
              )}
            </div>

            {peekTurns.some((t) => t.answer.trim() && !t.streaming) && (
              <div className="px-4 py-2 border-t border-[var(--cr-border)] bg-[var(--cr-bg)] flex flex-wrap items-center justify-between gap-2 text-xs">
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    onClick={() => void handlePromotePeek()}
                    disabled={peekSending}
                    className="cr-press px-3 py-1.5 rounded-md border border-[var(--cr-border-accent)] bg-[var(--cr-accent-dim)] text-[#0891b2] dark:text-[#22d3ee] font-medium cursor-pointer disabled:opacity-40"
                  >
                    Promote to Stream
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleSavePeekToBrain()}
                    disabled={peekSending}
                    className="cr-press px-3 py-1.5 rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] text-[var(--cr-text)] hover:border-[var(--cr-border-accent)] cursor-pointer disabled:opacity-40"
                  >
                    Save to Brain
                  </button>
                </div>
                <button
                  type="button"
                  onClick={closePeek}
                  className="text-[var(--cr-muted)] hover:text-[var(--cr-text)] font-mono text-[11px] cursor-pointer"
                >
                  Esc dismiss
                </button>
              </div>
            )}

            <form
              onSubmit={(e) => {
                e.preventDefault();
                void askInPeek(peekInput);
              }}
              className="p-2.5 border-t border-[var(--cr-border)] bg-[var(--cr-surface)] flex items-center gap-2"
            >
              <input
                ref={peekInputRef}
                value={peekInput}
                onChange={(e) => setPeekInput(e.target.value)}
                placeholder={peekTurns.length > 0 ? "Ask a follow-up" : "Ask a quick side question"}
                className="flex-1 bg-transparent text-[16px] sm:text-sm px-2 py-1.5 focus:outline-none"
              />
              <Button
                type="submit"
                variant="primary"
                disabled={!peekInput.trim() || peekSending}
                className="min-w-[36px] min-h-[36px] px-0"
              >
                <ArrowUp className="w-4 h-4" />
              </Button>
            </form>
          </div>
        </div>
      )}

      {/* Mobile Control Sheet (1-tap access on iPhone to Policy/Push, Quotas, Brain, Compare, Shortcuts, Theme) */}
      {mobileMenuOpen && (
        <div
          onClick={() => setMobileMenuOpen(false)}
          className="cr-backdrop fixed inset-0 z-50 bg-black/55 flex items-end md:items-center justify-center"
        >
          <div
            onClick={(e) => e.stopPropagation()}
            className="cr-sheet cr-safe-bottom w-full md:max-w-sm border-t md:border border-[var(--cr-border)] bg-[var(--cr-surface)] shadow-2xl overflow-hidden"
          >
            <div className="flex justify-center pt-2 pb-1">
              <div className="w-10 h-1 bg-[var(--cr-border)]" />
            </div>
            <div className="px-5 py-3 border-b border-[var(--cr-border)] flex items-center justify-between">
              <h3 className="text-sm font-semibold">Controls</h3>
              <button
                type="button"
                onClick={() => setMobileMenuOpen(false)}
                className="min-w-[40px] min-h-[40px] inline-flex items-center justify-center text-[var(--cr-muted)]"
              >
                <X className="w-4 h-4" />
              </button>
            </div>
            <div className="divide-y divide-[var(--cr-border)] text-sm">
              {[
                {
                  label: "Policy, Scoreboard & Push Alerts",
                  icon: <SlidersHorizontal className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee]" />,
                  run: () => setPolicyDrawerOpen(true),
                },
                {
                  label: "Quotas, Workers & Subscription CLIs",
                  icon: <Activity className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee]" />,
                  run: () => setDrawerRunsOpen(true),
                },
                {
                  label: "Brain Inspector",
                  icon: <Brain className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee]" />,
                  run: () => setBrainDrawerOpen(true),
                },
                {
                  label: "Compare & Race models",
                  icon: <Scale className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee]" />,
                  run: () => setCompareOpen(true),
                },
                {
                  label: "Keyboard Shortcuts",
                  icon: <Command className="w-4 h-4 text-[var(--cr-muted)]" />,
                  run: () => setShortcutsOpen(true),
                },
                {
                  label: dark ? "Switch to Light Theme" : "Switch to Dark Theme",
                  icon: dark ? <Sun className="w-4 h-4 text-[var(--cr-muted)]" /> : <Moon className="w-4 h-4 text-[var(--cr-muted)]" />,
                  run: () => setDark((d) => !d),
                },
                {
                  label: "Refresh Data",
                  icon: <RefreshCw className="w-4 h-4 text-[var(--cr-muted)]" />,
                  run: () => void refreshAll(),
                },
              ].map((item) => (
                <button
                  key={item.label}
                  type="button"
                  onClick={() => {
                    setMobileMenuOpen(false);
                    item.run();
                  }}
                  className="cr-press w-full min-h-[48px] px-5 py-3 flex items-center justify-between text-left hover:bg-[var(--cr-elevated)] cursor-pointer"
                >
                  <span className="flex items-center gap-3 font-medium">
                    {item.icon}
                    {item.label}
                  </span>
                  <ChevronRight className="w-4 h-4 text-[var(--cr-muted)]" />
                </button>
              ))}
              <div className="w-full min-h-[48px] px-5 py-3 flex items-center justify-between">
                <span className="flex items-center gap-3 font-medium">
                  <Sparkles className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee]" />
                  Inline autocomplete
                </span>
                <Switch
                  checked={autocompleteEnabled}
                  onChange={() => toggleAutocomplete()}
                  size="md"
                  ariaLabel="Toggle inline autocomplete"
                />
              </div>
            </div>
          </div>
        </div>
      )}

      {/* Command & Model Picker (Bottom Sheet on mobile, centered palette on desktop) */}
      {cmdOpen && (
        <div
          onClick={() => setCmdOpen(false)}
          className="cr-backdrop fixed inset-0 z-50 bg-black/55 flex items-end md:items-start justify-center md:pt-[14vh] md:p-4"
        >
          <div
            onClick={(e) => e.stopPropagation()}
            className="cr-sheet cr-safe-bottom w-full max-h-[82dvh] md:max-h-none md:max-w-lg rounded-t-2xl md:rounded-xl border-t md:border border-[var(--cr-border)] bg-[var(--cr-surface)] shadow-2xl overflow-hidden flex flex-col"
          >
            <div className="md:hidden flex justify-center pt-2 pb-1">
              <div className="w-10 h-1 bg-[var(--cr-border)]" />
            </div>
            <div className="flex items-center gap-2.5 px-4 py-3 border-b border-zinc-200 dark:border-zinc-800">
              <Search className="w-4 h-4 text-zinc-400" />
              <input
                ref={cmdInputRef}
                value={cmdQuery}
                onChange={(e) => setCmdQuery(e.target.value)}
                placeholder="Jump to view, switch model, or run action"
                className="flex-1 bg-transparent text-sm focus:outline-none"
              />
              <span className="text-[10px] font-mono text-zinc-400">ESC</span>
            </div>
            <div className="max-h-72 overflow-y-auto p-2 space-y-0.5">
              {commandActions.map((act, i) => (
                <button
                  key={i}
                  onClick={() => {
                    act.run();
                    setCmdOpen(false);
                    setCmdQuery("");
                  }}
                  className="w-full flex items-center justify-between px-3 py-2 rounded-lg text-xs hover:bg-zinc-100 dark:hover:bg-zinc-800 text-left cursor-pointer"
                >
                  <span className="font-medium">{act.label}</span>
                  <span className="text-[10px] font-mono text-zinc-400">{act.group}</span>
                </button>
              ))}
            </div>
          </div>
        </div>
      )}

      {/* Keyboard Shortcuts Overlay (Bottom Sheet on mobile, centered modal on desktop) */}
      {shortcutsOpen && (
        <div
          onClick={() => setShortcutsOpen(false)}
          className="cr-backdrop fixed inset-0 z-50 bg-black/55 flex items-end md:items-center justify-center md:p-4"
        >
          <div
            onClick={(e) => e.stopPropagation()}
            className="cr-sheet cr-safe-bottom w-full max-h-[85dvh] md:max-w-lg rounded-t-2xl md:rounded-xl border-t md:border border-[var(--cr-border)] bg-[var(--cr-surface)] shadow-2xl overflow-hidden flex flex-col"
          >
            <div className="md:hidden flex justify-center pt-2.5 pb-1">
              <div className="w-10 h-1 rounded-full bg-[var(--cr-border)]" />
            </div>
            <div className="h-14 px-6 border-b border-[var(--cr-border)] flex items-center justify-between">
              <h3 className="text-sm font-semibold tracking-tight">Keyboard Shortcuts</h3>
              <button
                type="button"
                onClick={() => setShortcutsOpen(false)}
                className="p-1.5 rounded-md text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] cursor-pointer"
              >
                <X className="w-4 h-4" />
              </button>
            </div>
            <div className="px-6 py-5 overflow-y-auto space-y-4 text-xs">
              {(
                [
                  {
                    category: "Navigation",
                    items: [
                      { desc: "Switch to Inbox", chords: [["1"], ["G", "I"]] },
                      { desc: "Switch to Stream", chords: [["2"], ["G", "S"]] },
                      { desc: "Switch to Projects", chords: [["3"], ["G", "P"]] },
                    ],
                  },
                  {
                    category: "Global",
                    items: [
                      { desc: "Command and model picker", chords: [["Cmd", "K"], ["Ctrl", "K"]] },
                      { desc: "Toggle keyboard shortcuts", chords: [["Cmd", "/"], ["Ctrl", "/"]] },
                      { desc: "Shortcuts on Inbox and Projects", chords: [["?"]] },
                      { desc: "Capture new Spark", chords: [["N"]] },
                      { desc: "Close active panel", chords: [["Esc"]] },
                    ],
                  },
                  {
                    category: "Stream & Inbox",
                    items: [
                      { desc: "Focus Stream composer", chords: [["/"]] },
                      { desc: "Accept next suggested word", chords: [["Tab"]] },
                      { desc: "Accept full inline suggestion", chords: [["→"], ["Shift", "Tab"]] },
                      { desc: "Dismiss inline suggestion", chords: [["Esc"]] },
                      { desc: "Undo last turn into composer", chords: [["Alt", "Z"]] },
                      { desc: "Undo and retry last turn", chords: [["Alt", "R"]] },
                      { desc: "Open Side-Peek quick question", chords: [["F"]] },
                      { desc: "Move selection in Inbox", chords: [["J"], ["K"]] },
                    ],
                  },
                ] as Array<{ category: string; items: Array<{ desc: string; chords: string[][] }> }>
              ).map((sec) => (
                <div key={sec.category} className="space-y-1.5">
                  <div className="text-[11px] font-medium text-[var(--cr-muted)]">{sec.category}</div>
                  <div className="rounded-lg divide-y divide-[var(--cr-border)] border border-[var(--cr-border)] bg-[var(--cr-bg)]">
                    {sec.items.map((item) => (
                      <div key={item.desc} className="flex items-center justify-between px-3.5 py-2 gap-3">
                        <span className="text-[var(--cr-text)]">{item.desc}</span>
                        <span className="inline-flex items-center gap-1.5 shrink-0">
                          {item.chords.map((chord, ci) => (
                            <React.Fragment key={ci}>
                              {ci > 0 && <span className="text-[10px] text-[var(--cr-muted)]">or</span>}
                              <span className="inline-flex items-center gap-0.5">
                                {chord.map((k, ki) => (
                                  <kbd
                                    key={ki}
                                    className="font-mono text-[10px] leading-none min-w-[22px] text-center px-1.5 py-1 rounded border border-[var(--cr-border)] bg-[var(--cr-surface)] text-[var(--cr-text)] shadow-2xs"
                                  >
                                    {k}
                                  </kbd>
                                ))}
                              </span>
                            </React.Fragment>
                          ))}
                        </span>
                      </div>
                    ))}
                  </div>
                </div>
              ))}
            </div>
          </div>
        </div>
      )}

      {/* Compare & Race Slide-Over Drawer */}
      <SlideDrawer
        open={compareOpen}
        onClose={() => setCompareOpen(false)}
        headerLeft={
          <SegmentedTabs
            value={compareMode}
            onChange={setCompareMode}
            options={[
              { value: "chat", label: "A/B Compare", icon: <Scale className="w-3.5 h-3.5" /> },
              { value: "race", label: "Race two models", icon: <Code2 className="w-3.5 h-3.5" /> },
            ]}
          />
        }
      >
        <form onSubmit={handleRunCompare} className="space-y-3 pb-4 border-b border-[var(--cr-border)]">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <Select
              prefix="A:"
              value={compareModelA}
              onChange={setCompareModelA}
              options={groupedModelOptions}
              ariaLabel="Model A"
            />
            <Select
              prefix="B:"
              value={compareModelB}
              onChange={setCompareModelB}
              options={groupedModelOptions}
              align="right"
              ariaLabel="Model B"
            />
          </div>
          {compareMode === "race" && raceProjectOptions.length > 0 && (
            <Select
              prefix="Project:"
              value={raceProjectId || mountedProject || projects[0]?.id || ""}
              onChange={setRaceProjectId}
              options={raceProjectOptions}
              ariaLabel="Race project"
            />
          )}
          <div className="flex gap-2">
            <input
              value={comparePrompt}
              onChange={(e) => setComparePrompt(e.target.value)}
              placeholder={
                compareMode === "race"
                  ? "Describe the build brief to race both models in isolated workers"
                  : "Enter prompt to compare both models side by side"
              }
              className="flex-1 rounded-md border border-[var(--cr-border)] bg-[var(--cr-bg)] px-3 py-2 text-base sm:text-xs focus:outline-none focus:border-[var(--cr-accent)]"
            />
            <Button
              type="submit"
              variant="primary"
              disabled={compareBusy || !comparePrompt.trim()}
              className="shrink-0"
            >
              {compareBusy ? "Running" : compareMode === "race" ? "Start Race" : "Compare"}
            </Button>
          </div>
        </form>

        <div>
          {compareMode === "race" ? (
            raceOutcome ? (
              <div className="rounded-lg border border-[var(--cr-border-accent)] bg-[var(--cr-accent-dim)] p-4 space-y-2 text-xs">
                <div className="font-semibold text-[#0891b2] dark:text-[#22d3ee]">
                  Winner: {raceOutcome.winner_model || "completed"}
                </div>
                <div className="font-mono text-[var(--cr-muted)] space-y-1">
                  <div>
                    Timings: {formatHumanDuration(raceOutcome.duration_ms_a || 0)} vs {formatHumanDuration(raceOutcome.duration_ms_b || 0)}
                  </div>
                  {raceOutcome.card_id && <div>Result promoted to Inbox.</div>}
                </div>
              </div>
            ) : (
              <p className="text-xs text-[var(--cr-muted)] text-center py-8">
                Runs two isolated worker builds in parallel and promotes the first verified result to Inbox.
              </p>
            )
          ) : compareResult ? (
            <div className="space-y-4">
              <div className="grid grid-cols-1 gap-3">
                {(
                  [
                    { label: "A", side: compareResult.a },
                    { label: "B", side: compareResult.b },
                  ] as const
                ).map(({ label, side }) => (
                  <div key={label} className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-4 space-y-2">
                    <div className="flex items-center justify-between text-xs font-mono">
                      <span className="font-semibold" title={side.model}>
                        [{label}] {shortModelName(side.model)}
                      </span>
                      <span className="text-[var(--cr-muted)]">
                        {formatHumanDuration(side.duration_ms)} · {side.tokens} tok
                      </span>
                    </div>
                    <div className="text-sm whitespace-pre-wrap text-[var(--cr-text)]/90 leading-relaxed">
                      {side.error ? `Error: ${side.error}` : side.text}
                    </div>
                  </div>
                ))}
              </div>
              <div className="flex items-center justify-center gap-2 pt-1">
                <Button variant="secondary" size="sm" onClick={() => void handleVoteCompare("champion")}>
                  A Wins
                </Button>
                <Button variant="secondary" size="sm" onClick={() => void handleVoteCompare("tie")}>
                  Tie
                </Button>
                <Button variant="secondary" size="sm" onClick={() => void handleVoteCompare("challenger")}>
                  B Wins
                </Button>
                {compareVoted && (
                  <span className="text-xs font-mono text-[#0891b2] dark:text-[#22d3ee] ml-2">
                    Saved ({compareVoted})
                  </span>
                )}
              </div>
            </div>
          ) : (
            <p className="text-xs text-[var(--cr-muted)] text-center py-8">
              Runs both models side by side without changing your thread.
            </p>
          )}
        </div>
      </SlideDrawer>

      {/* Brain Inspector Drawer */}
      <SlideDrawer
        open={brainDrawerOpen}
        onClose={() => setBrainDrawerOpen(false)}
        title={
          <>
            <Brain className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee]" />
            <span>Brain Inspector</span>
          </>
        }
        headerActions={
          <>
            <Button
              variant="ghost"
              size="sm"
              onClick={() =>
                void apiFetch("/api/v1/brain/reflect", {
                  method: "POST",
                  body: JSON.stringify({ project_id: mountedProject }),
                }).then(() => showToast("Refreshed project memory"))
              }
            >
              <RefreshCw className="w-3.5 h-3.5" /> Refresh
            </Button>
            <Button
              variant={brainAddOpen ? "secondary" : "primary"}
              size="sm"
              onClick={() => setBrainAddOpen((v) => !v)}
            >
              <Plus className="w-3.5 h-3.5" /> Add
            </Button>
          </>
        }
      >
        {brainAddOpen && (
          <form
            onSubmit={handleBrainRetain}
            className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3.5 space-y-2.5"
          >
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs font-medium text-[var(--cr-text)]">Save a memory</span>
              <Select
                size="sm"
                align="right"
                value={newClaimLayer}
                onChange={(val) => setNewClaimLayer(val as "decision" | "constraint" | "world_fact" | "experience")}
                options={[
                  { value: "decision", label: "decision" },
                  { value: "constraint", label: "constraint" },
                  { value: "world_fact", label: "fact" },
                  { value: "experience", label: "experience" },
                ]}
                className="w-32"
                ariaLabel="Memory layer"
              />
            </div>
            <div className="flex gap-2">
              <input
                value={newClaimText}
                onChange={(e) => setNewClaimText(e.target.value)}
                placeholder="Record a durable decision, constraint, or fact"
                className="flex-1 rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] px-3 py-2 text-base sm:text-xs focus:outline-none focus:border-[var(--cr-accent)]"
              />
              <Button type="submit" variant="primary" size="sm" disabled={!newClaimText.trim()}>
                Save
              </Button>
            </div>
          </form>
        )}

        <div className="space-y-3">
          <div className="flex flex-col sm:flex-row gap-2">
            <form onSubmit={handleBrainRecall} className="flex-1 flex gap-2">
              <input
                value={recallQuery}
                onChange={(e) => setRecallQuery(e.target.value)}
                placeholder="Search saved decisions and notes"
                className="flex-1 rounded-md border border-[var(--cr-border)] bg-[var(--cr-bg)] px-3 py-1.5 text-base sm:text-xs focus:outline-none focus:border-[var(--cr-accent)]"
              />
              <Button type="submit" variant="secondary" size="sm">
                Search
              </Button>
            </form>
            <Select
              size="sm"
              align="right"
              value={brainProjectFilter}
              onChange={setBrainProjectFilter}
              options={brainScopeOptions}
              className="sm:w-44"
              ariaLabel="Filter memories by project"
            />
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5">
              {(["all", "decision", "constraint", "fact", "experience"] as const).map((layer) => {
                const active = brainLayerFilter === layer;
                const label = layer === "all" ? "All" : layer.charAt(0).toUpperCase() + layer.slice(1);
                return (
                  <button
                    key={layer}
                    type="button"
                    onClick={() => setBrainLayerFilter(layer)}
                    className={`rounded-md px-2.5 py-1 text-[11px] font-medium border transition cursor-pointer ${
                      active
                        ? "border-[var(--cr-border-accent)] bg-[var(--cr-elevated)] text-[var(--cr-text)]"
                        : "border-[var(--cr-border)] bg-transparent text-[var(--cr-muted)] hover:text-[var(--cr-text)]"
                    }`}
                  >
                    {label}
                  </button>
                );
              })}
            </div>
            <span className="text-[11px] font-mono text-[var(--cr-muted)]">
              {filteredClaims.length} {filteredClaims.length === 1 ? "memory" : "memories"}
            </span>
          </div>
        </div>

        {filteredClaims.length === 0 ? (
          <div className="rounded-lg border border-dashed border-[var(--cr-border)] p-8 text-center text-xs text-[var(--cr-muted)]">
            No matching memories.
            {(brainProjectFilter || brainLayerFilter !== "all") && (
              <div className="mt-2">
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => {
                    setBrainProjectFilter("");
                    setBrainLayerFilter("all");
                  }}
                >
                  Clear filters
                </Button>
              </div>
            )}
          </div>
        ) : (
          <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
            {filteredClaims.map((c) => {
              const related = relatedClaimsMap.get(c.id) || [];
              const relOpen = !!expandedRelatedClaims[c.id];
              const isHighlighted = highlightedClaimId === c.id;
              return (
                <div
                  key={c.id}
                  id={`claim-${c.id}`}
                  className={`p-3.5 text-xs space-y-2 transition-colors ${
                    isHighlighted ? "bg-[var(--cr-accent-dim)]" : ""
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 flex-wrap min-w-0">
                      <button
                        type="button"
                        onClick={() => setBrainProjectFilter((cur) => (cur === c.scope ? "" : c.scope))}
                        title={
                          brainProjectFilter === c.scope
                            ? "Click to clear scope filter"
                            : `Filter by ${c.scope}`
                        }
                        className="font-mono text-[10px] px-1.5 py-0.5 rounded border border-[var(--cr-border)] bg-[var(--cr-surface)] text-[#0891b2] dark:text-[#22d3ee] hover:border-[var(--cr-border-accent)] transition cursor-pointer"
                      >
                        {c.scope.replace(/^project:/, "")}
                      </button>
                      <span className="font-mono text-[10px] px-1.5 py-0.5 rounded bg-[var(--cr-elevated)] text-[var(--cr-muted)]">
                        {c.layer}
                      </span>
                      {c.score ? (
                        <span className="font-mono text-[10px] text-[var(--cr-muted)]">
                          {c.score.toFixed(2)}
                        </span>
                      ) : null}
                    </div>
                    <button
                      type="button"
                      onClick={() => void handlePruneClaim(c.id)}
                      title="Remove memory"
                      className="p-1 rounded text-[var(--cr-muted)] hover:text-[#dc2626] dark:hover:text-[#ef4444] cursor-pointer"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                  <p className="text-[var(--cr-text)]/90 leading-relaxed">{sanitizeHumanText(c.statement)}</p>
                  {related.length > 0 && (
                    <div className="pt-0.5">
                      <button
                        type="button"
                        onClick={() =>
                          setExpandedRelatedClaims((prev) => ({ ...prev, [c.id]: !prev[c.id] }))
                        }
                        className="inline-flex items-center gap-1 text-[11px] font-mono text-[var(--cr-muted)] hover:text-[#0891b2] dark:hover:text-[#22d3ee] transition cursor-pointer"
                      >
                        {relOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                        <span>Related ({related.length})</span>
                      </button>
                      {relOpen && (
                        <div className="mt-2 pl-3 border-l border-[var(--cr-border)] space-y-1.5">
                          {related.map((rc) => (
                            <button
                              key={rc.id}
                              type="button"
                              onClick={() => {
                                setBrainProjectFilter("");
                                setBrainLayerFilter("all");
                                setHighlightedClaimId(rc.id);
                                window.setTimeout(() => {
                                  document.getElementById(`claim-${rc.id}`)?.scrollIntoView({
                                    behavior: "smooth",
                                    block: "nearest",
                                  });
                                }, 40);
                              }}
                              className="w-full text-left rounded-md px-2.5 py-1.5 bg-[var(--cr-surface)] border border-[var(--cr-border)] hover:border-[var(--cr-border-accent)] transition cursor-pointer"
                            >
                              <div className="flex items-center gap-1.5 font-mono text-[10px] text-[var(--cr-muted)]">
                                <span className="text-[#0891b2] dark:text-[#22d3ee]">
                                  {rc.scope.replace(/^project:/, "")}
                                </span>
                                <span>·</span>
                                <span>{rc.layer}</span>
                              </div>
                              <p className="text-[11px] text-[var(--cr-text)]/85 line-clamp-2 mt-0.5">
                                {sanitizeHumanText(rc.statement)}
                              </p>
                            </button>
                          ))}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </SlideDrawer>

      {/* Spark Modal (Centered Quick Focal Dialog on desktop, Bottom Sheet on mobile) */}
      {sparkModalOpen && (
        <div
          onClick={() => setSparkModalOpen(false)}
          className="cr-backdrop fixed inset-0 z-40 bg-black/55 flex items-end md:items-center justify-center md:p-4"
        >
          <div
            onClick={(e) => e.stopPropagation()}
            className="cr-sheet cr-safe-bottom w-full md:max-w-lg rounded-t-2xl md:rounded-xl border-t md:border border-[var(--cr-border)] bg-[var(--cr-surface)] p-6 shadow-2xl space-y-4"
          >
            <div className="md:hidden flex justify-center -mt-3 pb-1">
              <div className="w-10 h-1 rounded-full bg-[var(--cr-border)]" />
            </div>
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold flex items-center gap-2">
                <Sparkles className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee]" /> Capture Spark
              </h3>
              <button
                type="button"
                onClick={() => setSparkModalOpen(false)}
                className="p-1.5 rounded-md text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] cursor-pointer"
              >
                <X className="w-4 h-4" />
              </button>
            </div>
            <form onSubmit={handleCreateSpark} className="space-y-3">
              <input
                value={sparkTitle}
                onChange={(e) => setSparkTitle(e.target.value)}
                placeholder="Short project name (optional)"
                className="w-full rounded-md border border-[var(--cr-border)] bg-[var(--cr-bg)] px-3 py-2 text-base sm:text-sm focus:outline-none focus:border-[var(--cr-accent)]"
              />
              <textarea
                rows={4}
                required
                value={sparkIdea}
                onChange={(e) => setSparkIdea(e.target.value)}
                placeholder="Describe the idea, constraints, and what done looks like"
                className="w-full rounded-md border border-[var(--cr-border)] bg-[var(--cr-bg)] px-3 py-2 text-base sm:text-sm focus:outline-none focus:border-[var(--cr-accent)]"
              />
              <div className="pt-0.5">
                <Switch
                  checked={sparkAutoBuild}
                  onChange={setSparkAutoBuild}
                  label="Start build immediately"
                />
              </div>
              <div className="flex justify-end gap-2 pt-1">
                <Button variant="secondary" onClick={() => setSparkModalOpen(false)}>
                  Cancel
                </Button>
                <Button type="submit" variant="primary" disabled={busyId === "spark"}>
                  {busyId === "spark" ? "Capturing" : "Create Spark"}
                </Button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* Project Inspector Drawer */}
      <SlideDrawer
        open={Boolean(selectedProject)}
        onClose={() => setSelectedProject(null)}
        title={selectedProject?.project.name}
        subtitle={
          selectedProject
            ? `${selectedProject.project.id} · ${selectedProject.project.stage}`
            : undefined
        }
        headerActions={
          selectedProject ? (
            <Button
              variant="primary"
              size="sm"
              onClick={() => {
                setMountedProject(selectedProject.project.id);
                setSelectedProject(null);
                setView("stream");
              }}
            >
              <Play className="w-3 h-3" /> Open in Stream
            </Button>
          ) : undefined
        }
      >
        {selectedProject && (
          <>
            {selectedProject.project.resume && (
              <section className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-4 space-y-2 text-xs">
                <h4 className="text-xs font-semibold text-[#0891b2] dark:text-[#22d3ee]">
                  Where we left off
                </h4>
                <ul className="space-y-1.5 text-[var(--cr-text)]/85">
                  <li>
                    <span className="font-medium text-[var(--cr-text)]">Current state: </span>
                    {sanitizeHumanText(selectedProject.project.resume.current_state)}
                  </li>
                  <li>
                    <span className="font-medium text-[var(--cr-text)]">Last verified: </span>
                    {selectedProject.project.resume.last_verified_artifact ? (
                      <button
                        type="button"
                        onClick={() => void openArtifactInspector(selectedProject.project.resume!.last_verified_artifact!)}
                        className="font-medium text-[#0891b2] dark:text-[#22d3ee] hover:underline cursor-pointer"
                      >
                        Inspect verified bundle
                      </button>
                    ) : (
                      <span className="text-[var(--cr-muted)]">none yet</span>
                    )}
                  </li>
                  <li>
                    <span className="font-medium text-[var(--cr-text)]">Next action: </span>
                    {sanitizeHumanText(selectedProject.project.resume.next_suggested_action)}
                  </li>
                </ul>
              </section>
            )}

            {selectedProject.runs && selectedProject.runs.length > 0 && (
              <section className="space-y-2">
                <h4 className="text-xs font-semibold text-[var(--cr-muted)] flex items-center gap-1.5">
                  <Activity className="w-3.5 h-3.5" /> Recent runs ({selectedProject.runs.length})
                </h4>
                <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
                  {selectedProject.runs.slice(0, 6).map((r) => (
                    <div key={r.id} className="p-3 flex items-center justify-between gap-2 text-xs">
                      <div className="min-w-0">
                        <div className="font-mono text-[11px] truncate">
                          {formatRouteBadge(r.role || "code", r.model, r.route_reason)}
                        </div>
                        <div className="text-[11px] font-mono text-[var(--cr-muted)]">
                          {r.status} · {formatRelativeTime(r.started_at)} · {r.steps} {r.steps === 1 ? "step" : "steps"}
                        </div>
                      </div>
                      <Button variant="ghost" size="sm" onClick={() => void openStepRail(r)}>
                        Step Rail
                      </Button>
                    </div>
                  ))}
                </div>
              </section>
            )}

            {selectedProject.compiled_context && (
              <section className="space-y-1.5">
                <h4 className="text-xs font-semibold text-[var(--cr-muted)] flex items-center gap-1.5">
                  <Layers className="w-3.5 h-3.5" /> Project context ({selectedProject.compiled_context.token_count} tokens)
                </h4>
                <pre className="text-xs font-mono whitespace-pre-wrap rounded-lg bg-[var(--cr-bg)] border border-[var(--cr-border)] p-3 max-h-48 overflow-y-auto">
                  {selectedProject.compiled_context.packet_markdown}
                </pre>
              </section>
            )}

            {(selectedProject.tasks?.length || 0) > 0 && (
              <section className="space-y-2">
                <h4 className="text-xs font-semibold text-[var(--cr-muted)] flex items-center gap-1.5">
                  <GitBranch className="w-3.5 h-3.5" /> Tasks ({selectedProject.tasks?.length || 0})
                </h4>
                <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
                  {(selectedProject.tasks || []).map((t) => (
                    <div key={t.id} className="px-3 py-2.5 flex items-center justify-between gap-2 text-xs">
                      <span className="truncate font-medium">{t.title}</span>
                      <span className="font-mono text-[11px] text-[var(--cr-muted)] shrink-0">{t.status}</span>
                    </div>
                  ))}
                </div>
              </section>
            )}

            {(selectedProject.claims?.length || 0) > 0 && (
              <section className="space-y-2">
                <h4 className="text-xs font-semibold text-[var(--cr-muted)]">
                  Active memories ({selectedProject.claims?.length || 0})
                </h4>
                <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
                  {(selectedProject.claims || []).map((c) => (
                    <div key={c.id} className="p-3 text-xs space-y-1">
                      <span className="font-mono text-[10px] text-[#0891b2] dark:text-[#22d3ee]">{c.layer}</span>
                      <p className="text-[var(--cr-text)]/85 leading-relaxed">{sanitizeHumanText(c.statement)}</p>
                    </div>
                  ))}
                </div>
              </section>
            )}

            {/* Repositories with inline disclosure */}
            <section className="space-y-2.5 border-t border-[var(--cr-border)] pt-4">
              <div className="flex items-center justify-between">
                <h4 className="text-xs font-semibold text-[var(--cr-muted)]">
                  Repositories{(selectedProject.project.manifest?.repos?.length || 0) > 0 ? ` (${selectedProject.project.manifest?.repos?.length})` : ""}
                </h4>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => setProjectAddRepoOpen((v) => !v)}
                  className="h-7 px-2 text-[11px]"
                >
                  <Plus className="w-3 h-3" /> {projectAddRepoOpen ? "Cancel" : "Add repo"}
                </Button>
              </div>
              {(selectedProject.project.manifest?.repos || []).length > 0 && (
                <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
                  {(selectedProject.project.manifest?.repos || []).map((r) => (
                    <div key={r.name} className="px-3 py-2 flex items-center justify-between gap-2 text-xs">
                      <div className="min-w-0 font-mono">
                        <span className="text-[#0891b2] dark:text-[#22d3ee]">{r.name}</span>
                        <span className="text-[var(--cr-muted)]"> · {r.default_branch || "main"}</span>
                        <div className="text-[11px] text-[var(--cr-muted)] truncate">{r.url}</div>
                      </div>
                      <button
                        type="button"
                        disabled={projectActionBusy}
                        onClick={() => void handleRemoveProjectRepo(r.name)}
                        className="p-1 text-[var(--cr-muted)] hover:text-[#dc2626] dark:hover:text-[#ef4444] cursor-pointer"
                        title="Remove repo"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  ))}
                </div>
              )}
              {projectAddRepoOpen && (
                <form
                  onSubmit={handleAddProjectRepo}
                  className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3 grid grid-cols-1 sm:grid-cols-3 gap-2"
                >
                  <input
                    value={newRepoAlias}
                    onChange={(e) => setNewRepoAlias(e.target.value)}
                    placeholder="alias"
                    className="rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] px-2.5 py-1.5 text-base sm:text-xs font-mono"
                  />
                  <input
                    value={newRepoUrl}
                    onChange={(e) => setNewRepoUrl(e.target.value)}
                    placeholder="https://github.com/org/repo"
                    className="sm:col-span-2 rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] px-2.5 py-1.5 text-base sm:text-xs font-mono"
                  />
                  <input
                    value={newRepoBranch}
                    onChange={(e) => setNewRepoBranch(e.target.value)}
                    placeholder="branch (main)"
                    className="rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] px-2.5 py-1.5 text-base sm:text-xs font-mono"
                  />
                  <Button
                    type="submit"
                    variant="primary"
                    size="sm"
                    disabled={projectActionBusy || !newRepoUrl.trim()}
                    className="sm:col-span-2"
                  >
                    Attach repository
                  </Button>
                </form>
              )}
            </section>

            {/* Watch & Wake with inline disclosure */}
            <section className="space-y-2.5 border-t border-[var(--cr-border)] pt-4">
              <div className="flex items-center justify-between">
                <div className="flex items-center gap-2">
                  <h4 className="text-xs font-semibold text-[var(--cr-muted)]">Watch &amp; Wake</h4>
                  {selectedProject.project.wake_condition && (
                    <span className="font-mono text-[10px] px-1.5 py-0.5 rounded bg-[var(--cr-elevated)] text-[var(--cr-muted)]">
                      {selectedProject.project.wake_condition}
                    </span>
                  )}
                </div>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => setProjectWakeOpen((v) => !v)}
                  className="h-7 px-2 text-[11px]"
                >
                  {projectWakeOpen ? "Hide" : selectedProject.project.wake_condition ? "Edit wake" : "Set wake"}
                </Button>
              </div>
              {projectWakeOpen && (
                <form onSubmit={handleSaveWakeCondition} className="flex items-center gap-2">
                  <input
                    value={wakeInput}
                    onChange={(e) => setWakeInput(e.target.value)}
                    placeholder="after:24h, inbox_clear, or url:https://..."
                    className="flex-1 rounded-md border border-[var(--cr-border)] bg-[var(--cr-bg)] px-2.5 py-1.5 text-base sm:text-xs font-mono focus:outline-none focus:border-[var(--cr-accent)]"
                  />
                  {wakeInput.trim() && (
                    <Button type="submit" variant="primary" size="sm" disabled={projectActionBusy}>
                      Save
                    </Button>
                  )}
                  {selectedProject.project.wake_condition && (
                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={projectActionBusy}
                      onClick={async () => {
                        setWakeInput("");
                        setProjectActionBusy(true);
                        try {
                          const pid = selectedProject.project.id;
                          await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/stage`, {
                            method: "POST",
                            body: JSON.stringify({ stage: selectedProject.project.stage, wake_condition: "" }),
                          });
                          await openProjectDetail(pid);
                          await refreshAll();
                          showToast("Cleared wake condition");
                        } finally {
                          setProjectActionBusy(false);
                        }
                      }}
                    >
                      Clear
                    </Button>
                  )}
                </form>
              )}
            </section>

            {/* Split or Delete inline disclosure */}
            <section className="space-y-2.5 border-t border-[var(--cr-border)] pt-4">
              <div className="flex items-center justify-between">
                <h4 className="text-xs font-semibold text-[var(--cr-muted)]">Manage project</h4>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => setProjectManageOpen((v) => !v)}
                  className="h-7 px-2 text-[11px]"
                >
                  {projectManageOpen ? "Hide" : "Split or Delete"}
                </Button>
              </div>
              {projectManageOpen && (
                <div className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3.5 space-y-4">
                  <form onSubmit={handleSplitProject} className="space-y-2">
                    <div className="text-[11px] font-medium text-[var(--cr-muted)]">Split into a new project</div>
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                      <input
                        value={splitId}
                        onChange={(e) => setSplitId(e.target.value)}
                        placeholder="new-project-id"
                        className="rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] px-2.5 py-1.5 text-base sm:text-xs font-mono"
                      />
                      <input
                        value={splitName}
                        onChange={(e) => setSplitName(e.target.value)}
                        placeholder="New project name"
                        className="rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] px-2.5 py-1.5 text-base sm:text-xs"
                      />
                      <Button
                        type="submit"
                        variant="secondary"
                        size="sm"
                        disabled={projectActionBusy || !splitId.trim()}
                      >
                        Split
                      </Button>
                    </div>
                  </form>

                  <div className="pt-3 border-t border-[var(--cr-border)] flex items-center justify-between gap-3">
                    <div className="text-[11px] text-[var(--cr-muted)]">
                      Permanently remove this project, its runs, and project memories.
                    </div>
                    <Button
                      variant="danger"
                      size="sm"
                      className="shrink-0"
                      onClick={async () => {
                        const pid = selectedProject.project.id;
                        if (!window.confirm(`Delete project "${pid}" and all its tasks, runs, artifacts, and project memories?`)) {
                          return;
                        }
                        try {
                          await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}`, { method: "DELETE" });
                          if (mountedProject === pid) setMountedProject("");
                          setSelectedProject(null);
                          await refreshAll();
                        } catch (e) {
                          window.alert(String(e));
                        }
                      }}
                    >
                      Delete project
                    </Button>
                  </div>
                </div>
              )}
            </section>
          </>
        )}
      </SlideDrawer>

      {/* Quotas, Workers & Subscription CLIs Drawer */}
      <SlideDrawer
        open={drawerRunsOpen}
        onClose={() => setDrawerRunsOpen(false)}
        title="Quotas & Workers"
        headerActions={
          <Button
            variant="secondary"
            size="sm"
            onClick={() => void handleRefreshQuotas()}
            disabled={refreshingQuotas}
          >
            <RefreshCw className={`w-3.5 h-3.5 ${refreshingQuotas ? "animate-spin" : ""}`} />
            {refreshingQuotas ? "Probing" : "Refresh"}
          </Button>
        }
      >
        <section className="space-y-2.5">
          <h4 className="text-xs font-semibold text-[var(--cr-muted)] flex items-center gap-1.5">
            <Activity className="w-3.5 h-3.5" /> Quotas
          </h4>
          {(() => {
            const activeQuotas = (status?.quotas || []).filter((q) => q.status !== "unconfigured");
            if (activeQuotas.length === 0) {
              return <p className="text-xs text-[var(--cr-muted)]">No quota data yet.</p>;
            }
            return (
              <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
                {activeQuotas.map((q) => {
                  const showStatusPill = q.status === "parse_error" || q.stale || q.status === "stale";
                  const badgeTone =
                    q.status === "parse_error"
                      ? "bg-red-500/15 text-[#dc2626] dark:text-[#ef4444]"
                      : "bg-amber-500/15 text-[#d97706] dark:text-[#f59e0b]";
                  const badgeText =
                    q.status === "parse_error"
                      ? q.stale
                        ? "parse_error (stale)"
                        : "parse_error"
                      : "stale";
                  return (
                    <div key={q.pool} className="p-3.5 text-xs space-y-2.5">
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex items-center gap-2 min-w-0">
                          <span className="font-semibold truncate">{q.label || q.pool}</span>
                          {q.plan && (
                            <span className="font-mono text-[10px] px-1.5 py-0.5 rounded bg-[var(--cr-elevated)] border border-[var(--cr-border)] text-[var(--cr-muted)]">
                              {q.plan}
                            </span>
                          )}
                        </div>
                        {showStatusPill && (
                          <span title={q.error || ""} className={`font-mono text-[10px] px-2 py-0.5 rounded shrink-0 ${badgeTone}`}>
                            {badgeText}
                          </span>
                        )}
                      </div>
                      {q.limited_until && (
                        <div className="text-[11px] font-mono text-[#dc2626] dark:text-[#ef4444]">
                          Rate limited ({formatResetCountdown(q.limited_until)})
                        </div>
                      )}
                      {(q.windows || []).length > 0 ? (
                        <div className="space-y-2">
                          {(q.windows || []).map((w, idx) => {
                            const barColor =
                              w.remaining_pct <= 15
                                ? "bg-[#ef4444]"
                                : w.remaining_pct <= 30
                                ? "bg-[#f59e0b]"
                                : "bg-[#0891b2]/75 dark:bg-[#22d3ee]/65";
                            return (
                              <div key={`${q.pool}-${w.label}-${w.model_scope || idx}`} className="space-y-1">
                                <div className="flex items-center justify-between gap-2 text-[11px] font-mono">
                                  <span className="flex items-center gap-1.5 min-w-0">
                                    <span className="text-[var(--cr-text)]">{w.label}</span>
                                    {w.model_scope && (
                                      <span className="text-[10px] px-1.5 py-0.5 rounded bg-[var(--cr-elevated)] border border-[var(--cr-border)] text-[var(--cr-muted)] truncate">
                                        {w.model_scope}
                                      </span>
                                    )}
                                  </span>
                                  <span className="text-[var(--cr-muted)] shrink-0">
                                    {Math.round(w.remaining_pct)}% left
                                    {w.reset_at ? ` · ${formatResetCountdown(w.reset_at)}` : ""}
                                  </span>
                                </div>
                                <div className="h-1 rounded-full bg-[var(--cr-elevated)] overflow-hidden">
                                  <div
                                    className={`h-full rounded-full transition-all ${barColor}`}
                                    style={{ width: `${Math.max(0, Math.min(100, w.remaining_pct))}%` }}
                                  />
                                </div>
                              </div>
                            );
                          })}
                        </div>
                      ) : (
                        <div className="text-[11px] font-mono text-[var(--cr-muted)]">
                          {q.error || "No quota windows reported"}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            );
          })()}
        </section>

        {(status?.usage || []).length > 0 && (
          <section className="space-y-2.5">
            <h4 className="text-xs font-semibold text-[var(--cr-muted)]">Spend and savings</h4>
            {(() => {
              const ledger = status?.usage || [];
              const metered = ledger.reduce((acc, u) => acc + (u.cost_usd || 0), 0);
              const saved = ledger.reduce((acc, u) => acc + (u.saved_usd || 0), 0);
              return (
                <div className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3.5 space-y-3 text-xs">
                  <div className="grid grid-cols-2 gap-2.5">
                    <div className="rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] p-2.5">
                      <div className="text-[11px] text-[var(--cr-muted)]">Included Saved</div>
                      <div className="font-mono font-semibold text-[var(--cr-text)] mt-0.5">
                        ${saved.toFixed(4)}
                      </div>
                      <div className="text-[10px] text-[var(--cr-muted)]">$0.00 actual spend</div>
                    </div>
                    <div className="rounded-md border border-[var(--cr-border)] bg-[var(--cr-surface)] p-2.5">
                      <div className="text-[11px] text-[var(--cr-muted)]">Usage Cost</div>
                      <div className="font-mono font-semibold text-[var(--cr-text)] mt-0.5">
                        ${metered.toFixed(4)}
                      </div>
                      <div className="text-[10px] text-[var(--cr-muted)]">direct API spend</div>
                    </div>
                  </div>
                  <div className="divide-y divide-[var(--cr-border)] max-h-36 overflow-y-auto">
                    {ledger.slice(0, 6).map((u) => (
                      <div
                        key={u.logical_model}
                        className="py-1.5 flex items-center justify-between text-[11px] font-mono"
                      >
                        <span className="truncate pr-2 text-[var(--cr-text)]/85" title={u.logical_model}>
                          {shortModelName(u.logical_model)}
                        </span>
                        <span className="shrink-0 text-[var(--cr-muted)]">
                          {u.cost_usd > 0
                            ? `$${u.cost_usd.toFixed(4)}`
                            : u.saved_usd > 0
                            ? `$0 (saved $${u.saved_usd.toFixed(4)})`
                            : `${u.requests} req`}
                        </span>
                      </div>
                    ))}
                  </div>
                </div>
              );
            })()}
          </section>
        )}

        {status?.subscription_runner?.enabled && (
          <section className="space-y-2.5">
            <div className="flex items-center justify-between">
              <h4 className="text-xs font-semibold text-[var(--cr-muted)] flex items-center gap-1.5">
                <KeyRound className="w-3.5 h-3.5" /> Subscription CLIs
              </h4>
              {!status.subscription_runner.reachable && (
                <span className="text-[10px] font-mono px-2 py-0.5 rounded bg-amber-500/15 text-[#d97706] dark:text-[#f59e0b]">
                  offline
                </span>
              )}
            </div>
            <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
              {(status.subscription_runner.clis || []).map((cli) => {
                const ns = status.namespace || "pantheon";
                const execCmd = `kubectl -n ${ns} exec -it deploy/pantheon-sub-runner -- ${cli.login_command}`;
                return (
                  <div key={cli.name} className="p-3 text-xs space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-2 min-w-0">
                        <span className="font-mono font-semibold text-[var(--cr-text)]">{cli.name}</span>
                        {cli.version && (
                          <span className="font-mono text-[10px] text-[var(--cr-muted)] truncate">{cli.version}</span>
                        )}
                      </div>
                      <span
                        className={`font-mono text-[10px] px-2 py-0.5 rounded shrink-0 ${
                          cli.authenticated
                            ? "text-[var(--cr-muted)]"
                            : cli.installed
                            ? "bg-amber-500/15 text-[#d97706] dark:text-[#f59e0b]"
                            : "bg-[var(--cr-elevated)] text-[var(--cr-muted)]"
                        }`}
                      >
                        {cli.authenticated ? "logged in" : cli.installed ? "login needed" : "not installed"}
                      </span>
                    </div>
                    {!cli.authenticated && (
                      <button
                        type="button"
                        onClick={() => void copyCommand(execCmd)}
                        className="w-full flex items-center justify-between gap-2 rounded-md bg-[var(--cr-surface)] border border-[var(--cr-border)] px-2.5 py-1.5 font-mono text-[10px] text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:border-[var(--cr-border-accent)] transition cursor-pointer"
                      >
                        <span className="truncate">{copiedCmd === execCmd ? "Copied login command" : execCmd}</span>
                        <Copy className="w-3 h-3 shrink-0" />
                      </button>
                    )}
                  </div>
                );
              })}
            </div>
          </section>
        )}

        {(status?.recent_runs || []).length > 0 && (
          <section className="space-y-2.5">
            <h4 className="text-xs font-semibold text-[var(--cr-muted)]">Recent runs</h4>
            <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
              {(status?.recent_runs || []).map((run: RunItem) => (
                <div key={run.id} className="p-3.5 space-y-1.5 text-xs">
                  <div className="flex items-center justify-between">
                    <span className="font-mono font-semibold">{run.project_id}</span>
                    <span
                      className={`font-mono px-2 py-0.5 rounded text-[10px] ${
                        run.status === "succeeded"
                          ? "text-[var(--cr-muted)]"
                          : run.status === "running"
                          ? "bg-cyan-500/12 text-[#0891b2] dark:text-[#22d3ee]"
                          : "bg-red-500/15 text-[#dc2626] dark:text-[#ef4444]"
                      }`}
                    >
                      {run.status}
                    </span>
                  </div>
                  <div className="font-mono text-[11px] text-[var(--cr-muted)]">
                    {formatRouteBadge(run.role || "code", run.model, run.route_reason)} · {formatRelativeTime(run.started_at)} · {run.steps} {run.steps === 1 ? "step" : "steps"}
                  </div>
                  {run.verdict?.summary && (
                    <p className="text-[var(--cr-text)]/85">{sanitizeHumanText(run.verdict.summary)}</p>
                  )}
                  <div className="flex items-center gap-3 pt-0.5">
                    <button
                      type="button"
                      onClick={() => void openStepRail(run)}
                      className="text-[11px] font-mono text-[#0891b2] dark:text-[#22d3ee] hover:underline cursor-pointer"
                    >
                      Open Step Rail
                    </button>
                    {run.verdict?.artifact_id && (
                      <button
                        type="button"
                        onClick={() => void openArtifactInspector(run.verdict!.artifact_id!)}
                        className="text-[11px] font-mono text-[#0891b2] dark:text-[#22d3ee] hover:underline cursor-pointer"
                      >
                        Inspect bundle
                      </button>
                    )}
                  </div>
                </div>
              ))}
            </div>
          </section>
        )}
      </SlideDrawer>

      {/* Policy & Personal Scoreboard Drawer */}
      <PolicyDrawer
        open={policyDrawerOpen}
        onClose={() => setPolicyDrawerOpen(false)}
        projects={projects}
        availableModels={distinctModels}
        tanks={status?.tanks}
        initialProject={mountedProject}
        onChanged={() => void refreshAll()}
      />

      {/* Live Vertical Step Rail Modal */}
      {inspectedRun && (
        <StepRailModal
          run={inspectedRun}
          steps={inspectedSteps}
          steers={inspectedSteers}
          onClose={() => setInspectedRun(null)}
          onSteer={handleSteerRun}
          onCancel={handleCancelRun}
        />
      )}

      {/* Artifact Inspector Slide-Over Drawer */}
      <SlideDrawer
        open={Boolean(artifactModal)}
        onClose={() => setArtifactModal(null)}
        title={
          artifactModal ? (
            <>
              <Code2 className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee]" />
              <span>{artifactModal.bundle.project_id || "Artifact"}</span>
            </>
          ) : undefined
        }
        subtitle={
          artifactModal
            ? `${Object.keys(artifactModal.bundle.files || {}).length} verified file(s)`
            : undefined
        }
        headerActions={
          artifactModal ? (
            <Button
              variant="secondary"
              size="sm"
              onClick={() => downloadArtifactBundle(artifactModal.id, artifactModal.bundle)}
            >
              <Download className="w-3.5 h-3.5" /> Download
            </Button>
          ) : undefined
        }
      >
        {artifactModal && (
          <div className="space-y-4">
            <div className="flex items-center gap-1.5 overflow-x-auto pb-2 border-b border-[var(--cr-border)]">
              {artifactModal.bundle.diff_patch && (
                <button
                  type="button"
                  onClick={() => setArtifactModal({ ...artifactModal, activeTab: "__diff__" })}
                  className={`rounded-md px-2.5 py-1 text-xs font-mono transition cursor-pointer shrink-0 ${
                    artifactModal.activeTab === "__diff__"
                      ? "bg-[var(--cr-elevated)] text-[var(--cr-text)] font-semibold border border-[var(--cr-border-accent)]"
                      : "text-[var(--cr-muted)] hover:bg-[var(--cr-elevated)]"
                  }`}
                >
                  git diff
                </button>
              )}
              {Object.keys(artifactModal.bundle.files || {})
                .sort()
                .map((fname) => (
                  <button
                    key={fname}
                    type="button"
                    onClick={() => setArtifactModal({ ...artifactModal, activeTab: fname })}
                    className={`rounded-md px-2.5 py-1 text-xs font-mono transition cursor-pointer shrink-0 ${
                      artifactModal.activeTab === fname
                        ? "bg-[var(--cr-elevated)] text-[var(--cr-text)] font-semibold border border-[var(--cr-border-accent)]"
                        : "text-[var(--cr-muted)] hover:bg-[var(--cr-elevated)]"
                    }`}
                  >
                    {fname}
                  </button>
                ))}
            </div>

            {artifactModal.activeTab === "__diff__" && artifactModal.bundle.diff_patch && (
              <pre className="text-xs font-mono leading-relaxed rounded-lg bg-[var(--cr-bg)] border border-[var(--cr-border)] p-4 overflow-x-auto">
                {artifactModal.bundle.diff_patch.split("\n").map((line, i) => (
                  <div
                    key={i}
                    className={
                      line.startsWith("+") && !line.startsWith("+++")
                        ? "text-emerald-600 dark:text-emerald-400"
                        : line.startsWith("-") && !line.startsWith("---")
                        ? "text-red-600 dark:text-red-400"
                        : line.startsWith("@@")
                        ? "text-[#0891b2] dark:text-[#22d3ee]"
                        : ""
                    }
                  >
                    {line}
                  </div>
                ))}
              </pre>
            )}
            {artifactModal.activeTab !== "__diff__" && artifactModal.bundle.files?.[artifactModal.activeTab] && (
              <pre className="text-xs font-mono leading-relaxed rounded-lg bg-[var(--cr-bg)] border border-[var(--cr-border)] p-4 overflow-x-auto">
                {artifactModal.bundle.files[artifactModal.activeTab]}
              </pre>
            )}
            {artifactModal.bundle.sensors && artifactModal.bundle.sensors.length > 0 && (
              <div className="space-y-2">
                <h4 className="text-xs font-semibold text-[var(--cr-muted)]">Checks</h4>
                {artifactModal.bundle.sensors.map((s) => (
                  <details key={s.name} open className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3 space-y-1.5">
                    <summary className="flex items-center justify-between text-xs font-mono cursor-pointer select-none">
                      <span className="font-semibold">{s.name}</span>
                      <span className={s.passed ? "text-[#0891b2] dark:text-[#22d3ee]" : "text-[#dc2626] dark:text-[#ef4444]"}>
                        {s.passed ? "PASS" : "FAIL"} (exit {s.exit_code}, {formatHumanDuration(s.duration_ms)})
                      </span>
                    </summary>
                    {s.output && (
                      <pre className="text-[11px] font-mono whitespace-pre-wrap text-[var(--cr-muted)] pt-1">
                        {s.output}
                      </pre>
                    )}
                  </details>
                ))}
              </div>
            )}
          </div>
        )}
      </SlideDrawer>
    </div>
  );
}
