import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Activity,
  ArrowLeft,
  Check,
  Code2,
  ExternalLink,
  GitBranch,
  GitFork,
  MessageSquare,
  Pause,
  Play,
  RotateCcw,
  Search,
  Shield,
  ShieldAlert,
  Trash2,
  X,
} from "lucide-react";
import {
  abandonForgeChange,
  artifactDownloadUrl,
  ForgeChange,
  ForgeChangeStatus,
  ForgeCheckpoint,
  ForgeXRayEvent,
  ForgeXRayKind,
  forkForgeChange,
  freezeForgeChange,
  landForgeChange,
  listForgeCheckpoints,
  listForgeXRay,
  Project,
  resolveForgeChange,
  resumeForgeChange,
  RunItem,
  RunStep,
  searchSpaceSymbols,
  SpaceSymbol,
  Tank,
  undoForgeChange,
} from "../api";
import { buildGroupedModelOptions, Button, ChevronPulse, OculusBeam, OculusBeamText, SegmentedTabs, Select } from "../ui";
import { formatElapsed, formatFileSize, formatRelativeTime, formatRouteBadge, runWithToast } from "../utils";

export interface ForgeViewProps {
  changes: ForgeChange[];
  projects: Project[];
  mountedProject: string;
  runs: RunItem[];
  activeSteps: Record<string, RunStep>;
  availableModels?: string[];
  tanks?: Tank[];
  onRefresh: () => Promise<void>;
  onOpenStepRail: (run: RunItem) => void;
  onCancelRun: (runId: string) => Promise<void>;
  onGoToStream: (spaceId?: string) => void;
  showToast: (msg: string) => void;
}

type StatusFilter = "" | "active" | ForgeChangeStatus;
type DiffMode = "ast" | "raw";
type InspectorMode = "ast" | "raw" | "xray";
type ForgingMode = "steps" | "xray";

const ACTIVE_STATUSES = new Set<ForgeChangeStatus>(["forging", "frozen", "gate", "ready", "conflict"]);

const STATUS_LABELS: Record<ForgeChangeStatus, string> = {
  forging: "Forging",
  frozen: "Paused 0 MB RAM",
  gate: "Gate",
  ready: "Ready",
  landed: "Landed",
  abandoned: "Abandoned",
  conflict: "Conflict",
};

function StatusGlyph({ status }: { status: ForgeChangeStatus }) {
  if (status === "forging") {
    return <ChevronPulse tone="oculus" className="text-xs" />;
  }
  if (status === "frozen") {
    return (
      <span aria-hidden="true" className="font-mono text-xs leading-none text-sky-600 dark:text-sky-300 shrink-0">
        ⏸
      </span>
    );
  }
  if (status === "gate" || status === "ready") {
    return (
      <span aria-hidden="true" className="font-mono text-xs leading-none text-[var(--amber)] shrink-0">
        ◆
      </span>
    );
  }
  if (status === "landed") {
    return (
      <span aria-hidden="true" className="font-mono text-xs leading-none text-emerald-600 dark:text-emerald-400 shrink-0">
        ✓
      </span>
    );
  }
  return (
    <span aria-hidden="true" className="font-mono text-xs leading-none text-[var(--crimson)] shrink-0">
      ⊘
    </span>
  );
}

function StatusBadge({ status }: { status: ForgeChangeStatus }) {
  const tone =
    status === "forging"
      ? "border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)]"
      : status === "frozen"
        ? "border-sky-400/45 bg-sky-400/12 text-sky-700 dark:text-sky-300"
        : status === "gate" || status === "ready"
          ? "border-[var(--amber)]/40 bg-[var(--amber)]/12 text-[var(--amber)]"
          : status === "landed"
            ? "border-emerald-500/35 bg-emerald-500/12 text-emerald-700 dark:text-emerald-400"
            : "border-[var(--crimson)]/40 bg-[var(--crimson)]/10 text-[var(--crimson)]";

  return (
    <span className={`inline-flex items-center gap-1.5 px-2 py-0.5 border font-mono text-[11px] uppercase tracking-wider ${tone}`}>
      <StatusGlyph status={status} />
      <span>{STATUS_LABELS[status]}</span>
    </span>
  );
}

function CheckpointBadge({ checkpoint }: { checkpoint: ForgeCheckpoint }) {
  const shortHash = checkpoint.blake3_hash ? checkpoint.blake3_hash.slice(0, 10) : "";
  const kindLabel = (checkpoint.kind || "workspace").toUpperCase();
  const sizeLabel = checkpoint.size_bytes > 0 ? formatFileSize(checkpoint.size_bytes) : "";
  return (
    <span
      title={`Checkpoint ${checkpoint.id}${checkpoint.blake3_hash ? ` blake3:${checkpoint.blake3_hash}` : ""}`}
      className="inline-flex items-center gap-1.5 px-2 py-0.5 border border-sky-400/40 bg-sky-400/10 text-sky-700 dark:text-sky-300 font-mono text-[11px] tabular-nums"
    >
      <span className="uppercase tracking-wider font-semibold">{kindLabel}</span>
      {shortHash && <span className="text-[var(--ink-secondary)] dark:text-sky-200/80">{shortHash}</span>}
      {sizeLabel && <span className="text-[10px] text-[var(--ink-muted)]">{sizeLabel}</span>}
    </span>
  );
}

function DiffLines({ content }: { content: string }) {
  const lines = useMemo(() => content.split("\n"), [content]);

  return (
    <div className="border border-[var(--hairline)] bg-[var(--stone-0)] overflow-x-auto">
      <div className="min-w-max py-2 font-mono text-xs leading-5">
        {lines.map((line, i) => {
          const isAdd = line.startsWith("+") && !line.startsWith("+++");
          const isDel = line.startsWith("-") && !line.startsWith("---");
          const isHunk =
            line.startsWith("@@") ||
            line.startsWith("diff ") ||
            line.startsWith("+++") ||
            line.startsWith("---") ||
            line.startsWith("===");

          const rowTone = isAdd
            ? "bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
            : isDel
              ? "bg-[var(--crimson)]/10 text-[var(--crimson)]"
              : isHunk
                ? "bg-[var(--oculus-dim)] text-[var(--oculus)] font-medium"
                : "text-[var(--ink-primary)]/85";

          return (
            <div key={i} className={`flex px-3 ${rowTone}`}>
              <span className="w-10 pr-3 shrink-0 select-none text-right text-[10px] text-[var(--ink-muted)] tabular-nums">
                {i + 1}
              </span>
              <span className="whitespace-pre">{line || " "}</span>
            </div>
          );
        })}
      </div>
    </div>
  );
}

function formatXRayTimestamp(ts: string): string {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  const ss = String(d.getSeconds()).padStart(2, "0");
  return `${hh}:${mm}:${ss}`;
}

function XRayKindPill({ kind }: { kind: ForgeXRayKind }) {
  if (kind === "blocked") {
    return (
      <span className="inline-flex items-center gap-1 px-1.5 py-0.5 border border-[var(--crimson)]/50 bg-[var(--crimson)]/15 text-[var(--crimson)] font-mono text-[10px] font-semibold uppercase tracking-wider shrink-0">
        <ShieldAlert className="w-3 h-3 shrink-0" />
        <span>Blocked</span>
      </span>
    );
  }
  if (kind === "net") {
    return (
      <span className="inline-flex items-center px-1.5 py-0.5 border border-[var(--amber)]/40 bg-[var(--amber)]/12 text-[var(--amber)] font-mono text-[10px] uppercase tracking-wider shrink-0">
        Net
      </span>
    );
  }
  if (kind === "exec") {
    return (
      <span className="inline-flex items-center px-1.5 py-0.5 border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)] font-mono text-[10px] uppercase tracking-wider shrink-0">
        Exec
      </span>
    );
  }
  return (
    <span className="inline-flex items-center px-1.5 py-0.5 border border-[var(--hairline-strong)] bg-[var(--stone-2)] text-[var(--ink-secondary)] font-mono text-[10px] uppercase tracking-wider shrink-0">
      File
    </span>
  );
}

function XRayTelemetryPanel({
  events,
  loading,
  error,
}: {
  events: ForgeXRayEvent[];
  loading: boolean;
  error: string;
}) {
  if (loading && events.length === 0) {
    return (
      <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-5 space-y-2">
        <OculusBeam variant="hairline" tone="oculus" thickness={2} />
        <div className="font-mono text-xs text-[var(--ink-muted)]">Loading kernel X-Ray telemetry</div>
      </div>
    );
  }
  if (error) {
    return (
      <div className="border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 p-4 font-mono text-xs text-[var(--crimson)]">
        {error}
      </div>
    );
  }
  if (events.length === 0) {
    return (
      <div className="border border-dashed border-[var(--hairline)] bg-[var(--stone-0)] p-6 text-center font-mono text-xs text-[var(--ink-muted)]">
        No kernel X-Ray events recorded for this change
      </div>
    );
  }
  const blockedCount = events.filter((ev) => ev.kind === "blocked").length;
  return (
    <div className="border border-[var(--hairline)] bg-[var(--stone-0)] overflow-x-auto">
      <div className="flex items-center justify-between gap-2 px-3 py-2 border-b border-[var(--hairline)] bg-[var(--stone-1)] font-mono text-[11px]">
        <span className="text-[var(--ink-secondary)] tabular-nums">
          {events.length} {events.length === 1 ? "event" : "events"}
        </span>
        {blockedCount > 0 && (
          <span className="inline-flex items-center gap-1 px-1.5 py-0.5 border border-[var(--crimson)]/50 bg-[var(--crimson)]/15 text-[var(--crimson)] text-[10px] font-semibold uppercase tracking-wider tabular-nums">
            <ShieldAlert className="w-3 h-3 shrink-0" />
            <span>{blockedCount} blocked</span>
          </span>
        )}
      </div>
      <div className="min-w-[560px] divide-y divide-[var(--hairline)] font-mono text-xs">
        <div className="grid grid-cols-[72px_92px_76px_minmax(110px,1fr)_minmax(140px,1.4fr)_minmax(120px,1.4fr)] gap-2 px-3 py-1.5 bg-[var(--stone-1)]/60 text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
          <span>Time</span>
          <span>Kind</span>
          <span>Source</span>
          <span>Binary</span>
          <span>Target</span>
          <span>Detail</span>
        </div>
        {events.map((ev) => (
          <div
            key={ev.id}
            className={`grid grid-cols-[72px_92px_76px_minmax(110px,1fr)_minmax(140px,1.4fr)_minmax(120px,1.4fr)] gap-2 items-center px-3 py-2 ${
              ev.kind === "blocked" ? "bg-[var(--crimson)]/8" : "hover:bg-[var(--stone-1)]/60"
            }`}
          >
            <span className="text-[11px] text-[var(--ink-muted)] tabular-nums">
              {formatXRayTimestamp(ev.created_at)}
            </span>
            <div>
              <XRayKindPill kind={ev.kind} />
            </div>
            <span className="inline-flex items-center px-1.5 py-0.5 border border-[var(--hairline)] bg-[var(--stone-1)] text-[10px] text-[var(--ink-muted)] truncate">
              {ev.source || "kernel"}
            </span>
            <span className="text-[var(--ink-primary)] font-medium truncate" title={ev.binary || ""}>
              {ev.binary || ""}
            </span>
            <span className="text-[var(--ink-secondary)] truncate" title={ev.target || ""}>
              {ev.target || ""}
            </span>
            <span
              className={`truncate ${ev.kind === "blocked" ? "text-[var(--crimson)]" : "text-[var(--ink-muted)]"}`}
              title={ev.detail || ""}
            >
              {ev.detail || ""}
            </span>
          </div>
        ))}
      </div>
    </div>
  );
}

export function ForgeView({
  changes,
  projects,
  mountedProject,
  runs,
  activeSteps,
  availableModels = [],
  tanks,
  onRefresh,
  onOpenStepRail,
  onCancelRun,
  onGoToStream,
  showToast,
}: ForgeViewProps) {
  const [spaceFilter, setSpaceFilter] = useState(mountedProject);
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("");
  const [selectedId, setSelectedId] = useState("");
  const [mobileInspectorOpen, setMobileInspectorOpen] = useState(false);
  const [inspectorMode, setInspectorMode] = useState<InspectorMode>("ast");
  const [forgingMode, setForgingMode] = useState<ForgingMode>("steps");
  const [xrayEvents, setXRayEvents] = useState<ForgeXRayEvent[]>([]);
  const [xrayLoading, setXRayLoading] = useState(false);
  const [xrayError, setXRayError] = useState("");
  const [checkpoints, setCheckpoints] = useState<ForgeCheckpoint[]>([]);
  const [forkOpen, setForkOpen] = useState(false);
  const [forkStepInput, setForkStepInput] = useState("0");
  const [forkModel, setForkModel] = useState("");
  const [forkTitle, setForkTitle] = useState("");
  const [forkNote, setForkNote] = useState("");
  const [forkedIds, setForkedIds] = useState<string[]>([]);
  const [busyAction, setBusyAction] = useState("");
  const [confirmAbandonId, setConfirmAbandonId] = useState("");
  const [resolveNotes, setResolveNotes] = useState("");
  const [symbolsOpen, setSymbolsOpen] = useState(false);
  const [symbolQuery, setSymbolQuery] = useState("");
  const [symbols, setSymbols] = useState<SpaceSymbol[]>([]);
  const [symbolsLoading, setSymbolsLoading] = useState(false);
  const pendingSelectIdRef = useRef("");

  useEffect(() => {
    setSpaceFilter(mountedProject);
  }, [mountedProject]);

  const forkModelOptions = useMemo(() => {
    const grouped = buildGroupedModelOptions(availableModels, tanks);
    return [{ value: "", label: "Keep current model", title: "Inherit model from parent change" }, ...grouped];
  }, [availableModels, tanks]);

  const spaceOptions = useMemo(() => {
    const known = new Map<string, string>();
    for (const p of projects) known.set(p.id, p.name);
    for (const ch of changes) {
      if (ch.space_id && !known.has(ch.space_id)) known.set(ch.space_id, ch.space_id);
    }
    return [
      { value: "", label: "All spaces", title: "All spaces" },
      ...Array.from(known.entries())
        .sort((a, b) => a[0].localeCompare(b[0]))
        .map(([id, name]) => ({
          value: id,
          label: id,
          sublabel: name !== id ? name : undefined,
          title: `${id} (${name})`,
        })),
    ];
  }, [projects, changes]);

  const statusOptions = useMemo(
    () => [
      { value: "", label: "All statuses", title: "All statuses" },
      { value: "active", label: "In flight", title: "Forging, frozen, gate, ready, conflict" },
      { value: "forging", label: "Forging", title: "Actively forging" },
      { value: "frozen", label: "Frozen", title: "Paused 0 MB RAM" },
      { value: "ready", label: "Ready", title: "Ready to land" },
      { value: "gate", label: "Gate", title: "Waiting on gate" },
      { value: "conflict", label: "Conflict", title: "Has conflict" },
      { value: "landed", label: "Landed", title: "Landed to main" },
      { value: "abandoned", label: "Abandoned", title: "Abandoned" },
    ],
    []
  );

  const filteredChanges = useMemo(() => {
    return changes.filter((ch) => {
      if (spaceFilter && ch.space_id !== spaceFilter) return false;
      if (statusFilter === "active") return ACTIVE_STATUSES.has(ch.status);
      if (statusFilter && ch.status !== statusFilter) return false;
      return true;
    });
  }, [changes, spaceFilter, statusFilter]);

  const parentCounts = useMemo(() => {
    const counts = new Map<string, number>();
    for (const ch of filteredChanges) {
      for (const pid of ch.parent_ids || []) {
        if (pid) counts.set(pid, (counts.get(pid) || 0) + 1);
      }
    }
    return counts;
  }, [filteredChanges]);

  useEffect(() => {
    if (filteredChanges.length === 0) {
      setSelectedId("");
      setMobileInspectorOpen(false);
      return;
    }
    if (pendingSelectIdRef.current && filteredChanges.some((c) => c.id === pendingSelectIdRef.current)) {
      const targetId = pendingSelectIdRef.current;
      pendingSelectIdRef.current = "";
      setSelectedId(targetId);
      setMobileInspectorOpen(true);
      return;
    }
    if (!selectedId || !filteredChanges.some((c) => c.id === selectedId)) {
      setSelectedId(filteredChanges[0].id);
    }
  }, [filteredChanges, selectedId]);

  const selectedChange = useMemo(
    () => filteredChanges.find((c) => c.id === selectedId) || filteredChanges[0] || null,
    [filteredChanges, selectedId]
  );

  useEffect(() => {
    if (!selectedChange) return;
    setInspectorMode((prev) => (prev === "xray" ? "xray" : selectedChange.diff_ast ? "ast" : "raw"));
    setConfirmAbandonId("");
    setResolveNotes("");
    setForkOpen(false);
    setForkTitle("");
    setForkNote("");
    setForkModel("");
  }, [selectedChange?.id, selectedChange?.diff_ast]);

  useEffect(() => {
    if (!selectedChange) {
      setCheckpoints([]);
      return;
    }
    let cancelled = false;
    void listForgeCheckpoints(selectedChange.id)
      .then((list) => {
        if (!cancelled) setCheckpoints(list);
      })
      .catch(() => {
        if (!cancelled) setCheckpoints([]);
      });
    return () => {
      cancelled = true;
    };
  }, [selectedChange?.id, selectedChange?.status, selectedChange?.updated_at]);

  useEffect(() => {
    setXRayEvents([]);
    setXRayError("");
  }, [selectedChange?.id]);

  const xrayActive = Boolean(
    selectedChange &&
      (selectedChange.status === "forging" ? forgingMode === "xray" : inspectorMode === "xray")
  );

  useEffect(() => {
    if (!xrayActive || !selectedChange) return;
    let cancelled = false;
    setXRayLoading(true);
    setXRayError("");
    void listForgeXRay(selectedChange.id)
      .then((list) => {
        if (!cancelled) setXRayEvents(list);
      })
      .catch((err: unknown) => {
        if (!cancelled) setXRayError(err instanceof Error ? err.message : "Failed to load kernel X-Ray events");
      })
      .finally(() => {
        if (!cancelled) setXRayLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [xrayActive, selectedChange]);

  const loadSymbols = useCallback(async (spaceId: string, q: string) => {
    if (!spaceId) {
      setSymbols([]);
      return;
    }
    setSymbolsLoading(true);
    try {
      const list = await searchSpaceSymbols(spaceId, q);
      setSymbols(list);
    } catch {
      setSymbols([]);
    } finally {
      setSymbolsLoading(false);
    }
  }, []);

  useEffect(() => {
    if (!symbolsOpen || !selectedChange?.space_id) return;
    const timer = window.setTimeout(() => {
      void loadSymbols(selectedChange.space_id, symbolQuery);
    }, 180);
    return () => window.clearTimeout(timer);
  }, [symbolsOpen, selectedChange?.space_id, symbolQuery, loadSymbols]);

  const handleOpenRunSteps = (change: ForgeChange) => {
    if (!change.run_id) return;
    const existing = runs.find((r) => r.id === change.run_id);
    if (existing) {
      onOpenStepRail(existing);
      return;
    }
    const step = activeSteps[change.run_id];
    onOpenStepRail({
      id: change.run_id,
      project_id: change.space_id,
      engine: "forge",
      role: step?.role,
      model: step?.model || "",
      route_reason: step?.route_reason,
      worker_driver: "forge",
      status: change.status === "forging" ? "running" : "completed",
      steps: step?.seq || 0,
      started_at: change.created_at,
    });
  };

  const handleLand = async (change: ForgeChange) => {
    setBusyAction(`land:${change.id}`);
    await runWithToast(
      async () => {
        const res = await landForgeChange(change.id);
        await onRefresh();
        const countLabel = `${res.symbols_indexed} ${res.symbols_indexed === 1 ? "symbol" : "symbols"} indexed`;
        if (res.mirror_error) {
          showToast(`Landed to main (${countLabel}, mirror warning: ${res.mirror_error})`);
        } else {
          showToast(`Landed to main (${countLabel})`);
        }
      },
      "Land failed",
      showToast
    );
    setBusyAction("");
  };

  const handleUndo = async (change: ForgeChange) => {
    setBusyAction(`undo:${change.id}`);
    await runWithToast(
      async () => {
        await undoForgeChange(change.id);
        await onRefresh();
        showToast("Land rolled back atomically");
      },
      "Undo land failed",
      showToast
    );
    setBusyAction("");
  };

  const handleResolve = async (change: ForgeChange) => {
    setBusyAction(`resolve:${change.id}`);
    await runWithToast(
      async () => {
        await resolveForgeChange(change.id, resolveNotes);
        setResolveNotes("");
        await onRefresh();
        showToast("Change resolved");
      },
      "Resolve failed",
      showToast
    );
    setBusyAction("");
  };

  const handleAbandon = async (change: ForgeChange) => {
    setBusyAction(`abandon:${change.id}`);
    await runWithToast(
      async () => {
        await abandonForgeChange(change.id);
        setConfirmAbandonId("");
        await onRefresh();
        showToast("Change abandoned");
      },
      "Abandon failed",
      showToast
    );
    setBusyAction("");
  };

  const handleCancelForging = async (change: ForgeChange) => {
    setBusyAction(`cancel:${change.id}`);
    try {
      if (change.run_id) {
        await onCancelRun(change.run_id);
      } else {
        await handleAbandon(change);
      }
    } finally {
      setBusyAction("");
    }
  };

  const handleFreeze = async (change: ForgeChange) => {
    setBusyAction(`freeze:${change.id}`);
    await runWithToast(
      async () => {
        const res = await freezeForgeChange(change.id);
        if (res.checkpoint) {
          setCheckpoints((prev) => [res.checkpoint, ...prev.filter((cp) => cp.id !== res.checkpoint.id)]);
        }
        await onRefresh();
        showToast("Change frozen at 0 MB RAM");
      },
      "Freeze failed",
      showToast
    );
    setBusyAction("");
  };

  const handleResume = async (change: ForgeChange) => {
    setBusyAction(`resume:${change.id}`);
    await runWithToast(
      async () => {
        const res = await resumeForgeChange(change.id);
        if (res.checkpoint) {
          setCheckpoints((prev) => [res.checkpoint, ...prev.filter((cp) => cp.id !== res.checkpoint.id)]);
        }
        await onRefresh();
        showToast("Change resumed from checkpoint");
      },
      "Resume failed",
      showToast
    );
    setBusyAction("");
  };

  const handleToggleForkPanel = (change: ForgeChange) => {
    if (forkOpen) {
      setForkOpen(false);
      return;
    }
    const defaultStep = checkpoints[0]?.step_num ?? (change.run_id ? activeSteps[change.run_id]?.seq : 0) ?? 0;
    setForkStepInput(String(Math.max(0, defaultStep)));
    setForkTitle(`Fork of ${change.title || change.change_id.slice(0, 10)}`);
    setForkNote("");
    setForkOpen(true);
  };

  const handleForkSubmit = async (change: ForgeChange) => {
    const parsedStep = Number.parseInt(forkStepInput, 10);
    const stepNum = Number.isFinite(parsedStep) && parsedStep >= 0 ? parsedStep : 0;
    setBusyAction(`fork:${change.id}`);
    await runWithToast(
      async () => {
        const forked = await forkForgeChange(change.id, {
          step_num: stepNum,
          model: forkModel.trim() || undefined,
          title: forkTitle.trim() || undefined,
          prompt_note: forkNote.trim() || undefined,
        });
        setForkedIds((prev) => (prev.includes(forked.id) ? prev : [...prev, forked.id]));
        pendingSelectIdRef.current = forked.id;
        if (statusFilter && statusFilter !== "active" && statusFilter !== forked.status) {
          setStatusFilter("");
        }
        setForkOpen(false);
        await onRefresh();
        setSelectedId(forked.id);
        setMobileInspectorOpen(true);
        showToast("Forked change created");
      },
      "Fork failed",
      showToast
    );
    setBusyAction("");
  };

  const latestCheckpoint = checkpoints[0] || null;
  const canFreeze = Boolean(
    selectedChange &&
      (selectedChange.status === "forging" || selectedChange.status === "ready" || selectedChange.status === "gate")
  );

  const hasFilters = Boolean(spaceFilter || statusFilter);
  const activeStep = selectedChange?.run_id ? activeSteps[selectedChange.run_id] : undefined;
  const activeRun = selectedChange?.run_id ? runs.find((r) => r.id === selectedChange.run_id) : undefined;
  const activeDiffMode: DiffMode =
    inspectorMode === "raw" ? "raw" : inspectorMode === "ast" ? "ast" : selectedChange?.diff_ast ? "ast" : "raw";
  const activeDiffText = selectedChange
    ? activeDiffMode === "ast"
      ? selectedChange.diff_ast || selectedChange.diff_text || ""
      : selectedChange.diff_text || selectedChange.diff_ast || ""
    : "";

  const previewHref = selectedChange?.preview_url
    ? selectedChange.preview_url.startsWith("/") || /^https?:\/\//i.test(selectedChange.preview_url)
      ? selectedChange.preview_url
      : `/preview/${encodeURIComponent(selectedChange.id)}/`
    : "";

  return (
    <div className="cr-view-enter h-full flex flex-col md:flex-row min-h-0 overflow-hidden">
      <section
        aria-label="Living Change Graph"
        className={`${
          mobileInspectorOpen ? "hidden md:flex" : "flex"
        } flex-col w-full md:w-[340px] lg:w-[390px] shrink-0 min-h-0 border-r border-[var(--hairline)] bg-[var(--stone-1)]`}
      >
        <div className="shrink-0 p-3 border-b border-[var(--hairline)] space-y-2">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0">
              <GitBranch className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
              <span className="font-display text-xs font-semibold uppercase tracking-wider text-[var(--ink-secondary)]">
                Change Graph
              </span>
            </div>
            <span className="font-mono text-[11px] tabular-nums text-[var(--ink-muted)]">
              {filteredChanges.length}
            </span>
          </div>
          <div className="grid grid-cols-2 gap-2">
            <Select
              size="sm"
              value={spaceFilter}
              onChange={setSpaceFilter}
              options={spaceOptions}
              ariaLabel="Filter by space"
            />
            <Select
              size="sm"
              value={statusFilter}
              onChange={(val) => setStatusFilter(val as StatusFilter)}
              options={statusOptions}
              ariaLabel="Filter by status"
            />
          </div>
        </div>

        <div className="flex-1 overflow-y-auto pb-20 md:pb-4 divide-y divide-[var(--hairline)]">
          {filteredChanges.length === 0 ? (
            <div className="p-8 text-center space-y-3">
              <GitBranch className="w-7 h-7 mx-auto text-[var(--ink-muted)]" />
              <div className="space-y-1">
                <p className="font-display text-sm font-semibold text-[var(--ink-primary)]">Forge quiet</p>
                <p className="text-xs text-[var(--ink-secondary)]">No changes in flight</p>
              </div>
              <div className="flex items-center justify-center gap-2 pt-1">
                <Button variant="primary" size="sm" onClick={() => onGoToStream(spaceFilter || undefined)}>
                  <MessageSquare className="w-3.5 h-3.5" /> Open Stream
                </Button>
                {hasFilters && (
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => {
                      setSpaceFilter("");
                      setStatusFilter("");
                    }}
                  >
                    Clear filters
                  </Button>
                )}
              </div>
            </div>
          ) : (
            filteredChanges.map((ch, idx) => {
              const isSelected = selectedChange?.id === ch.id;
              const isFork =
                forkedIds.includes(ch.id) ||
                (ch.parent_ids || []).some((pid) => (parentCounts.get(pid) || 0) > 1);
              const railGlyph = isFork
                ? "◇"
                : filteredChanges.length === 1
                  ? "│"
                  : idx === filteredChanges.length - 1
                    ? "╰"
                    : idx === 0
                      ? "│"
                      : "├";

              return (
                <button
                  key={ch.id}
                  type="button"
                  onClick={() => {
                    setSelectedId(ch.id);
                    setMobileInspectorOpen(true);
                  }}
                  aria-current={isSelected ? "true" : undefined}
                  className={`relative w-full text-left px-3 py-3 transition-colors duration-120 border-l-2 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] cursor-pointer ${
                    isSelected
                      ? "border-l-[var(--oculus)] bg-[var(--stone-2)]"
                      : "border-l-transparent hover:bg-[var(--stone-2)]/60"
                  }`}
                >
                  {ch.status === "forging" && (
                    <OculusBeam variant="hairline" tone="oculus" thickness={2} className="absolute inset-x-0 top-0" />
                  )}
                  {ch.status === "frozen" && (
                    <span aria-hidden="true" className="absolute inset-x-0 top-0 h-[2px] bg-sky-400/70" />
                  )}
                  <div className="flex items-start gap-2.5">
                    <div className="flex flex-col items-center shrink-0 pt-0.5 w-4 font-mono text-xs select-none">
                      <span
                        title={isFork ? "Forked sibling change" : "Change graph rail"}
                        className={isFork ? "text-[var(--oculus)] font-semibold" : "text-[var(--ink-muted)]"}
                      >
                        {railGlyph}
                      </span>
                    </div>
                    <div className="min-w-0 flex-1 space-y-1.5">
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex items-center gap-1.5 min-w-0">
                          <StatusGlyph status={ch.status} />
                          <span className="px-1.5 py-0.5 text-[10px] font-mono border border-[var(--oculus)]/30 bg-[var(--oculus-dim)] text-[var(--oculus)] truncate max-w-[110px]">
                            {ch.space_id}
                          </span>
                          <span
                            className={`px-1.5 py-0.5 text-[10px] font-mono border ${
                              ch.behavior_changed
                                ? "border-[var(--amber)]/35 bg-[var(--amber)]/10 text-[var(--amber)]"
                                : "border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-muted)]"
                            }`}
                          >
                            {ch.behavior_changed ? "AST" : "fmt-only"}
                          </span>
                        </div>
                        <span className="font-mono text-[10px] text-[var(--ink-muted)] shrink-0 tabular-nums">
                          {formatRelativeTime(ch.updated_at || ch.created_at)}
                        </span>
                      </div>

                      <div className="text-xs font-medium text-[var(--ink-primary)] truncate">
                        {ch.title || ch.change_id}
                      </div>

                      <div className="flex items-center justify-between gap-2 font-mono text-[11px] tabular-nums">
                        <span className="text-[var(--ink-muted)] truncate">
                          {ch.change_id.slice(0, 10)}
                        </span>
                        <span className="flex items-center gap-2 shrink-0">
                          <span className="text-emerald-600 dark:text-emerald-400">+{ch.additions}</span>
                          <span className="text-[var(--crimson)]">-{ch.deletions}</span>
                        </span>
                      </div>
                    </div>
                  </div>
                </button>
              );
            })
          )}
        </div>
      </section>

      <section
        aria-label="Change Inspector"
        className={`${
          mobileInspectorOpen ? "flex" : "hidden md:flex"
        } flex-1 flex-col min-w-0 min-h-0 overflow-y-auto bg-[var(--stone-0)] pb-20 md:pb-8`}
      >
        {!selectedChange ? (
          <div className="flex-1 flex items-center justify-center p-8">
            <div className="max-w-sm w-full border border-dashed border-[var(--hairline-strong)] bg-[var(--stone-1)] p-10 text-center space-y-3">
              <GitBranch className="w-8 h-8 mx-auto text-[var(--oculus)]" />
              <div className="space-y-1">
                <h2 className="font-display text-base font-semibold text-[var(--ink-primary)]">Forge quiet</h2>
                <p className="text-xs text-[var(--ink-secondary)]">No changes in flight</p>
              </div>
              <div className="pt-1">
                <Button variant="primary" size="sm" onClick={() => onGoToStream(spaceFilter || undefined)}>
                  <MessageSquare className="w-3.5 h-3.5" /> Open Stream
                </Button>
              </div>
            </div>
          </div>
        ) : (
          <div className="max-w-4xl w-full mx-auto p-4 sm:p-6 space-y-5">
            <div className="md:hidden">
              <Button variant="ghost" size="sm" onClick={() => setMobileInspectorOpen(false)} className="px-1.5">
                <ArrowLeft className="w-3.5 h-3.5" /> Back to Change Graph
              </Button>
            </div>

            {selectedChange.status === "forging" ? (
              <div className="relative overflow-hidden basalt-rim border border-[var(--oculus)]/45 bg-[var(--stone-1)] p-5 space-y-5">
                <OculusBeam variant="hairline" tone="oculus" thickness={2} className="absolute inset-x-0 top-0" />

                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="space-y-1.5 min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="px-2 py-0.5 text-[11px] font-mono border border-[var(--oculus)]/35 bg-[var(--oculus-dim)] text-[var(--oculus)]">
                        {selectedChange.space_id}
                      </span>
                      <span className="px-2 py-0.5 text-[11px] font-mono border border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-secondary)]">
                        {selectedChange.change_id.slice(0, 12)}
                      </span>
                      <StatusBadge status={selectedChange.status} />
                      {latestCheckpoint && <CheckpointBadge checkpoint={latestCheckpoint} />}
                    </div>
                    <h1 className="font-display text-base sm:text-lg font-semibold text-[var(--ink-primary)]">
                      {selectedChange.title || selectedChange.change_id}
                    </h1>
                    {selectedChange.summary && (
                      <p className="text-xs sm:text-sm text-[var(--ink-secondary)] leading-relaxed">
                        {selectedChange.summary}
                      </p>
                    )}
                  </div>
                  <div className="flex items-center gap-2 font-mono text-xs tabular-nums shrink-0">
                    <span className="text-emerald-600 dark:text-emerald-400">+{selectedChange.additions}</span>
                    <span className="text-[var(--crimson)]">-{selectedChange.deletions}</span>
                  </div>
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    {forgingMode === "xray" ? (
                      <Shield className="w-4 h-4 text-[var(--oculus)]" />
                    ) : (
                      <Activity className="w-4 h-4 text-[var(--oculus)]" />
                    )}
                    <span className="font-display text-xs font-semibold uppercase tracking-wider text-[var(--ink-secondary)]">
                      {forgingMode === "xray" ? "Kernel X-Ray" : "Live steps"}
                    </span>
                  </div>
                  <SegmentedTabs<ForgingMode>
                    value={forgingMode}
                    onChange={setForgingMode}
                    ariaLabel="Forging inspector mode"
                    options={[
                      { value: "steps", label: "Steps" },
                      { value: "xray", label: "X-Ray" },
                    ]}
                  />
                </div>

                {forgingMode === "xray" ? (
                  <XRayTelemetryPanel events={xrayEvents} loading={xrayLoading} error={xrayError} />
                ) : (
                  <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-4">
                    <OculusBeam variant="shaft" tone="oculus" label="Forging live change" className="py-5" />
                    <div className="mt-2 pt-3 border-t border-[var(--hairline)] space-y-2">
                      <div className="flex flex-wrap items-center justify-between gap-2 text-xs font-mono">
                        <span className="flex items-center gap-2">
                          <ChevronPulse tone="oculus" />
                          <OculusBeamText tone="oculus">
                            {activeStep
                              ? `${activeStep.phase || "step"} / ${activeStep.step_name}`
                              : activeRun?.status
                                ? `Run ${activeRun.status}`
                                : "Worker active"}
                          </OculusBeamText>
                        </span>
                        <span className="text-[11px] text-[var(--ink-muted)] tabular-nums">
                          {activeStep
                            ? formatElapsed(activeStep.elapsed_ms, activeStep.started_at)
                            : formatRelativeTime(selectedChange.updated_at || selectedChange.created_at)}
                        </span>
                      </div>
                      {activeStep?.summary && (
                        <p className="text-xs text-[var(--ink-secondary)] leading-relaxed">{activeStep.summary}</p>
                      )}
                      {(activeStep?.role || activeStep?.model || activeRun?.model) && (
                        <div className="text-[11px] font-mono text-[var(--ink-muted)]">
                          {formatRouteBadge(
                            activeStep?.role || activeRun?.role,
                            activeStep?.model || activeRun?.model,
                            activeStep?.route_reason || activeRun?.route_reason
                          )}
                        </div>
                      )}
                      {activeStep?.files_touched && activeStep.files_touched.length > 0 && (
                        <div className="flex flex-wrap gap-1.5 pt-1">
                          {activeStep.files_touched.map((f) => (
                            <span
                              key={f}
                              className="px-2 py-0.5 text-[10px] font-mono border border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--ink-secondary)]"
                            >
                              {f}
                            </span>
                          ))}
                        </div>
                      )}
                    </div>
                  </div>
                )}

                <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                  <div className="flex flex-wrap items-center gap-2">
                    {selectedChange.run_id && (
                      <Button variant="primary" size="sm" onClick={() => handleOpenRunSteps(selectedChange)}>
                        <Activity className="w-3.5 h-3.5" /> Inspect steps
                      </Button>
                    )}
                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={Boolean(busyAction)}
                      loading={busyAction === `freeze:${selectedChange.id}`}
                      onClick={() => void handleFreeze(selectedChange)}
                    >
                      <Pause className="w-3.5 h-3.5" /> Freeze
                    </Button>
                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={Boolean(busyAction)}
                      onClick={() => handleToggleForkPanel(selectedChange)}
                    >
                      <GitFork className="w-3.5 h-3.5" /> Fork Here
                    </Button>
                    <Button
                      variant="danger"
                      size="sm"
                      loading={busyAction === `cancel:${selectedChange.id}`}
                      onClick={() => void handleCancelForging(selectedChange)}
                    >
                      <X className="w-3.5 h-3.5" /> Cancel
                    </Button>
                  </div>
                  {confirmAbandonId === selectedChange.id ? (
                    <div className="flex items-center gap-1.5">
                      <Button
                        variant="danger"
                        size="sm"
                        loading={busyAction === `abandon:${selectedChange.id}`}
                        onClick={() => void handleAbandon(selectedChange)}
                      >
                        Confirm abandon
                      </Button>
                      <Button variant="ghost" size="sm" onClick={() => setConfirmAbandonId("")}>
                        Keep
                      </Button>
                    </div>
                  ) : (
                    <Button variant="ghost" size="sm" onClick={() => setConfirmAbandonId(selectedChange.id)}>
                      <Trash2 className="w-3.5 h-3.5" /> Abandon
                    </Button>
                  )}
                </div>

                {forkOpen && (
                  <div className="border border-[var(--oculus)]/40 bg-[var(--stone-0)] p-3.5 space-y-3">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-[11px] uppercase tracking-wider text-[var(--oculus)] font-semibold">
                        Time-Travel Fork
                      </span>
                      <button
                        type="button"
                        onClick={() => setForkOpen(false)}
                        className="text-xs text-[var(--ink-muted)] hover:text-[var(--ink-primary)] cursor-pointer"
                        aria-label="Close fork panel"
                      >
                        <X className="w-3.5 h-3.5" />
                      </button>
                    </div>
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                      <label className="space-y-1 block">
                        <span className="block font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
                          Step number
                        </span>
                        <input
                          type="number"
                          min={0}
                          value={forkStepInput}
                          onChange={(e) => setForkStepInput(e.target.value)}
                          className="w-full h-8 px-2.5 text-xs font-mono border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                        />
                      </label>
                      <div className="sm:col-span-2 space-y-1">
                        <span className="block font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
                          Model
                        </span>
                        {availableModels.length > 0 ? (
                          <Select
                            size="sm"
                            value={forkModel}
                            onChange={setForkModel}
                            options={forkModelOptions}
                            ariaLabel="Fork model"
                          />
                        ) : (
                          <input
                            value={forkModel}
                            onChange={(e) => setForkModel(e.target.value)}
                            placeholder="Model override (optional)"
                            className="w-full h-8 px-2.5 text-xs font-mono border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                          />
                        )}
                      </div>
                    </div>
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                      <label className="space-y-1 block">
                        <span className="block font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
                          Fork title
                        </span>
                        <input
                          value={forkTitle}
                          onChange={(e) => setForkTitle(e.target.value)}
                          placeholder="Fork title (optional)"
                          className="w-full h-8 px-2.5 text-xs border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                        />
                      </label>
                      <label className="space-y-1 block">
                        <span className="block font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
                          Steering note
                        </span>
                        <input
                          value={forkNote}
                          onChange={(e) => setForkNote(e.target.value)}
                          placeholder="Optional note for forked branch"
                          className="w-full h-8 px-2.5 text-xs border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                        />
                      </label>
                    </div>
                    <div className="flex items-center justify-end gap-2">
                      <Button variant="ghost" size="sm" onClick={() => setForkOpen(false)}>
                        Cancel
                      </Button>
                      <Button
                        variant="primary"
                        size="sm"
                        disabled={Boolean(busyAction)}
                        loading={busyAction === `fork:${selectedChange.id}`}
                        onClick={() => void handleForkSubmit(selectedChange)}
                      >
                        <GitFork className="w-3.5 h-3.5" /> Fork Change
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            ) : (
              <div className="relative overflow-hidden basalt-rim border border-[var(--hairline-strong)] bg-[var(--stone-1)] p-5 space-y-4">
                {(selectedChange.status === "gate" || selectedChange.status === "ready") && (
                  <OculusBeam variant="hairline" tone="amber" thickness={1} className="absolute inset-x-0 top-0" />
                )}
                {selectedChange.status === "frozen" && (
                  <span aria-hidden="true" className="absolute inset-x-0 top-0 h-[2px] bg-sky-400/75" />
                )}
                {selectedChange.status === "conflict" && (
                  <OculusBeam variant="hairline" tone="crimson" thickness={2} className="absolute inset-x-0 top-0" />
                )}

                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="space-y-1.5 min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="px-2 py-0.5 text-[11px] font-mono border border-[var(--oculus)]/35 bg-[var(--oculus-dim)] text-[var(--oculus)]">
                        {selectedChange.space_id}
                      </span>
                      <span className="px-2 py-0.5 text-[11px] font-mono border border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-secondary)]">
                        {selectedChange.change_id.slice(0, 12)}
                      </span>
                      {selectedChange.commit_id && (
                        <span className="px-2 py-0.5 text-[11px] font-mono border border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-muted)]">
                          {selectedChange.commit_id.slice(0, 8)}
                        </span>
                      )}
                      <StatusBadge status={selectedChange.status} />
                      {latestCheckpoint && <CheckpointBadge checkpoint={latestCheckpoint} />}
                      <span
                        className={`px-2 py-0.5 text-[11px] font-mono border ${
                          selectedChange.behavior_changed
                            ? "border-[var(--amber)]/35 bg-[var(--amber)]/10 text-[var(--amber)]"
                            : "border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-muted)]"
                        }`}
                      >
                        {selectedChange.behavior_changed ? "AST" : "fmt-only"}
                      </span>
                    </div>
                    <h1 className="font-display text-base sm:text-lg font-semibold text-[var(--ink-primary)]">
                      {selectedChange.title || selectedChange.change_id}
                    </h1>
                    {selectedChange.summary && (
                      <p className="text-xs sm:text-sm text-[var(--ink-secondary)] leading-relaxed">
                        {selectedChange.summary}
                      </p>
                    )}
                  </div>

                  <div className="flex flex-col items-end gap-1 shrink-0">
                    <div className="flex items-center gap-2 font-mono text-xs tabular-nums">
                      <span className="text-emerald-600 dark:text-emerald-400">+{selectedChange.additions}</span>
                      <span className="text-[var(--crimson)]">-{selectedChange.deletions}</span>
                    </div>
                    <span className="font-mono text-[10px] text-[var(--ink-muted)]">
                      {formatRelativeTime(selectedChange.updated_at || selectedChange.created_at)}
                    </span>
                  </div>
                </div>

                {selectedChange.status === "frozen" && (
                  <div className="flex flex-wrap items-center justify-between gap-3 px-3 py-2.5 border border-sky-400/40 bg-sky-400/10 text-xs text-sky-700 dark:text-sky-300">
                    <div className="flex items-start gap-2.5">
                      <span aria-hidden="true" className="font-mono text-sm leading-none mt-0.5">⏸</span>
                      <div className="space-y-0.5">
                        <div className="font-semibold">Paused 0 MB RAM</div>
                        <div className="text-[var(--ink-secondary)]">
                          {latestCheckpoint
                            ? `Checkpoint ${latestCheckpoint.kind} captured at step ${latestCheckpoint.step_num}${
                                latestCheckpoint.blake3_hash ? ` (${latestCheckpoint.blake3_hash.slice(0, 12)})` : ""
                              }. Resume to restore execution.`
                            : "Workspace suspended at zero memory cost. Resume to continue forging."}
                        </div>
                      </div>
                    </div>
                  </div>
                )}

                {(selectedChange.has_conflict || selectedChange.status === "conflict") && (
                  <div className="flex items-start gap-2.5 px-3 py-2.5 border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 text-xs text-[var(--crimson)]">
                    <ShieldAlert className="w-4 h-4 shrink-0 mt-0.5" />
                    <div className="space-y-0.5">
                      <div className="font-semibold">Conflict detected in working tree</div>
                      <div className="text-[var(--ink-secondary)]">
                        Resolve conflicts before landing this change to main.
                      </div>
                    </div>
                  </div>
                )}

                {(previewHref || selectedChange.screenshot_artifact_id) && (
                  <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-3 space-y-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono text-[11px] uppercase tracking-wider text-[var(--ink-secondary)]">
                        Preview
                      </span>
                      {previewHref && (
                        <a
                          href={previewHref}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="inline-flex items-center gap-1.5 px-2.5 py-1 text-xs font-mono border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)] hover:opacity-90"
                        >
                          <span>{previewHref}</span>
                          <ExternalLink className="w-3.5 h-3.5" />
                        </a>
                      )}
                    </div>
                    {selectedChange.screenshot_artifact_id && (
                      <a
                        href={artifactDownloadUrl(selectedChange.screenshot_artifact_id)}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="block border border-[var(--hairline)] bg-[var(--stone-1)] overflow-hidden"
                      >
                        <img
                          src={artifactDownloadUrl(selectedChange.screenshot_artifact_id)}
                          alt={`Screenshot for ${selectedChange.title || selectedChange.change_id}`}
                          className="w-full max-h-80 object-contain bg-[var(--stone-0)]"
                        />
                      </a>
                    )}
                  </div>
                )}

                <div className="flex flex-wrap items-center justify-between gap-2 pt-2 border-t border-[var(--hairline)]">
                  <div className="flex flex-wrap items-center gap-2">
                    {selectedChange.status === "frozen" && (
                      <Button
                        variant="primary"
                        size="md"
                        disabled={Boolean(busyAction)}
                        loading={busyAction === `resume:${selectedChange.id}`}
                        onClick={() => void handleResume(selectedChange)}
                      >
                        <Play className="w-3.5 h-3.5" /> Resume
                      </Button>
                    )}

                    {(selectedChange.status === "ready" || selectedChange.status === "gate") && (
                      <Button
                        variant="primary"
                        size="md"
                        disabled={selectedChange.has_conflict || Boolean(busyAction)}
                        loading={busyAction === `land:${selectedChange.id}`}
                        onClick={() => void handleLand(selectedChange)}
                      >
                        <Check className="w-3.5 h-3.5" /> Land to main
                      </Button>
                    )}

                    {canFreeze && (
                      <Button
                        variant="secondary"
                        size="md"
                        disabled={Boolean(busyAction)}
                        loading={busyAction === `freeze:${selectedChange.id}`}
                        onClick={() => void handleFreeze(selectedChange)}
                      >
                        <Pause className="w-3.5 h-3.5" /> Freeze
                      </Button>
                    )}

                    {selectedChange.status !== "abandoned" && (
                      <Button
                        variant="secondary"
                        size="md"
                        disabled={Boolean(busyAction)}
                        onClick={() => handleToggleForkPanel(selectedChange)}
                      >
                        <GitFork className="w-3.5 h-3.5" /> Fork Here
                      </Button>
                    )}

                    {selectedChange.status === "landed" && selectedChange.pre_land_op_id && (
                      <Button
                        variant="secondary"
                        size="md"
                        disabled={Boolean(busyAction)}
                        loading={busyAction === `undo:${selectedChange.id}`}
                        onClick={() => void handleUndo(selectedChange)}
                      >
                        <RotateCcw className="w-3.5 h-3.5" /> Undo land
                      </Button>
                    )}

                    {(selectedChange.status === "conflict" || selectedChange.status === "gate") && (
                      <div className="flex flex-wrap items-center gap-1.5">
                        <input
                          value={resolveNotes}
                          onChange={(e) => setResolveNotes(e.target.value)}
                          placeholder="Resolution note (optional)"
                          className="h-9 px-2.5 text-xs border border-[var(--hairline-strong)] bg-[var(--stone-0)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)] w-48 sm:w-56"
                        />
                        <Button
                          variant={selectedChange.status === "conflict" ? "primary" : "secondary"}
                          size="md"
                          disabled={Boolean(busyAction)}
                          loading={busyAction === `resolve:${selectedChange.id}`}
                          onClick={() => void handleResolve(selectedChange)}
                        >
                          <Check className="w-3.5 h-3.5" /> Resolve
                        </Button>
                      </div>
                    )}

                    {selectedChange.run_id && (
                      <Button variant="ghost" size="sm" onClick={() => handleOpenRunSteps(selectedChange)}>
                        <Activity className="w-3.5 h-3.5" /> Inspect steps
                      </Button>
                    )}
                  </div>

                  {ACTIVE_STATUSES.has(selectedChange.status) && (
                    <div className="flex items-center gap-1.5">
                      {confirmAbandonId === selectedChange.id ? (
                        <>
                          <Button
                            variant="danger"
                            size="sm"
                            disabled={Boolean(busyAction)}
                            loading={busyAction === `abandon:${selectedChange.id}`}
                            onClick={() => void handleAbandon(selectedChange)}
                          >
                            Confirm abandon
                          </Button>
                          <Button variant="ghost" size="sm" onClick={() => setConfirmAbandonId("")}>
                            Keep
                          </Button>
                        </>
                      ) : (
                        <Button
                          variant="danger"
                          size="sm"
                          disabled={Boolean(busyAction)}
                          onClick={() => setConfirmAbandonId(selectedChange.id)}
                        >
                          <Trash2 className="w-3.5 h-3.5" /> Abandon
                        </Button>
                      )}
                    </div>
                  )}
                </div>

                {forkOpen && (
                  <div className="border border-[var(--oculus)]/40 bg-[var(--stone-0)] p-3.5 space-y-3">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-[11px] uppercase tracking-wider text-[var(--oculus)] font-semibold">
                        Time-Travel Fork
                      </span>
                      <button
                        type="button"
                        onClick={() => setForkOpen(false)}
                        className="text-xs text-[var(--ink-muted)] hover:text-[var(--ink-primary)] cursor-pointer"
                        aria-label="Close fork panel"
                      >
                        <X className="w-3.5 h-3.5" />
                      </button>
                    </div>
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                      <label className="space-y-1 block">
                        <span className="block font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
                          Step number
                        </span>
                        <input
                          type="number"
                          min={0}
                          value={forkStepInput}
                          onChange={(e) => setForkStepInput(e.target.value)}
                          className="w-full h-8 px-2.5 text-xs font-mono border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                        />
                      </label>
                      <div className="sm:col-span-2 space-y-1">
                        <span className="block font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
                          Model
                        </span>
                        {availableModels.length > 0 ? (
                          <Select
                            size="sm"
                            value={forkModel}
                            onChange={setForkModel}
                            options={forkModelOptions}
                            ariaLabel="Fork model"
                          />
                        ) : (
                          <input
                            value={forkModel}
                            onChange={(e) => setForkModel(e.target.value)}
                            placeholder="Model override (optional)"
                            className="w-full h-8 px-2.5 text-xs font-mono border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                          />
                        )}
                      </div>
                    </div>
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                      <label className="space-y-1 block">
                        <span className="block font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
                          Fork title
                        </span>
                        <input
                          value={forkTitle}
                          onChange={(e) => setForkTitle(e.target.value)}
                          placeholder="Fork title (optional)"
                          className="w-full h-8 px-2.5 text-xs border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                        />
                      </label>
                      <label className="space-y-1 block">
                        <span className="block font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
                          Steering note
                        </span>
                        <input
                          value={forkNote}
                          onChange={(e) => setForkNote(e.target.value)}
                          placeholder="Optional note for forked branch"
                          className="w-full h-8 px-2.5 text-xs border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                        />
                      </label>
                    </div>
                    <div className="flex items-center justify-end gap-2">
                      <Button variant="ghost" size="sm" onClick={() => setForkOpen(false)}>
                        Cancel
                      </Button>
                      <Button
                        variant="primary"
                        size="sm"
                        disabled={Boolean(busyAction)}
                        loading={busyAction === `fork:${selectedChange.id}`}
                        onClick={() => void handleForkSubmit(selectedChange)}
                      >
                        <GitFork className="w-3.5 h-3.5" /> Fork Change
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            )}

            <div className="border border-[var(--hairline-strong)] bg-[var(--stone-1)] p-4 sm:p-5 space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  {selectedChange.status !== "forging" && inspectorMode === "xray" ? (
                    <Shield className="w-4 h-4 text-[var(--oculus)]" />
                  ) : (
                    <Code2 className="w-4 h-4 text-[var(--oculus)]" />
                  )}
                  <h2 className="font-display text-sm font-semibold text-[var(--ink-primary)]">
                    {selectedChange.status !== "forging" && inspectorMode === "xray" ? "Kernel X-Ray" : "Diff"}
                  </h2>
                </div>
                {selectedChange.status === "forging" ? (
                  <SegmentedTabs<DiffMode>
                    value={activeDiffMode}
                    onChange={(mode) => setInspectorMode(mode)}
                    ariaLabel="Diff view mode"
                    options={[
                      { value: "ast", label: "AST diff" },
                      { value: "raw", label: "Raw diff" },
                    ]}
                  />
                ) : (
                  <SegmentedTabs<InspectorMode>
                    value={inspectorMode}
                    onChange={setInspectorMode}
                    ariaLabel="Inspector view mode"
                    options={[
                      { value: "ast", label: "AST diff" },
                      { value: "raw", label: "Raw diff" },
                      { value: "xray", label: "X-Ray" },
                    ]}
                  />
                )}
              </div>

              {selectedChange.status !== "forging" && inspectorMode === "xray" ? (
                <XRayTelemetryPanel events={xrayEvents} loading={xrayLoading} error={xrayError} />
              ) : activeDiffText ? (
                <DiffLines content={activeDiffText} />
              ) : (
                <div className="border border-dashed border-[var(--hairline)] bg-[var(--stone-0)] p-6 text-center font-mono text-xs text-[var(--ink-muted)]">
                  No diff captured for this change
                </div>
              )}
            </div>

            <div className="border border-[var(--hairline)] bg-[var(--stone-1)]">
              <button
                type="button"
                onClick={() => setSymbolsOpen((open) => !open)}
                className="w-full px-4 py-2.5 flex items-center justify-between text-xs font-medium text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]/50 cursor-pointer"
              >
                <span className="flex items-center gap-2 font-mono">
                  <Search className="w-3.5 h-3.5 text-[var(--oculus)]" />
                  <span>Space symbols ({selectedChange.space_id})</span>
                </span>
                <span className="font-mono text-[11px] text-[var(--ink-muted)]">
                  {symbolsOpen ? "Hide" : "Search"}
                </span>
              </button>
              {symbolsOpen && (
                <div className="p-4 pt-3 border-t border-[var(--hairline)] space-y-3">
                  <div className="flex items-center gap-2">
                    <input
                      value={symbolQuery}
                      onChange={(e) => setSymbolQuery(e.target.value)}
                      placeholder="Filter symbols by name or file"
                      className="flex-1 h-8 px-2.5 text-xs font-mono border border-[var(--hairline-strong)] bg-[var(--stone-0)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                    />
                    <Button
                      variant="secondary"
                      size="sm"
                      onClick={() => void loadSymbols(selectedChange.space_id, symbolQuery)}
                    >
                      Search
                    </Button>
                  </div>
                  {symbolsLoading ? (
                    <OculusBeam variant="hairline" tone="oculus" thickness={2} />
                  ) : symbols.length === 0 ? (
                    <div className="text-xs font-mono text-[var(--ink-muted)] py-2">
                      No indexed symbols matched
                    </div>
                  ) : (
                    <div className="divide-y divide-[var(--hairline)] border border-[var(--hairline)] bg-[var(--stone-0)] max-h-60 overflow-y-auto">
                      {symbols.map((sym) => (
                        <div key={sym.id} className="px-3 py-2 text-xs font-mono space-y-0.5">
                          <div className="flex items-center justify-between gap-2">
                            <span className="text-[var(--ink-primary)] font-medium truncate">
                              {sym.symbol_name}
                            </span>
                            <span className="text-[10px] text-[var(--oculus)] uppercase shrink-0">
                              {sym.kind}
                            </span>
                          </div>
                          <div className="text-[11px] text-[var(--ink-muted)] truncate tabular-nums">
                            {sym.file_path}:{sym.line}
                          </div>
                          {sym.signature && (
                            <div className="text-[11px] text-[var(--ink-secondary)] truncate">
                              {sym.signature}
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )}
            </div>
          </div>
        )}
      </section>
    </div>
  );
}

export default ForgeView;
