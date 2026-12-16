import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Activity, Brain, Command, Cpu, FolderKanban, GitBranch, Inbox as InboxIcon, Menu, MessageSquare, Plus, RefreshCw, Scale, Settings, SlidersHorizontal, Sparkles } from "lucide-react";
import { ApiError, apiFetch, ArtifactBundle, AuthInfo, ForgeChange, formatApiError, getRunSteps, getSavedToken, listForgeChanges, onConnectivityChange, onUnauthorized, Project, ProjectDetail, RunItem, RunSteer, RunStep, setConnectivityReconnecting, setSavedToken, StatusResponse, steerRun, StreamEventRecord, subscribeRealtime, TaskItem } from "./api";
import { clearActiveE2EEKey } from "./auth/passkey";
import { loadLocalSnapshot, saveLocalSnapshot, syncSnapshotFromServer } from "./sync/localStore";
import { NowRunningBar } from "./NowRunningBar";
import { InboxView } from "./components/InboxView";
import { SignInScreen } from "./components/SignInScreen";
import type { ArtifactModalState } from "./components/ArtifactDrawer";
import { buildGroupedModelOptions, Button, ChevronPulse, OculusBeam, Select, shortModelName, Toast } from "./ui";
import { ChatMessage, computeOutputTokensPerSec, runWithToast, View } from "./utils";

const StreamView = lazy(() => import("./components/StreamView"));
const ForgeView = lazy(() => import("./components/ForgeView"));
const ProjectsView = lazy(() => import("./components/ProjectsView"));
const PolicyDrawer = lazy(() => import("./PolicyDrawer"));
const SettingsDrawer = lazy(() => import("./SettingsDrawer"));
const StepRailModal = lazy(() => import("./StepRail"));
const CompareDrawer = lazy(() => import("./components/CompareDrawer"));
const BrainDrawer = lazy(() => import("./components/BrainDrawer"));
const ProjectDrawer = lazy(() => import("./components/ProjectDrawer"));
const QuotasDrawer = lazy(() => import("./components/QuotasDrawer"));
const ArtifactDrawer = lazy(() => import("./components/ArtifactDrawer"));
const PeekDialog = lazy(() => import("./components/PeekDialog"));
const SparkDialog = lazy(() => import("./components/AppDialogs").then((m) => ({ default: m.SparkDialog })));
const CommandPalette = lazy(() => import("./components/AppDialogs").then((m) => ({ default: m.CommandPalette })));
const ShortcutsDialog = lazy(() => import("./components/AppDialogs").then((m) => ({ default: m.ShortcutsDialog })));
const MobileMenuDialog = lazy(() => import("./components/AppDialogs").then((m) => ({ default: m.MobileMenuDialog })));

type PanelId = "runs" | "policy" | "settings" | "brain" | "compare" | "cmd" | "peek" | "shortcuts" | "mobileMenu" | "spark";

function mapStreamEvents(events: StreamEventRecord[]): ChatMessage[] {
  return events
    .filter((e) => e.kind === "user_msg" || e.kind === "assistant_msg")
    .map((e) => ({
      id: e.id,
      role: e.kind === "user_msg" ? "user" : "assistant",
      text: e.payload?.text || "",
      thinking: e.payload?.thinking,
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
      tokens_per_sec: computeOutputTokensPerSec({
        outputTokens: e.payload?.output_tokens,
        durationMs: e.payload?.duration_ms,
        ttftMs: e.payload?.ttft_ms,
        reportedTokPerSec: e.payload?.tokens_per_sec,
      }),
      tool_traces: e.payload?.tool_traces,
      attachments: e.payload?.attachments,
    }));
}

export default function App() {
  const [dark, setDark] = useState(() => { const s = localStorage.getItem("pantheon_theme"); return s ? s === "dark" : true; });
  const [view, setView] = useState<View>("stream");
  const [auth, setAuth] = useState<AuthInfo | null>(null);
  const [tokenInput, setTokenInput] = useState("");
  const [authError, setAuthError] = useState("");
  const [status, setStatus] = useState<StatusResponse | null>(null);
  const [inbox, setInbox] = useState<TaskItem[]>([]);
  const [inboxCursor, setInboxCursor] = useState(0);
  const [forgeChanges, setForgeChanges] = useState<ForgeChange[]>([]);
  const [projects, setProjects] = useState<Project[]>([]);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [mountedProject, setMountedProject] = useState("");
  const [autocompleteEnabled, setAutocompleteEnabled] = useState(() => localStorage.getItem("pantheon_autocomplete") !== "false");

  const [sseConnected, setSseConnected] = useState(false);
  const [realtimeConnected, setRealtimeConnected] = useState(false);
  const [apiReconnecting, setApiReconnecting] = useState(false);
  const [replicaSyncing, setReplicaSyncing] = useState(false);
  const [browserOffline, setBrowserOffline] = useState(() => (typeof navigator !== "undefined" ? !navigator.onLine : false));

  const [panel, setPanel] = useState<PanelId | null>(null);
  const [peekInitialQ, setPeekInitialQ] = useState("");
  const [inspectedRun, setInspectedRun] = useState<RunItem | null>(null);
  const [inspectedSteps, setInspectedSteps] = useState<RunStep[]>([]);
  const [inspectedSteers, setInspectedSteers] = useState<RunSteer[]>([]);
  const [inspectedLoadErr, setInspectedLoadErr] = useState<{ message: string; detail?: string } | null>(null);
  const [liveActiveSteps, setLiveActiveSteps] = useState<Record<string, RunStep>>({});
  const [selectedProject, setSelectedProject] = useState<ProjectDetail | null>(null);
  const [artifactModal, setArtifactModal] = useState<ArtifactModalState | null>(null);
  const [openCardMenuId, setOpenCardMenuId] = useState("");
  const [refreshingQuotas, setRefreshingQuotas] = useState(false);
  const [toast, setToast] = useState("");

  const composerInputRef = useRef<HTMLInputElement | null>(null);
  const gPressedRef = useRef(0);
  const undoRetryRef = useRef<(retryAfter?: boolean) => Promise<void>>(async () => {});
  const mountedProjectRef = useRef(mountedProject);
  const inspectedRunRef = useRef<RunItem | null>(inspectedRun);
  const selectedProjectRef = useRef<ProjectDetail | null>(selectedProject);
  const isStreamingRef = useRef(false);
  const realtimeConnectedRef = useRef(realtimeConnected);
  const prevRealtimeConnectedRef = useRef(false);
  const projectsRef = useRef<Project[]>(projects);
  const forgeChangesRef = useRef<ForgeChange[]>(forgeChanges);
  const statusRef = useRef<StatusResponse | null>(status);
  const rawEventsRef = useRef<StreamEventRecord[]>([]);
  const persistTimerRef = useRef<number | null>(null);

  mountedProjectRef.current = mountedProject;
  inspectedRunRef.current = inspectedRun;
  selectedProjectRef.current = selectedProject;
  isStreamingRef.current = messages.some((m) => m.streaming);
  realtimeConnectedRef.current = realtimeConnected;
  projectsRef.current = projects;
  forgeChangesRef.current = forgeChanges;
  statusRef.current = status;

  const schedulePersistReplica = useCallback(() => {
    if (persistTimerRef.current !== null) {
      window.clearTimeout(persistTimerRef.current);
    }
    persistTimerRef.current = window.setTimeout(() => {
      persistTimerRef.current = null;
      void saveLocalSnapshot({
        spaces: projectsRef.current,
        forgeChanges: forgeChangesRef.current,
        events: rawEventsRef.current,
        status: statusRef.current,
        updatedAt: Date.now(),
      });
    }, 120);
  }, []);

  useEffect(() => {
    return () => {
      if (persistTimerRef.current !== null) {
        window.clearTimeout(persistTimerRef.current);
      }
    };
  }, []);

  const showToast = useCallback((msg: string) => {
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 2400);
  }, []);

  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    localStorage.setItem("pantheon_theme", dark ? "dark" : "light");
  }, [dark]);

  const refreshStatus = useCallback(async () => {
    try {
      const st = await apiFetch<StatusResponse>("/api/v1/status");
      statusRef.current = st;
      setStatus(st);
      if (st.active_run_steps) setLiveActiveSteps((prev) => ({ ...prev, ...st.active_run_steps }));
      const curRun = inspectedRunRef.current;
      if (curRun && st.recent_runs) {
        const updated = st.recent_runs.find((r) => r.id === curRun.id);
        if (updated) setInspectedRun(updated);
      }
      schedulePersistReplica();
    } catch (err) { console.error("refresh status error:", err); }
  }, [schedulePersistReplica]);

  const refreshInbox = useCallback(async () => {
    try {
      const inb = await apiFetch<{ cards: TaskItem[] }>("/api/v1/inbox");
      setInbox(inb.cards || []);
    } catch (err) { console.error("refresh inbox error:", err); }
  }, []);

  const refreshForge = useCallback(async () => {
    try {
      const changes = await listForgeChanges();
      forgeChangesRef.current = changes;
      setForgeChanges(changes);
      schedulePersistReplica();
    } catch (err) { console.error("refresh forge error:", err); }
  }, [schedulePersistReplica]);

  const refreshProjects = useCallback(async () => {
    try {
      const projs = await apiFetch<{ projects: Project[] }>("/api/v1/projects");
      const list = projs.projects || [];
      projectsRef.current = list;
      setProjects(list);
      schedulePersistReplica();
    } catch (err) { console.error("refresh projects error:", err); }
  }, [schedulePersistReplica]);

  const refreshEvents = useCallback(async (projectId?: string) => {
    if (isStreamingRef.current) return;
    const pid = projectId !== undefined ? projectId : mountedProjectRef.current;
    try {
      const evs = await apiFetch<{ events: StreamEventRecord[] }>(`/api/v1/stream/events${pid ? `?project_id=${encodeURIComponent(pid)}` : ""}`);
      const list = evs.events || [];
      if (!pid) {
        rawEventsRef.current = list;
        schedulePersistReplica();
      }
      if (!isStreamingRef.current) {
        setMessages(mapStreamEvents(list));
      }
    } catch (err) { console.error("refresh events error:", err); }
  }, [schedulePersistReplica]);

  const syncReplicaSnapshot = useCallback(async () => {
    setReplicaSyncing(true);
    try {
      const res = await syncSnapshotFromServer("", getSavedToken());
      if (res.status === "updated" && res.snapshot) {
        const snap = res.snapshot;
        projectsRef.current = snap.spaces;
        forgeChangesRef.current = snap.forgeChanges;
        rawEventsRef.current = snap.events;
        setProjects(snap.spaces);
        setForgeChanges(snap.forgeChanges);
        if (snap.status) {
          statusRef.current = snap.status;
          setStatus(snap.status);
          if (snap.status.active_run_steps) {
            setLiveActiveSteps((prev) => ({ ...prev, ...snap.status!.active_run_steps }));
          }
        }
        if (!isStreamingRef.current) {
          const pid = mountedProjectRef.current;
          const visibleEvents = pid ? snap.events.filter((ev) => ev.project_id === pid) : snap.events;
          setMessages(mapStreamEvents(visibleEvents));
        }
      }
    } finally {
      setReplicaSyncing(false);
    }
  }, []);

  const refreshInspectedSteps = useCallback(async (runId: string) => {
    try {
      const res = await getRunSteps(runId);
      if (inspectedRunRef.current?.id === runId) {
        setInspectedSteps(res.steps);
        setInspectedSteers(res.steers);
      }
    } catch { /* keep last known steps */ }
  }, []);

  const refreshSelectedProject = useCallback(async (projectId: string) => {
    try {
      const detail = await apiFetch<ProjectDetail>(`/api/v1/projects/${encodeURIComponent(projectId)}`);
      if (selectedProjectRef.current?.project.id === projectId) {
        setSelectedProject(detail);
      }
    } catch { /* ignore if project was deleted */ }
  }, []);

  const refreshForgeAndStatus = useCallback(async () => {
    await Promise.all([refreshForge(), refreshStatus()]);
  }, [refreshForge, refreshStatus]);

  const refreshAll = useCallback(async () => {
    await Promise.all([refreshStatus(), refreshInbox(), refreshForge(), refreshProjects(), refreshEvents(mountedProject)]);
  }, [mountedProject, refreshEvents, refreshForge, refreshInbox, refreshProjects, refreshStatus]);

  useEffect(() => {
    let cancelled = false;
    const snapshotPromise = loadLocalSnapshot().then((snap) => {
      if (cancelled || !snap) return null;
      if (snap.spaces.length > 0 && projectsRef.current.length === 0) {
        projectsRef.current = snap.spaces;
        setProjects(snap.spaces);
      }
      if (snap.forgeChanges.length > 0 && forgeChangesRef.current.length === 0) {
        forgeChangesRef.current = snap.forgeChanges;
        setForgeChanges(snap.forgeChanges);
      }
      if (snap.events.length > 0 && rawEventsRef.current.length === 0) {
        rawEventsRef.current = snap.events;
        if (!isStreamingRef.current) {
          setMessages((prev) => (prev.length === 0 ? mapStreamEvents(snap.events) : prev));
        }
      }
      if (snap.status && !statusRef.current) {
        statusRef.current = snap.status;
        setStatus(snap.status);
        if (snap.status.active_run_steps) {
          setLiveActiveSteps((prev) => ({ ...snap.status!.active_run_steps, ...prev }));
        }
      }
      return snap;
    });

    void apiFetch<AuthInfo>("/api/v1/auth/me")
      .then((info) => {
        if (!cancelled) setAuth(info);
      })
      .catch(async (err: unknown) => {
        if (cancelled) return;
        const isNetworkFailure = err instanceof ApiError && err.code === "network_error";
        const cached = await snapshotPromise;
        if (!cancelled && isNetworkFailure && cached) {
          setAuth({ mode: "token", authenticated: true, login_url: "/api/v1/auth/oidc/login" });
          return;
        }
        if (!cancelled) {
          setAuth({ mode: "token", authenticated: false, login_url: "/api/v1/auth/oidc/login" });
        }
      });

    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    const offUnauth = onUnauthorized(() => {
      setAuth((prev) => (prev && !prev.authenticated ? prev : { mode: prev?.mode || "token", authenticated: false, login_url: prev?.login_url || "/api/v1/auth/oidc/login" }));
      setAuthError("Session expired. Sign in again.");
    });
    const offConn = onConnectivityChange(setApiReconnecting);
    const onOffline = () => setBrowserOffline(true);
    const onOnline = () => {
      setBrowserOffline(false);
      setConnectivityReconnecting(false);
      void syncReplicaSnapshot();
    };
    window.addEventListener("offline", onOffline);
    window.addEventListener("online", onOnline);
    return () => { offUnauth(); offConn(); window.removeEventListener("offline", onOffline); window.removeEventListener("online", onOnline); };
  }, [syncReplicaSnapshot]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    void syncReplicaSnapshot();
    void refreshAll();
  }, [auth?.authenticated, refreshAll, syncReplicaSnapshot]);

  useEffect(() => {
    const wasConnected = prevRealtimeConnectedRef.current;
    prevRealtimeConnectedRef.current = realtimeConnected;
    if (!wasConnected && realtimeConnected && auth?.authenticated) {
      void syncReplicaSnapshot();
    }
  }, [realtimeConnected, auth?.authenticated, syncReplicaSnapshot]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    return subscribeRealtime((pulse) => {
      switch (pulse.kind) {
        case "forge_updated":
          void refreshForge();
          break;
        case "run_updated":
          void Promise.all([refreshStatus(), refreshForge()]);
          if (inspectedRunRef.current && (!pulse.id || pulse.id === inspectedRunRef.current.id)) {
            void refreshInspectedSteps(inspectedRunRef.current.id);
          }
          if (selectedProjectRef.current && (!pulse.project_id || pulse.project_id === selectedProjectRef.current.project.id)) {
            void refreshSelectedProject(selectedProjectRef.current.project.id);
          }
          break;
        case "run_step":
          void Promise.all([refreshStatus(), refreshForge()]);
          if (inspectedRunRef.current && (!pulse.id || pulse.id === inspectedRunRef.current.id)) {
            void refreshInspectedSteps(inspectedRunRef.current.id);
          }
          break;
        case "inbox_updated":
          void Promise.all([refreshInbox(), refreshStatus()]);
          break;
        case "project_updated":
          void refreshProjects();
          if (selectedProjectRef.current && (!pulse.project_id || pulse.project_id === selectedProjectRef.current.project.id)) {
            void refreshSelectedProject(selectedProjectRef.current.project.id);
          }
          break;
        case "stream_event":
          if (!isStreamingRef.current && (!mountedProjectRef.current || !pulse.project_id || pulse.project_id === mountedProjectRef.current)) {
            void refreshEvents(mountedProjectRef.current);
          }
          break;
      }
    }, setRealtimeConnected);
  }, [auth?.authenticated, refreshEvents, refreshForge, refreshInbox, refreshInspectedSteps, refreshProjects, refreshSelectedProject, refreshStatus]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    const intervalMs = realtimeConnected ? 60_000 : 10_000;
    const id = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      void refreshStatus();
      if (!realtimeConnected) {
        void Promise.all([refreshInbox(), refreshForge()]);
      }
    }, intervalMs);
    return () => window.clearInterval(id);
  }, [auth?.authenticated, realtimeConnected, refreshForge, refreshInbox, refreshStatus]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    const tok = getSavedToken();
    const es = new EventSource(tok ? `/api/v1/agui/stream?token=${encodeURIComponent(tok)}` : "/api/v1/agui/stream");
    es.onopen = () => setSseConnected(true);
    es.onerror = () => setSseConnected(false);
    const onRefresh = () => { if (!realtimeConnectedRef.current) void refreshAll(); };
    const onStep = (ev: MessageEvent) => {
      try {
        const st = (JSON.parse(ev.data) as { data?: RunStep })?.data;
        if (!st?.run_id) return;
        setLiveActiveSteps((prev) => ({ ...prev, [st.run_id]: st }));
        setInspectedSteps((prev) => {
          const cur = inspectedRunRef.current;
          if (cur && cur.id !== st.run_id) return prev;
          const idx = prev.findIndex((x) => x.id === st.id);
          if (idx >= 0) { const next = [...prev]; next[idx] = st; return next; }
          return [...prev, st].sort((a, b) => a.seq - b.seq);
        });
      } catch { /* ignore */ }
    };
    ["INBOX_UPDATED", "RUN_FINISHED", "RUN_STARTED", "STATE_DELTA", "RUN_STEER_QUEUED"].forEach((ev) => es.addEventListener(ev, onRefresh));
    ["RUN_STEP_STARTED", "RUN_STEP_PROGRESS", "RUN_STEP_DONE"].forEach((ev) => es.addEventListener(ev, onStep));
    return () => { es.close(); setSseConnected(false); };
  }, [auth?.authenticated, refreshAll]);

  const forgeForgingCount = useMemo(
    () => forgeChanges.filter((c) => c.status === "forging").length,
    [forgeChanges]
  );

  const forgeWaitingCount = useMemo(
    () => forgeChanges.filter((c) => c.status === "gate" || c.status === "ready").length,
    [forgeChanges]
  );

  useEffect(() => {
    const prefix = forgeWaitingCount > 0 ? `(${forgeWaitingCount}) ` : "";
    const surfaceLabel =
      view === "forge"
        ? "Forge"
        : view === "inbox"
          ? "Inbox"
          : view === "projects"
            ? "Spaces"
            : mountedProject || "Stream";
    document.title = `${prefix}${surfaceLabel} - Pantheon`;
  }, [view, mountedProject, forgeWaitingCount]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") { e.preventDefault(); setPanel((p) => (p === "cmd" ? null : "cmd")); return; }
      if ((e.metaKey || e.ctrlKey) && e.key === "/") { e.preventDefault(); setPanel((p) => (p === "shortcuts" ? null : "shortcuts")); return; }
      if (e.altKey && !e.metaKey && !e.ctrlKey && view === "stream") {
        const k = e.key.toLowerCase();
        if (e.code === "KeyF" || k === "f" || e.key === "ƒ") { e.preventDefault(); setPanel((p) => (p === "peek" ? null : "peek")); return; }
        if (e.code === "KeyZ" || k === "z" || e.key === "Ω") { e.preventDefault(); void undoRetryRef.current(false); return; }
        if (e.code === "KeyR" || k === "r" || e.key === "®") { e.preventDefault(); void undoRetryRef.current(true); return; }
      }
      if (e.key === "Escape" && !e.defaultPrevented) {
        const closeOrder: Array<[boolean, () => void]> = [
          [panel === "cmd" || panel === "peek" || panel === "shortcuts" || panel === "spark", () => setPanel(null)],
          [Boolean(artifactModal), () => setArtifactModal(null)],
          [Boolean(inspectedRun), () => setInspectedRun(null)],
          [panel !== null, () => setPanel(null)],
          [Boolean(selectedProject), () => setSelectedProject(null)],
          [Boolean(openCardMenuId), () => setOpenCardMenuId("")],
        ];
        const hit = closeOrder.find(([active]) => active);
        if (hit) { e.preventDefault(); hit[1](); }
        return;
      }
      const target = e.target as HTMLElement | null;
      if (["INPUT", "TEXTAREA", "SELECT"].includes(target?.tagName || "") || target?.isContentEditable || e.metaKey || e.ctrlKey || e.altKey) return;
      const now = Date.now();
      if (e.key === "g") { gPressedRef.current = now; return; }
      if (now - gPressedRef.current < 900) {
        const gMap: Record<string, View> = { s: "stream", f: "forge", i: "inbox", p: "projects" };
        if (gMap[e.key]) { setView(gMap[e.key]); gPressedRef.current = 0; return; }
      }
      if (e.key === "1") setView("stream");
      else if (e.key === "2") setView("forge");
      else if (e.key === "3") setView("projects");
      else if (e.key === "4") setView("inbox");
      else if (view === "inbox" && e.key === "j") setInboxCursor((c) => Math.min(Math.max(inbox.length - 1, 0), c + 1));
      else if (view === "inbox" && e.key === "k") setInboxCursor((c) => Math.max(0, c - 1));
      else if (e.key === "?") { e.preventDefault(); setPanel((p) => (view === "stream" ? "peek" : p === "shortcuts" ? null : "shortcuts")); }
      else if (e.key === "f") { e.preventDefault(); setView("stream"); setPanel("peek"); }
      else if (e.key === "n") { e.preventDefault(); setPanel("spark"); }
      else if (e.key === "/") { e.preventDefault(); setView("stream"); window.setTimeout(() => composerInputRef.current?.focus(), 30); }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [view, inbox.length, panel, artifactModal, inspectedRun, selectedProject, openCardMenuId]);

  const handleTokenSignIn = async (e: FormEvent) => {
    e.preventDefault();
    setAuthError("");
    setSavedToken(tokenInput.trim());
    try {
      const info = await apiFetch<AuthInfo>("/api/v1/auth/me");
      if (info.authenticated) setAuth(info);
      else { setSavedToken(""); setAuthError("Token rejected by server."); }
    } catch { setSavedToken(""); setAuthError("Unable to validate token."); }
  };

  const handlePasskeySignInSuccess = useCallback(async () => {
    setAuthError("");
    try {
      const info = await apiFetch<AuthInfo>("/api/v1/auth/me");
      if (info.authenticated) {
        setAuth(info);
        return;
      }
      setAuth({ mode: auth?.mode || "token", authenticated: true, login_url: auth?.login_url || "/api/v1/auth/oidc/login" });
    } catch {
      setAuth({ mode: auth?.mode || "token", authenticated: true, login_url: auth?.login_url || "/api/v1/auth/oidc/login" });
    }
  }, [auth?.login_url, auth?.mode]);

  const openArtifactInspector = async (artifactId: string, preferredTab?: string) => {
    try {
      const bundle = await apiFetch<ArtifactBundle>(`/api/v1/artifacts/${encodeURIComponent(artifactId.replace(/^artifact:\/\//, ""))}`);
      const files = Object.keys(bundle.files || {}).sort();
      const activeTab = preferredTab && bundle.files && Object.prototype.hasOwnProperty.call(bundle.files, preferredTab) ? preferredTab : bundle.diff_patch ? "__diff__" : files[0] || "__sensors__";
      setArtifactModal({ id: artifactId, bundle, activeTab });
    } catch (err) { console.error("load artifact error:", err); }
  };

  const openStepRail = async (run: RunItem) => {
    setInspectedRun(run);
    setInspectedSteps([]);
    setInspectedSteers([]);
    setInspectedLoadErr(null);
    try {
      const res = await apiFetch<{ steps: RunStep[]; steers: RunSteer[] }>(`/api/v1/runs/${encodeURIComponent(run.id)}/steps`);
      setInspectedSteps(res.steps || []);
      setInspectedSteers(res.steers || []);
    } catch (err) {
      const parsed = formatApiError(err, "Failed to load run steps");
      setInspectedLoadErr({ message: parsed.message, detail: parsed.detail });
    }
  };

  const handleSteerRun = async (runId: string, message: string, immediate = false) => {
    await runWithToast(async () => {
      await steerRun(runId, message, immediate);
      if (inspectedRun?.id === runId) {
        const res = await getRunSteps(runId);
        setInspectedSteps(res.steps);
        setInspectedSteers(res.steers);
      }
      await refreshAll();
    }, "Steer failed", showToast);
  };

  const handleCancelRun = async (runId: string) => {
    await runWithToast(async () => {
      await apiFetch(`/api/v1/runs/${encodeURIComponent(runId)}/cancel`, { method: "POST", json: { reason: "cancelled from PWA" } });
      if (inspectedRun?.id === runId) setInspectedRun({ ...inspectedRun, status: "cancelled" });
      await refreshAll();
    }, "Cancel failed", showToast);
  };

  const handleSelectModel = (model: string) =>
    void runWithToast(async () => { await apiFetch("/api/v1/tanks/select", { method: "POST", json: { model } }); await refreshAll(); }, "Model switch failed", showToast);

  const handleRefreshQuotas = async () => {
    if (refreshingQuotas) return;
    setRefreshingQuotas(true);
    await runWithToast(async () => { await apiFetch("/api/v1/tanks/refresh", { method: "POST" }); await refreshAll(); }, "Quota refresh failed", showToast);
    setRefreshingQuotas(false);
  };

  const openProjectDetail = async (id: string) => {
    await runWithToast(async () => { setSelectedProject(await apiFetch<ProjectDetail>(`/api/v1/projects/${encodeURIComponent(id)}`)); }, "Failed to load project", showToast);
  };

  const toggleAutocomplete = useCallback(() => {
    setAutocompleteEnabled((prev) => {
      const next = !prev;
      localStorage.setItem("pantheon_autocomplete", next ? "true" : "false");
      showToast(next ? "Autocomplete on" : "Autocomplete off");
      return next;
    });
  }, [showToast]);

  const distinctModels = useMemo(() => {
    const set = new Set<string>();
    if (status?.foreground_model) set.add(status.foreground_model);
    for (const t of status?.tanks || []) if (t.enabled) set.add(t.logical_model);
    return Array.from(set);
  }, [status]);

  const groupedModelOptions = useMemo(() => buildGroupedModelOptions(distinctModels, status?.tanks), [distinctModels, status?.tanks]);
  const headerProjectOptions = useMemo(() => [
    { value: "", label: "global", title: "Global stream" },
    ...projects.map((p) => ({ value: p.id, label: `/in ${p.id}`, sublabel: p.name !== p.id ? p.name : undefined, title: `${p.id} (${p.name})` })),
  ], [projects]);

  const commandActions = useMemo(() => [
    { label: "Go to Stream (1)", group: "Navigation", run: () => setView("stream") },
    { label: "Go to Forge (2)", group: "Navigation", run: () => setView("forge") },
    { label: "Manage Spaces (G P)", group: "Navigation", run: () => setView("projects") },
    { label: "Open Inbox (G I)", group: "Navigation", run: () => setView("inbox") },
    { label: "Keyboard Shortcuts (?)", group: "Help", run: () => setPanel("shortcuts") },
    { label: "Capture New Spark (n)", group: "Actions", run: () => setPanel("spark") },
    { label: "Compare Two Models Side by Side", group: "Actions", run: () => setPanel("compare") },
    { label: "Open Brain", group: "Actions", run: () => setPanel("brain") },
    { label: "Open Policy & Scoreboard", group: "Actions", run: () => setPanel("policy") },
    { label: "Open Quotas", group: "Actions", run: () => setPanel("runs") },
    { label: "Open Settings", group: "Actions", run: () => setPanel("settings") },
    { label: "Refresh Subscription and Flat-Rate Quotas", group: "Actions", run: () => void handleRefreshQuotas() },
    { label: "Toggle Light / Dark Theme", group: "Actions", run: () => setDark((d) => !d) },
    { label: `Toggle Autocomplete (${autocompleteEnabled ? "on" : "off"})`, group: "Actions", run: toggleAutocomplete },
    { label: "Refresh project memory", group: "Brain", run: () => void apiFetch("/api/v1/brain/reflect", { method: "POST", json: { project_id: mountedProject } }) },
    ...distinctModels.map((m) => ({ label: `Switch Foreground Model -> ${m}`, group: "Models", run: () => handleSelectModel(m) })),
  ], [autocompleteEnabled, distinctModels, mountedProject, toggleAutocomplete]);

  if (auth === null) return <div className="min-h-dvh flex items-center justify-center bg-[var(--stone-0)] text-[var(--ink-primary)] p-6"><OculusBeam variant="shaft" tone="oculus" label="Connecting to Pantheon" /></div>;
  if (!auth.authenticated) return <SignInScreen auth={auth} tokenInput={tokenInput} authError={authError} onTokenChange={setTokenInput} onSubmit={handleTokenSignIn} onPasskeySuccess={handlePasskeySignInSuccess} />;

  const navItems: Array<{ id: View; label: string; keyHint: string; icon: ReactNode; badge?: number; live?: boolean }> = [
    { id: "stream", label: "Stream", keyHint: "1", icon: <MessageSquare className="w-4 h-4" /> },
    { id: "forge", label: "Forge", keyHint: "2", icon: <GitBranch className="w-4 h-4" />, badge: forgeWaitingCount, live: forgeForgingCount > 0 },
  ];

  const secondaryViews: Array<{ id: View; label: string; icon: ReactNode; badge?: number }> = [
    { id: "projects", label: "Spaces", icon: <FolderKanban className="w-3.5 h-3.5" /> },
    { id: "inbox", label: "Inbox", icon: <InboxIcon className="w-3.5 h-3.5" /> },
  ];

  const railTools: Array<{ id: PanelId; label: string; icon: ReactNode; badge?: number }> = [
    { id: "brain", label: "Brain", icon: <Brain className="w-3.5 h-3.5" /> },
    { id: "compare", label: "Compare", icon: <Scale className="w-3.5 h-3.5" /> },
    { id: "policy", label: "Policy", icon: <SlidersHorizontal className="w-3.5 h-3.5" /> },
    { id: "runs", label: "Quotas", icon: <Activity className="w-3.5 h-3.5" />, badge: status?.active_runs || 0 },
  ];

  const liveConnected = realtimeConnected || sseConnected;
  const closePanel = () => setPanel(null);
  const viewFallback = <OculusBeam variant="shaft" tone="oculus" label="Loading view" />;
  const viewTitle = view === "projects" ? "Spaces" : view === "forge" ? "Forge" : view === "inbox" ? "Inbox" : "Stream";

  return (
    <div className="h-[100dvh] w-full overflow-hidden flex flex-col md:flex-row bg-[#f7f7f5] dark:bg-[#0a0b0e] text-[var(--ink-primary)]">
      <aside className="hidden md:flex md:w-56 md:flex-col border-r border-[var(--hairline)] bg-[var(--stone-1)] p-3 justify-between">
        <div>
          <div className="flex items-center justify-between px-2 pb-3 mb-3 border-b border-[var(--hairline)]">
            <div className="flex items-center gap-2.5"><img src="/icon.svg" alt="Pantheon" className="w-6 h-6" /><span className="font-display text-sm font-semibold tracking-tight text-[var(--ink-primary)]">Pantheon</span></div>
            {!liveConnected && <span className="text-[10px] font-mono text-[var(--amber)]">Reconnecting</span>}
          </div>
          <div className="flex gap-1.5 mb-4">
            <Button variant="primary" size="sm" onClick={() => setPanel("spark")} title="Capture Spark (n)" className="flex-1"><Sparkles className="w-3.5 h-3.5" /> Spark</Button>
            <Button variant="secondary" size="sm" onClick={() => setPanel("cmd")} title="Command Palette (Cmd/Ctrl+K)" className="px-2.5"><Command className="w-3.5 h-3.5" /></Button>
            <Button variant="secondary" size="sm" onClick={() => setPanel("shortcuts")} title="Keyboard Shortcuts (Cmd/Ctrl+/ or ?)" className="px-2.5 font-mono">?</Button>
          </div>
          <nav className="space-y-0.5">
            {navItems.map((item) => (
              <button key={item.id} type="button" onClick={() => setView(item.id)} title={`${item.label} (${item.keyHint})`} className={`w-full flex items-center justify-between px-2.5 py-2 text-sm font-medium border-l-2 transition-colors duration-120 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] cursor-pointer ${view === item.id ? "border-[var(--oculus)] bg-[var(--stone-2)] text-[var(--ink-primary)]" : "border-transparent text-[var(--ink-secondary)] hover:bg-[var(--stone-2)]/60 hover:text-[var(--ink-primary)]"}`}>
                <span className="flex items-center gap-2.5">{item.icon}{item.label}</span>
                <span className="flex items-center gap-1.5">
                  {item.live && <ChevronPulse tone="oculus" className="text-xs" />}
                  {item.badge ? <span className="text-[11px] font-mono tabular-nums px-1.5 py-0.5 border border-[var(--amber)]/35 bg-[var(--amber)]/12 text-[var(--amber)]">{item.badge}</span> : null}
                </span>
              </button>
            ))}
          </nav>
          <div className="mt-4 pt-4 border-t border-[var(--hairline)] space-y-0.5">
            {secondaryViews.map((sec) => (
              <button key={sec.id} type="button" onClick={() => setView(sec.id)} className={`w-full flex items-center justify-between px-2.5 py-1.5 text-xs font-medium border-l-2 transition-colors duration-120 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] cursor-pointer ${view === sec.id ? "border-[var(--oculus)] bg-[var(--stone-2)] text-[var(--ink-primary)]" : "border-transparent text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]/70"}`}>
                <span className="flex items-center gap-2.5">{sec.icon}{sec.label}</span>
                {sec.badge ? <span className="font-mono text-[10px] tabular-nums px-1.5 py-0.5 border border-[var(--amber)]/35 bg-[var(--amber)]/12 text-[var(--amber)]">{sec.badge}</span> : null}
              </button>
            ))}
            {railTools.map((tool) => (
              <button key={tool.id} type="button" onClick={() => setPanel(tool.id)} className="w-full flex items-center justify-between px-2.5 py-1.5 text-xs font-medium text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]/70 transition-colors duration-120 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] cursor-pointer">
                <span className="flex items-center gap-2.5">{tool.icon}{tool.label}</span>
                {tool.badge ? <span className="font-mono text-[10px] tabular-nums px-1.5 py-0.5 border border-[var(--oculus)]/35 bg-[var(--oculus-dim)] text-[var(--oculus)]">{tool.badge}</span> : null}
              </button>
            ))}
          </div>
        </div>
        <div className="space-y-2 pt-3 border-t border-[var(--hairline)]">
          {(status?.foreground_model || status?.version) && (
            <div className="px-2.5 text-[11px] text-[var(--ink-muted)] space-y-0.5">
              {status?.foreground_model && <div className="flex items-center gap-1.5 font-mono truncate" title={status.foreground_model}><Cpu className="w-3 h-3 shrink-0 text-[var(--ink-secondary)]" /><span className="truncate">{shortModelName(status.foreground_model)}</span></div>}
              {status?.version && <div className="font-mono text-[10px]">{status.version}</div>}
            </div>
          )}
          <button type="button" onClick={() => setPanel("settings")} className="w-full flex items-center justify-between px-2.5 py-1.5 text-xs font-medium text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]/70 transition-colors duration-120 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] cursor-pointer">
            <span className="flex items-center gap-2.5"><Settings className="w-3.5 h-3.5" /> Settings</span>
            <span className="font-mono text-[10px] text-[var(--ink-muted)]">Cmd+K</span>
          </button>
        </div>
      </aside>

      <div className="flex-1 flex flex-col min-h-0 h-full overflow-hidden">
        <header className="cr-safe-top shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)] px-3 sm:px-4">
          <div className="h-12 flex items-center justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0">
              <img src="/icon.svg" alt="Pantheon" className="md:hidden w-5 h-5 shrink-0" />
              <h2 className="font-display text-sm font-semibold">{viewTitle}</h2>
              {(view === "stream" || view === "forge") && <Select size="sm" value={mountedProject} onChange={setMountedProject} options={headerProjectOptions} className="w-36 sm:w-44" ariaLabel="Active space" />}
            </div>
            <div className="flex items-center gap-1 sm:gap-2">
              {distinctModels.length > 0 && (
                <>
                  <button type="button" onClick={() => setPanel("cmd")} className="sm:hidden cr-press h-8 inline-flex items-center gap-1.5 text-[11px] font-mono border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2.5 text-[var(--ink-primary)] max-w-36 truncate">
                    <Cpu className="w-3 h-3 text-[var(--oculus)] shrink-0" /><span className="truncate">{shortModelName(status?.foreground_model)}</span>
                  </button>
                  <Select size="sm" align="right" value={status?.foreground_model || ""} onChange={(val) => { handleSelectModel(val); showToast(`Voice: ${shortModelName(val)}`); }} options={groupedModelOptions} className="hidden sm:block w-52" title={status?.status_line} ariaLabel="Foreground model" />
                </>
              )}
              <button type="button" onClick={() => setPanel("spark")} className="md:hidden cr-press min-w-[44px] min-h-[44px] inline-flex items-center justify-center text-[var(--oculus)] cursor-pointer" aria-label="New Spark"><Plus className="w-5 h-5" /></button>
              <button type="button" onClick={() => setPanel("mobileMenu")} className="md:hidden cr-press min-w-[44px] min-h-[44px] inline-flex items-center justify-center text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer" aria-label="Controls and settings"><Menu className="w-5 h-5" /></button>
              <Button variant="secondary" size="sm" onClick={() => setPanel("compare")} className="hidden sm:inline-flex"><Scale className="w-3.5 h-3.5" /> Compare</Button>
              <Button variant="ghost" size="sm" onClick={() => void refreshAll()} className="hidden sm:inline-flex px-2" title="Refresh"><RefreshCw className="w-3.5 h-3.5" /></Button>
            </div>
          </div>
        </header>

        {(browserOffline || apiReconnecting || replicaSyncing) && (
          <div className="shrink-0 bg-[var(--stone-1)] border-b border-[var(--hairline)]">
            <OculusBeam variant="hairline" tone={browserOffline ? "amber" : "oculus"} thickness={1} />
            {(browserOffline || apiReconnecting) && (
              <div className="px-4 py-1 flex items-center justify-between gap-2 text-[11px] font-mono text-[var(--amber)]">
                <span>{browserOffline ? "Offline replica active" : "Reconnecting live sync"}</span>
                <button type="button" onClick={() => { void syncReplicaSnapshot(); void refreshAll(); }} className="text-[11px] underline underline-offset-2 hover:opacity-80 cursor-pointer">Retry now</button>
              </div>
            )}
          </div>
        )}

        <NowRunningBar runs={status?.recent_runs || []} activeSteps={liveActiveSteps} onInspect={(r) => void openStepRail(r)} onSteer={handleSteerRun} onCancel={handleCancelRun} />

        <main className={view === "forge" ? "flex-1 min-h-0 overflow-hidden" : "flex-1 overflow-y-auto pb-20 md:pb-6"}>
          {view === "stream" && (
            <Suspense fallback={viewFallback}>
              <StreamView messages={messages} setMessages={setMessages} mountedProject={mountedProject} projects={projects} foregroundModel={status?.foreground_model} autocompleteEnabled={autocompleteEnabled} peekOpen={panel === "peek"} composerInputRef={composerInputRef} undoRetryRef={undoRetryRef} onOpenPeek={(q) => { if (q) setPeekInitialQ(q); setPanel("peek"); }} onRefresh={refreshAll} showToast={showToast} />
            </Suspense>
          )}
          {view === "forge" && (
            <Suspense fallback={viewFallback}>
              <ForgeView
                changes={forgeChanges}
                projects={projects}
                mountedProject={mountedProject}
                runs={status?.recent_runs || []}
                activeSteps={liveActiveSteps}
                availableModels={distinctModels}
                tanks={status?.tanks}
                onRefresh={refreshForgeAndStatus}
                onOpenStepRail={(r) => void openStepRail(r)}
                onSteerRun={handleSteerRun}
                onCancelRun={handleCancelRun}
                onGoToStream={(spaceId) => {
                  if (spaceId !== undefined) setMountedProject(spaceId);
                  setView("stream");
                }}
                showToast={showToast}
              />
            </Suspense>
          )}
          {view === "inbox" && (
            <InboxView inbox={inbox} inboxCursor={inboxCursor} setInboxCursor={setInboxCursor} status={status} openCardMenuId={openCardMenuId} setOpenCardMenuId={setOpenCardMenuId} onOpenSpark={() => setPanel("spark")} onRefresh={refreshAll} onOpenArtifact={(id, tab) => void openArtifactInspector(id, tab)} onOpenStepRail={(r) => void openStepRail(r)} showToast={showToast} />
          )}
          {view === "projects" && (
            <Suspense fallback={viewFallback}>
              <ProjectsView projects={projects} inbox={inbox} onOpenSpark={() => setPanel("spark")} onOpenProject={(id) => void openProjectDetail(id)} />
            </Suspense>
          )}
        </main>

        <nav className="md:hidden shrink-0 border-t border-[var(--hairline)] bg-[var(--stone-1)] flex justify-around cr-safe-bottom z-20">
          {navItems.map((item) => {
            const active = view === item.id;
            return (
              <button key={item.id} onClick={() => setView(item.id)} className={`cr-press relative flex-1 min-h-[52px] flex flex-col items-center justify-center gap-0.5 text-[11px] font-medium ${active ? "text-[var(--oculus)]" : "text-[var(--ink-secondary)]"}`}>
                {active && <span className="absolute top-0 inset-x-8 h-[2px] bg-[var(--oculus)]" />}
                <span className="relative flex items-center gap-1">
                  {item.icon}
                  {item.live && <ChevronPulse tone="oculus" className="text-[11px]" />}
                  {item.badge ? <span className="absolute -top-1.5 -right-3.5 text-[9px] font-mono tabular-nums px-1 border border-[var(--amber)]/40 bg-[var(--amber)] text-[var(--stone-0)] font-semibold">{item.badge}</span> : null}
                </span>
                <span>{item.label}</span>
              </button>
            );
          })}
        </nav>

        <Toast message={toast} onDismiss={() => setToast("")} />
      </div>

      <Suspense fallback={null}>
        {panel === "peek" && <PeekDialog open initialQuestion={peekInitialQ} onInitialConsumed={() => setPeekInitialQ("")} mountedProject={mountedProject} foregroundModel={status?.foreground_model} onClose={closePanel} onPromoted={refreshAll} showToast={showToast} />}
        {panel === "mobileMenu" && (
          <MobileMenuDialog
            open
            onClose={closePanel}
            items={[
              ...secondaryViews.map((sec) => ({ label: sec.label, icon: sec.icon, run: () => setView(sec.id) })),
              ...railTools.map((t) => ({ label: t.label, icon: t.icon, run: () => setPanel(t.id) })),
              { label: "Settings", icon: <Settings className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("settings") },
              { label: "Shortcuts", icon: <Command className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("shortcuts") },
              { label: "Refresh", icon: <RefreshCw className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => void refreshAll() },
            ]}
          />
        )}
        {panel === "cmd" && <CommandPalette open onClose={closePanel} actions={commandActions} />}
        {panel === "shortcuts" && <ShortcutsDialog open onClose={closePanel} />}
        {panel === "spark" && <SparkDialog open onClose={closePanel} onCreated={async () => { setView("inbox"); await refreshAll(); }} showToast={showToast} />}
        {panel === "compare" && <CompareDrawer open onClose={closePanel} distinctModels={distinctModels} groupedModelOptions={groupedModelOptions} projects={projects} mountedProject={mountedProject} onRefresh={refreshAll} showToast={showToast} />}
        {panel === "brain" && <BrainDrawer open onClose={closePanel} projects={projects} mountedProject={mountedProject} showToast={showToast} />}
        {selectedProject && <ProjectDrawer project={selectedProject} onClose={() => setSelectedProject(null)} onOpenInStream={(id) => { setMountedProject(id); setSelectedProject(null); setView("stream"); }} onReloadProject={openProjectDetail} onRefresh={refreshAll} onDeletedProject={(pid) => { if (mountedProject === pid) setMountedProject(""); setSelectedProject(null); }} onOpenArtifact={(id) => void openArtifactInspector(id)} onOpenStepRail={(r) => void openStepRail(r)} showToast={showToast} />}
        {panel === "runs" && <QuotasDrawer open onClose={closePanel} status={status} refreshingQuotas={refreshingQuotas} onRefreshQuotas={() => void handleRefreshQuotas()} onOpenStepRail={(r) => void openStepRail(r)} onOpenArtifact={(id) => void openArtifactInspector(id)} />}
        {panel === "policy" && <PolicyDrawer open onClose={closePanel} closeOnEscape={false} projects={projects} availableModels={distinctModels} tanks={status?.tanks} initialProject={mountedProject} onChanged={() => void refreshAll()} />}
        {panel === "settings" && (
          <SettingsDrawer
            open
            onClose={closePanel}
            closeOnEscape={false}
            dark={dark}
            onSetDark={setDark}
            autocompleteEnabled={autocompleteEnabled}
            onSetAutocomplete={(enabled) => { setAutocompleteEnabled(enabled); localStorage.setItem("pantheon_autocomplete", enabled ? "true" : "false"); }}
            sseConnected={liveConnected}
            status={status}
            auth={auth}
            onTokenSaved={() => void refreshAll()}
            onSignOut={() => { clearActiveE2EEKey(); setSavedToken(""); closePanel(); void fetch("/api/v1/auth/logout", { method: "POST", credentials: "same-origin" }).catch(() => null).finally(() => window.location.reload()); }}
          />
        )}
        {inspectedRun && <StepRailModal run={inspectedRun} steps={inspectedSteps} steers={inspectedSteers} loadError={inspectedLoadErr} onRetryLoad={() => void openStepRail(inspectedRun)} zIndexClass="z-[55]" closeOnEscape={false} onClose={() => { setInspectedRun(null); setInspectedLoadErr(null); }} onSteer={handleSteerRun} onCancel={handleCancelRun} />}
        {artifactModal && <ArtifactDrawer modal={artifactModal} onChangeTab={(activeTab) => setArtifactModal((m) => (m ? { ...m, activeTab } : null))} onClose={() => setArtifactModal(null)} />}
      </Suspense>
    </div>
  );
}
