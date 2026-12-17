import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import {
  Activity,
  ArrowLeft,
  Check,
  ChevronDown,
  ChevronRight,
  Code2,
  Copy,
  Download,
  ExternalLink,
  FileCode2,
  GitBranch,
  GitFork,
  Layers,
  MessageSquare,
  Pause,
  Play,
  RotateCcw,
  Search,
  Send,
  Shield,
  ShieldAlert,
  Trash2,
  X,
  Zap,
} from "lucide-react";
import {
  abandonForgeChange,
  artifactDownloadUrl,
  decideForgeChange,
  ForgeChange,
  ForgeChangeStatus,
  ForgeCheckpoint,
  ForgeGate,
  ForgeXRayEvent,
  ForgeXRayKind,
  forkForgeChange,
  freezeForgeChange,
  getForgeChange,
  getRunSteps,
  getRunTrace,
  landForgeChange,
  listForgeCheckpoints,
  listForgeXRay,
  Project,
  resolveForgeChange,
  resumeForgeChange,
  retryForgeChange,
  RunItem,
  RunSteer,
  RunStep,
  searchSpaceSymbols,
  SpaceSymbol,
  steerRun,
  Tank,
  TraceSpan,
  undoForgeChange,
} from "../api";
import { buildGroupedModelOptions, Button, ChevronPulse, OculusBeam, OculusBeamText, SegmentedTabs, Select, shortModelName } from "../ui";
import {
  computeOutputTokensPerSec,
  formatElapsed,
  formatFileSize,
  formatRelativeTime,
  formatRouteBadge,
  runWithToast,
  sanitizeChangeTitle,
} from "../utils";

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
  onSteerRun?: (runId: string, message: string, immediate?: boolean) => Promise<void>;
  onCancelRun: (runId: string) => Promise<void>;
  onGoToStream: (spaceId?: string) => void;
  showToast: (msg: string) => void;
}

type StatusFilter = "" | "active" | ForgeChangeStatus;
type DiffMode = "ast" | "raw";
type InspectorMode = "ast" | "raw" | "steps" | "xray";
type ForgingMode = "steps" | "xray";

const ACTIVE_STATUSES = new Set<ForgeChangeStatus>(["forging", "frozen", "gate", "ready", "conflict"]);

const STATUS_LABELS: Record<ForgeChangeStatus, string> = {
  forging: "Forging",
  frozen: "Paused 0 MB RAM",
  gate: "Needs you",
  ready: "Ready",
  landed: "Landed",
  abandoned: "Abandoned",
  conflict: "Conflict",
  failed: "Failed",
  declined: "Declined",
};

function changeLabel(change: ForgeChange, space: string): string {
  const id = change.display_id || (change.number > 0 ? `#${change.number}` : "");
  if (!id) return change.id;
  return change.space_id === space ? id : `${change.space_id} ${id}`;
}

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
  if (status === "failed" || status === "declined") {
    return (
      <span aria-hidden="true" className="font-mono text-xs leading-none text-[var(--crimson)] shrink-0">
        ✕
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

function safeFilenamePart(raw?: string, fallback = "change"): string {
  const cleaned = (raw || "")
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 36);
  return cleaned || fallback;
}

async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fallback below
    }
  }
  if (typeof document === "undefined") return false;
  const textarea = document.createElement("textarea");
  textarea.value = text;
  textarea.setAttribute("readonly", "");
  textarea.style.position = "fixed";
  textarea.style.opacity = "0";
  document.body.appendChild(textarea);
  textarea.select();
  let ok = false;
  try {
    ok = document.execCommand("copy");
  } catch {
    ok = false;
  }
  document.body.removeChild(textarea);
  return ok;
}

function triggerSafeDownload(filename: string, content: string, mimeType: string): void {
  const blob = new Blob([content], { type: mimeType });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  a.rel = "noopener";
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function formatAttrValue(val: unknown): string {
  if (val === null || val === undefined) return "null";
  if (typeof val === "string") return val;
  if (typeof val === "number" || typeof val === "boolean") return String(val);
  try {
    return JSON.stringify(val);
  } catch {
    return String(val);
  }
}

function spanStatusTone(status?: string): string {
  const s = (status || "").toLowerCase();
  if (s === "error" || s === "failed" || s === "blocked") {
    return "border-[var(--crimson)]/50 bg-[var(--crimson)]/15 text-[var(--crimson)]";
  }
  if (s === "running" || s === "in_progress" || s === "cancelled" || s === "interrupted") {
    return "border-[var(--amber)]/45 bg-[var(--amber)]/12 text-[var(--amber)]";
  }
  return "border-emerald-500/35 bg-emerald-500/12 text-emerald-700 dark:text-emerald-400";
}

function spanBarColor(status?: string, service?: string): string {
  const s = (status || "").toLowerCase();
  if (s === "error" || s === "failed" || s === "blocked") return "bg-[var(--crimson)]";
  if (s === "running" || s === "in_progress" || s === "cancelled" || s === "interrupted") return "bg-[var(--amber)]";
  const svc = (service || "").toLowerCase();
  if (svc.includes("llm") || svc.includes("model") || svc.includes("engine")) return "bg-[var(--oculus)]";
  if (svc.includes("sandbox") || svc.includes("worker")) return "bg-emerald-500";
  return "bg-[var(--oculus)]/80";
}

function TraceWaterfallPanel({
  traceId,
  spans,
  loading,
  error,
  hasRun,
}: {
  traceId?: string;
  spans: TraceSpan[];
  loading: boolean;
  error: string;
  hasRun: boolean;
}) {
  const [expandedSpans, setExpandedSpans] = useState<Record<string, boolean>>({});

  const waterfall = useMemo(() => {
    if (spans.length === 0) {
      return { rows: [] as Array<{ span: TraceSpan; depth: number; leftPct: number; widthPct: number }>, totalMs: 0 };
    }
    const bySpanId = new Map<string, TraceSpan>();
    for (const sp of spans) {
      if (sp.span_id) bySpanId.set(sp.span_id, sp);
    }
    const depthCache = new Map<string, number>();
    const getDepth = (sp: TraceSpan, seen = new Set<string>()): number => {
      if (!sp.parent_span_id || !bySpanId.has(sp.parent_span_id) || seen.has(sp.span_id)) return 0;
      if (depthCache.has(sp.span_id)) return depthCache.get(sp.span_id)!;
      seen.add(sp.span_id);
      const d = Math.min(4, getDepth(bySpanId.get(sp.parent_span_id)!, seen) + 1);
      depthCache.set(sp.span_id, d);
      return d;
    };

    const parsedStarts = spans.map((sp) => {
      const t = Date.parse(sp.started_at);
      return Number.isFinite(t) ? t : 0;
    });
    const validStarts = parsedStarts.filter((t) => t > 0);
    const minStart = validStarts.length > 0 ? Math.min(...validStarts) : 0;
    let maxEnd = minStart;
    spans.forEach((sp, i) => {
      const st = parsedStarts[i] || minStart;
      const end = st + Math.max(0, Number(sp.duration_ms) || 0);
      if (end > maxEnd) maxEnd = end;
    });
    const totalMs = Math.max(1, maxEnd - minStart);

    const rows = spans.map((sp, i) => {
      const st = parsedStarts[i] || minStart;
      const dur = Math.max(0, Number(sp.duration_ms) || 0);
      const rawLeft = ((st - minStart) / totalMs) * 100;
      const leftPct = Math.max(0, Math.min(98.5, rawLeft));
      const rawWidth = (dur / totalMs) * 100;
      const widthPct = Math.max(1.5, Math.min(100 - leftPct, rawWidth));
      return { span: sp, depth: getDepth(sp), leftPct, widthPct };
    });

    return { rows, totalMs };
  }, [spans]);

  if (!hasRun) {
    return (
      <div className="border border-dashed border-[var(--hairline)] bg-[var(--stone-0)] p-5 text-center font-mono text-xs text-[var(--ink-muted)]">
        No run trace linked to this change
      </div>
    );
  }
  if (loading && spans.length === 0) {
    return (
      <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-5 space-y-2">
        <OculusBeam variant="hairline" tone="oculus" thickness={2} />
        <div className="font-mono text-xs text-[var(--ink-muted)]">Loading distributed trace waterfall</div>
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
  if (spans.length === 0) {
    return (
      <div className="border border-dashed border-[var(--hairline)] bg-[var(--stone-0)] p-5 text-center font-mono text-xs text-[var(--ink-muted)]">
        No distributed trace spans recorded for this run
      </div>
    );
  }

  return (
    <div className="border border-[var(--hairline)] bg-[var(--stone-0)] overflow-x-auto">
      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 border-b border-[var(--hairline)] bg-[var(--stone-1)] font-mono text-[11px]">
        <div className="flex items-center gap-2">
          <Layers className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
          <span className="font-semibold text-[var(--ink-primary)] uppercase tracking-wider text-[10px]">
            Trace Waterfall
          </span>
          <span className="text-[var(--ink-secondary)] tabular-nums">
            {spans.length} {spans.length === 1 ? "span" : "spans"}
          </span>
          {traceId && (
            <span className="text-[10px] text-[var(--ink-muted)] px-1.5 py-0.5 border border-[var(--hairline)] bg-[var(--stone-0)]">
              {traceId.slice(0, 12)}
            </span>
          )}
        </div>
        <span className="text-[var(--oculus)] tabular-nums font-semibold">
          {Math.round(waterfall.totalMs)}ms total
        </span>
      </div>

      <div className="min-w-[600px] divide-y divide-[var(--hairline)] font-mono text-xs">
        <div className="grid grid-cols-[minmax(170px,1.5fr)_96px_78px_minmax(150px,1.6fr)_68px] gap-2 px-3 py-1.5 bg-[var(--stone-1)]/60 text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
          <span>Operation</span>
          <span>Service</span>
          <span>Status</span>
          <span>Timeline</span>
          <span className="text-right">Duration</span>
        </div>

        {waterfall.rows.map(({ span, depth, leftPct, widthPct }) => {
          const attrEntries = span.attrs ? Object.entries(span.attrs) : [];
          const hasAttrs = attrEntries.length > 0;
          const isExpanded = Boolean(expandedSpans[span.id || span.span_id]);
          const rowKey = span.id || span.span_id;
          return (
            <div key={rowKey} className="bg-[var(--stone-0)]">
              <div
                className={`grid grid-cols-[minmax(170px,1.5fr)_96px_78px_minmax(150px,1.6fr)_68px] gap-2 items-center px-3 py-2 ${
                  hasAttrs ? "hover:bg-[var(--stone-1)]/70 cursor-pointer" : "hover:bg-[var(--stone-1)]/40"
                }`}
                onClick={() => {
                  if (!hasAttrs) return;
                  setExpandedSpans((prev) => ({ ...prev, [rowKey]: !prev[rowKey] }));
                }}
              >
                <div className="flex items-center gap-1.5 min-w-0" style={{ paddingLeft: `${depth * 12}px` }}>
                  {hasAttrs ? (
                    isExpanded ? (
                      <ChevronDown className="w-3 h-3 text-[var(--oculus)] shrink-0" />
                    ) : (
                      <ChevronRight className="w-3 h-3 text-[var(--ink-muted)] shrink-0" />
                    )
                  ) : (
                    <span className="w-3 shrink-0" />
                  )}
                  <span className="text-[var(--ink-primary)] font-medium truncate" title={span.op}>
                    {span.op}
                  </span>
                </div>

                <span
                  className="inline-flex items-center px-1.5 py-0.5 border border-[var(--hairline)] bg-[var(--stone-1)] text-[10px] text-[var(--ink-secondary)] truncate"
                  title={span.service}
                >
                  {span.service || "core"}
                </span>

                <div>
                  <span
                    className={`inline-flex items-center px-1.5 py-0.5 border text-[10px] uppercase tracking-wider ${spanStatusTone(
                      span.status
                    )}`}
                  >
                    {span.status || "ok"}
                  </span>
                </div>

                <div className="relative h-4 bg-[var(--stone-1)] border border-[var(--hairline)] overflow-hidden">
                  <div
                    className={`absolute top-0 bottom-0 ${spanBarColor(span.status, span.service)}`}
                    style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                    title={`${span.op}: ${Math.round(span.duration_ms)}ms`}
                  />
                </div>

                <span className="text-right text-[11px] text-[var(--ink-secondary)] tabular-nums">
                  {Math.round(span.duration_ms)}ms
                </span>
              </div>

              {hasAttrs && isExpanded && (
                <div className="px-4 py-2.5 border-t border-[var(--hairline)] bg-[var(--stone-1)]/60">
                  <div className="text-[10px] uppercase tracking-wider text-[var(--ink-muted)] mb-1.5">
                    Span Attributes
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-1 text-[11px]">
                    {attrEntries.map(([k, v]) => (
                      <div key={k} className="flex items-baseline gap-2 min-w-0">
                        <span className="text-[var(--oculus)] shrink-0">{k}:</span>
                        <span className="text-[var(--ink-secondary)] break-all">{formatAttrValue(v)}</span>
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}

function GlassCockpitStepsPanel({
  change,
  steps,
  steers,
  activeStep,
  activeRun,
  loading,
  error,
  isRunActive,
  steerInput,
  steerBusy,
  onSteerInputChange,
  onSubmitSteer,
}: {
  change: ForgeChange;
  steps: RunStep[];
  steers: RunSteer[];
  activeStep?: RunStep;
  activeRun?: RunItem;
  loading: boolean;
  error: string;
  isRunActive: boolean;
  steerInput: string;
  steerBusy: "" | "queue" | "now";
  onSteerInputChange: (val: string) => void;
  onSubmitSteer: (immediate: boolean) => Promise<void>;
}) {
  const [expandedTails, setExpandedTails] = useState<Record<string, boolean>>({});

  const mergedSteps = useMemo(() => {
    const map = new Map<string, RunStep>();
    for (const s of steps) map.set(s.id, s);
    if (activeStep && (!change.run_id || activeStep.run_id === change.run_id)) {
      map.set(activeStep.id, activeStep);
    }
    return Array.from(map.values()).sort((a, b) => a.seq - b.seq);
  }, [steps, activeStep, change.run_id]);

  const handleSteerFormSubmit = (e: FormEvent) => {
    e.preventDefault();
    void onSubmitSteer(false);
  };

  return (
    <div className="space-y-3">
      {isRunActive && (
        <div className="border border-[var(--oculus)]/35 bg-[var(--stone-0)] p-3.5 space-y-2">
          <OculusBeam variant="hairline" tone="oculus" thickness={2} />
          <div className="flex flex-wrap items-center justify-between gap-2 text-xs font-mono">
            <span className="flex items-center gap-2 min-w-0">
              <ChevronPulse tone="oculus" />
              <OculusBeamText tone="oculus">
                {activeStep
                  ? `${activeStep.phase || "step"} / ${activeStep.step_name}`
                  : activeRun?.status
                    ? `Run ${activeRun.status}`
                    : "Worker active"}
              </OculusBeamText>
            </span>
            <span className="text-[11px] text-[var(--ink-muted)] tabular-nums shrink-0">
              {activeStep
                ? formatElapsed(activeStep.elapsed_ms, activeStep.started_at)
                : formatRelativeTime(change.updated_at || change.created_at)}
            </span>
          </div>
          {(activeStep?.role || activeStep?.model || activeRun?.model) && (
            <div className="text-[11px] font-mono text-[var(--ink-muted)]">
              {formatRouteBadge(
                activeStep?.role || activeRun?.role,
                activeStep?.model || activeRun?.model,
                activeStep?.route_reason || activeRun?.route_reason
              )}
            </div>
          )}
        </div>
      )}

      {error && (
        <div className="border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 p-3 font-mono text-xs text-[var(--crimson)]">
          {error}
        </div>
      )}

      {loading && mergedSteps.length === 0 ? (
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-5 space-y-2">
          <OculusBeam variant="hairline" tone="oculus" thickness={2} />
          <div className="font-mono text-xs text-[var(--ink-muted)]">Loading live execution steps</div>
        </div>
      ) : mergedSteps.length === 0 ? (
        <div className="border border-dashed border-[var(--hairline)] bg-[var(--stone-0)] p-5 text-center font-mono text-xs text-[var(--ink-muted)]">
          {isRunActive ? "Waiting for worker step telemetry" : "No execution steps recorded for this change"}
        </div>
      ) : (
        <div className="space-y-2">
          {mergedSteps.map((st) => {
            const isStepRunning = st.status === "running";
            const detail = st.phase === "tool" ? st.detail : undefined;
            const hasTail = Boolean(detail || st.stdout_tail?.trim() || st.stderr_tail?.trim());
            const showTail = isStepRunning || Boolean(expandedTails[st.id]);
            const stBadge = formatRouteBadge(st.role, st.model, st.route_reason);
            const safeTokPerSec = computeOutputTokensPerSec({
              outputTokens: st.output_tokens,
              durationMs: st.elapsed_ms,
              reportedTokPerSec: st.tokens_per_sec,
            });
            const thinkingText = (st.thinking || "").trim();

            return (
              <div
                key={st.id}
                className={`relative overflow-hidden border bg-[var(--stone-0)] p-3.5 space-y-2 ${
                  isStepRunning
                    ? "border-[var(--oculus)]/45"
                    : st.status === "failed"
                      ? "border-[var(--crimson)]/45"
                      : "border-[var(--hairline)]"
                }`}
              >
                {isStepRunning && (
                  <OculusBeam variant="hairline" tone="oculus" thickness={1} className="absolute inset-x-0 top-0" />
                )}

                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <div className="flex items-center gap-2 min-w-0">
                    {isStepRunning ? (
                      <ChevronPulse tone="oculus" />
                    ) : st.status === "failed" || st.status === "cancelled" ? (
                      <X className={`w-3.5 h-3.5 shrink-0 ${st.status === "failed" ? "text-[var(--crimson)]" : "text-[var(--ink-muted)]"}`} />
                    ) : (
                      <Check className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400 shrink-0" />
                    )}
                    <span className="font-mono text-[10px] uppercase tracking-wider px-1.5 py-0.5 border border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--ink-secondary)] shrink-0">
                      {st.phase || "step"}
                    </span>
                    <span className="font-medium text-[var(--ink-primary)] truncate">{st.step_name}</span>
                    {st.status === "cancelled" && <span className="sr-only">Cancelled</span>}
                  </div>

                  <div className="flex items-center gap-2.5 font-mono text-[10px] text-[var(--ink-secondary)] tabular-nums shrink-0">
                    {typeof st.output_tokens === "number" && st.output_tokens > 0 && (
                      <span className="text-[var(--ink-primary)]">{st.output_tokens} tok</span>
                    )}
                    {safeTokPerSec && (
                      <span className="text-[var(--oculus)]">{safeTokPerSec.toFixed(1)} tok/s</span>
                    )}
                    <span>{formatElapsed(st.elapsed_ms, st.started_at)}</span>
                  </div>
                </div>

                {stBadge && <div className="font-mono text-[10px] text-[var(--ink-muted)]">{stBadge}</div>}

                {thinkingText && (
                  <div className="border-l-2 border-[var(--hairline-strong)] bg-[var(--stone-1)]/55 px-2.5 py-1.5 space-y-1">
                    <div className="font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]/80">
                      Thinking
                    </div>
                    <pre className="font-mono text-[11px] leading-relaxed text-[var(--ink-muted)] whitespace-pre-wrap break-words max-h-28 overflow-y-auto">
                      {thinkingText}
                    </pre>
                  </div>
                )}

                {st.summary && (
                  <p className="text-xs text-[var(--ink-secondary)] leading-relaxed">{st.summary}</p>
                )}

                {st.files_touched && st.files_touched.length > 0 && (
                  <div className="flex flex-wrap gap-1.5 pt-0.5">
                    {st.files_touched.map((f) => (
                      <span
                        key={f}
                        className="px-2 py-0.5 text-[10px] font-mono border border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--ink-secondary)]"
                      >
                        {f}
                      </span>
                    ))}
                  </div>
                )}

                {hasTail && (
                  <div className="pt-1 space-y-1.5">
                    {!isStepRunning && (
                      <button
                        type="button"
                        onClick={() => setExpandedTails((prev) => ({ ...prev, [st.id]: !prev[st.id] }))}
                        className="inline-flex items-center gap-1 text-[11px] font-mono text-[var(--oculus)] hover:underline cursor-pointer"
                      >
                        {showTail ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                        <span>{showTail ? "Hide" : "Show"} {detail ? "tool details" : "output tail"}</span>
                      </button>
                    )}
                    {showTail && (
                      <div className="space-y-1.5">
                        {(detail || st.stdout_tail?.trim()) && (
                          <pre className="text-[11px] font-mono whitespace-pre-wrap break-words bg-[var(--stone-1)] border border-[var(--hairline)] p-2.5 max-h-40 overflow-y-auto text-[var(--ink-primary)]/90">
                            {detail || st.stdout_tail}
                          </pre>
                        )}
                        {st.stderr_tail && st.stderr_tail.trim() && (
                          <pre className="text-[11px] font-mono whitespace-pre-wrap break-words bg-[var(--crimson)]/6 border border-[var(--crimson)]/35 p-2.5 max-h-40 overflow-y-auto text-[var(--crimson)]">
                            {st.stderr_tail}
                          </pre>
                        )}
                      </div>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {steers.length > 0 && (
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-3 space-y-2">
          <div className="font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
            Steering Notes
          </div>
          <div className="space-y-1.5">
            {steers.map((st) => {
              const applied = Boolean(st.applied_at);
              return (
                <div
                  key={st.id}
                  className={`flex flex-wrap items-center justify-between gap-2 px-2.5 py-2 border text-xs ${
                    applied
                      ? "border-emerald-500/30 bg-emerald-500/8"
                      : "border-[var(--amber)]/35 bg-[var(--amber)]/10"
                  }`}
                >
                  <span className="text-[var(--ink-primary)] min-w-0 flex-1 break-words">{st.message}</span>
                  <div className="flex items-center gap-1.5 shrink-0 font-mono text-[10px]">
                    {st.immediate && !applied && (
                      <span className="px-1.5 py-0.5 border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)] uppercase tracking-wider">
                        Immediate
                      </span>
                    )}
                    <span
                      className={`px-1.5 py-0.5 border uppercase tracking-wider ${
                        applied
                          ? "border-emerald-500/40 bg-emerald-500/12 text-emerald-700 dark:text-emerald-400"
                          : "border-[var(--amber)]/45 bg-[var(--amber)]/15 text-[var(--amber)]"
                      }`}
                    >
                      {applied
                        ? `Applied steer${st.applied_step ? ` (${st.applied_step})` : ""}`
                        : "Queued steer"}
                    </span>
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      )}

      {isRunActive && change.run_id && (
        <form
          onSubmit={handleSteerFormSubmit}
          className="border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-3 space-y-2"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-mono text-[10px] uppercase tracking-wider text-[var(--ink-muted)]">
              Live Run Steering
            </span>
            <span className="font-mono text-[10px] text-[var(--ink-muted)]">
              Queue for next step or interrupt in-flight generation
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <input
              value={steerInput}
              onChange={(e) => onSteerInputChange(e.target.value)}
              placeholder="Send a steering instruction to this active run"
              className="flex-1 min-w-[200px] h-8 px-2.5 text-xs border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
            />
            <Button
              type="submit"
              variant="secondary"
              size="sm"
              disabled={Boolean(steerBusy) || !steerInput.trim()}
              loading={steerBusy === "queue"}
            >
              <Send className="w-3.5 h-3.5" /> Queue steer
            </Button>
            <Button
              type="button"
              variant="primary"
              size="sm"
              disabled={Boolean(steerBusy) || !steerInput.trim()}
              loading={steerBusy === "now"}
              onClick={() => void onSubmitSteer(true)}
            >
              <Zap className="w-3.5 h-3.5" /> Steer now
            </Button>
          </div>
        </form>
      )}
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
  onSteerRun,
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
  const [traceId, setTraceId] = useState<string | undefined>(undefined);
  const [traceSpans, setTraceSpans] = useState<TraceSpan[]>([]);
  const [traceLoading, setTraceLoading] = useState(false);
  const [traceError, setTraceError] = useState("");
  const [runSteps, setRunSteps] = useState<RunStep[]>([]);
  const [runSteers, setRunSteers] = useState<RunSteer[]>([]);
  const [stepsLoading, setStepsLoading] = useState(false);
  const [stepsError, setStepsError] = useState("");
  const [steerInput, setSteerInput] = useState("");
  const [steerBusy, setSteerBusy] = useState<"" | "queue" | "now">("");
  const [copiedCloneId, setCopiedCloneId] = useState("");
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

  // The API returns a display name for every configured model. Use it when it is there.
  const displayNames = useMemo(() => {
    const map = new Map<string, string>();
    for (const t of tanks || []) {
      if (t.logical_model && t.display_name) map.set(t.logical_model, t.display_name);
    }
    return map;
  }, [tanks]);

  const modelLabel = (model?: string) => {
    if (!model) return "";
    return displayNames.get(model) || shortModelName(model);
  };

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

  // The list endpoint returns summaries only. The detail carries the diff, the files and the brief,
  // so it is loaded when a change is opened.
  const [detail, setDetail] = useState<ForgeChange | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);

  useEffect(() => {
    const id = selectedChange?.id;
    if (!id) {
      setDetail(null);
      return;
    }
    let cancelled = false;
    setDetailLoading(true);
    void getForgeChange(id)
      .then((full) => {
        if (!cancelled) setDetail(full);
      })
      .catch(() => {
        if (!cancelled) setDetail(null);
      })
      .finally(() => {
        if (!cancelled) setDetailLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [selectedChange?.id, selectedChange?.updated_at]);

  const inspectedChange = useMemo(() => {
    if (!selectedChange) return null;
    if (!detail || detail.id !== selectedChange.id) return selectedChange;
    return {
      ...selectedChange,
      files: detail.files ?? selectedChange.files,
      diff_ast: detail.diff_ast ?? selectedChange.diff_ast,
      diff_text: detail.diff_text ?? selectedChange.diff_text,
      brief: detail.brief ?? selectedChange.brief,
      gate: detail.gate ?? selectedChange.gate,
      summary: detail.summary ?? selectedChange.summary,
      preview_url: detail.preview_url ?? selectedChange.preview_url,
      screenshot_artifact_id: detail.screenshot_artifact_id ?? selectedChange.screenshot_artifact_id,
    };
  }, [selectedChange, detail]);

  useEffect(() => {
    if (!selectedChange) return;
    setInspectorMode((prev) =>
      prev === "xray" || (prev === "steps" && Boolean(selectedChange.run_id))
        ? prev
        : inspectedChange?.diff_ast
          ? "ast"
          : "raw"
    );
    setConfirmAbandonId("");
    setResolveNotes("");
    setForkOpen(false);
    setForkTitle("");
    setForkNote("");
    setForkModel("");
    setSteerInput("");
  }, [selectedChange?.id, selectedChange?.diff_ast, selectedChange?.run_id]);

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
    setTraceId(undefined);
    setTraceSpans([]);
    setTraceError("");
    setRunSteps([]);
    setRunSteers([]);
    setStepsError("");
  }, [selectedChange?.id]);

  const xrayActive = Boolean(
    selectedChange &&
      (selectedChange.status === "forging" ? forgingMode === "xray" : inspectorMode === "xray")
  );

  const stepsActive = Boolean(
    selectedChange &&
      (selectedChange.status === "forging" ? forgingMode === "steps" : inspectorMode === "steps")
  );

  const liveStepForSelected = selectedChange?.run_id ? activeSteps[selectedChange.run_id] : undefined;

  useEffect(() => {
    if (!stepsActive || !selectedChange?.run_id) return;
    let cancelled = false;
    setStepsLoading(true);
    setStepsError("");
    void getRunSteps(selectedChange.run_id)
      .then((res) => {
        if (!cancelled) {
          setRunSteps(res.steps);
          setRunSteers(res.steers);
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) setStepsError(err instanceof Error ? err.message : "Failed to load execution steps");
      })
      .finally(() => {
        if (!cancelled) setStepsLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [
    stepsActive,
    selectedChange?.id,
    selectedChange?.run_id,
    selectedChange?.updated_at,
    liveStepForSelected?.id,
    liveStepForSelected?.seq,
    liveStepForSelected?.status,
  ]);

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

    if (selectedChange.run_id) {
      setTraceLoading(true);
      setTraceError("");
      void getRunTrace(selectedChange.run_id)
        .then((res) => {
          if (!cancelled) {
            setTraceId(res.trace_id);
            setTraceSpans(res.spans);
          }
        })
        .catch((err: unknown) => {
          if (!cancelled) setTraceError(err instanceof Error ? err.message : "Failed to load distributed trace");
        })
        .finally(() => {
          if (!cancelled) setTraceLoading(false);
        });
    } else {
      setTraceId(undefined);
      setTraceSpans([]);
      setTraceLoading(false);
      setTraceError("");
    }
    return () => {
      cancelled = true;
    };
  }, [xrayActive, selectedChange?.id, selectedChange?.run_id, selectedChange?.updated_at]);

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
        const landed = `Landed ${changeLabel(change, spaceFilter)} on main`;
        if (res.mirror_error) {
          showToast(`${landed} (${countLabel}, mirror warning: ${res.mirror_error})`);
        } else {
          showToast(`${landed} (${countLabel})`);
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
        showToast(`Rolled back ${changeLabel(change, spaceFilter)}`);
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
        showToast(`Resolved ${changeLabel(change, spaceFilter)}`);
      },
      "Resolve failed",
      showToast
    );
    setBusyAction("");
  };

  const handleDecide = async (change: ForgeChange, choice: "approve" | "retry" | "decline") => {
    setBusyAction(`decide:${change.id}`);
    await runWithToast(
      async () => {
        await decideForgeChange(change.id, choice);
        await onRefresh();
        const label = choice === "approve" ? "Approved" : choice === "retry" ? "Retry started" : "Declined";
        showToast(`${label} ${changeLabel(change, spaceFilter)}`);
      },
      "Decision failed",
      showToast
    );
    setBusyAction("");
  };

  const handleRetry = async (change: ForgeChange) => {
    setBusyAction(`retry:${change.id}`);
    await runWithToast(
      async () => {
        await retryForgeChange(change.id);
        await onRefresh();
        showToast(`Retry started for ${changeLabel(change, spaceFilter)}`);
      },
      "Retry failed",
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
        showToast(`Abandoned ${changeLabel(change, spaceFilter)}`);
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
        showToast(`Froze ${changeLabel(change, spaceFilter)} at 0 MB RAM`);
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
        showToast(`Resumed ${changeLabel(change, spaceFilter)} from checkpoint`);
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
    setForkTitle(`Fork of ${sanitizeChangeTitle(change.title, change.space_id, 56)}`);
    setForkNote("");
    setForkOpen(true);
  };

  const handleCopyClone = async (change: ForgeChange) => {
    const cloneCmd = `git clone ${window.location.origin}/git/${change.space_id}.git`;
    const ok = await copyTextToClipboard(cloneCmd);
    if (!ok) {
      showToast("Clipboard unavailable. Copy clone URL manually");
      return;
    }
    setCopiedCloneId(change.id);
    showToast(`Copied clone command for ${change.space_id}`);
    window.setTimeout(() => {
      setCopiedCloneId((cur) => (cur === change.id ? "" : cur));
    }, 1800);
  };

  const handleExportPatch = async (change: ForgeChange) => {
    setBusyAction(`export-patch:${change.id}`);
    await runWithToast(
      async () => {
        let patch = (inspectedChange?.diff_text || inspectedChange?.diff_ast || "").trim();
        if (!patch) {
          const full = await getForgeChange(change.id);
          patch = (full.diff_text || full.diff_ast || "").trim();
        }
        if (!patch) {
          showToast("No patch available to export");
          return;
        }
        const slug = safeFilenamePart(sanitizeChangeTitle(change.title, change.space_id, 40), "patch");
        const filename = `${safeFilenamePart(change.space_id, "space")}_${slug}.patch`;
        triggerSafeDownload(filename, `${patch}\n`, "text/x-diff;charset=utf-8");
        showToast(`Exported patch (${filename})`);
      },
      "Export patch failed",
      showToast
    );
    setBusyAction("");
  };

  const handleExportFiles = async (change: ForgeChange) => {
    setBusyAction(`export-files:${change.id}`);
    await runWithToast(
      async () => {
        let files = inspectedChange?.files;
        if (!files || Object.keys(files).length === 0) {
          const full = await getForgeChange(change.id);
          files = full.files;
        }
        const fileKeys = files ? Object.keys(files).sort() : [];
        if (!files || fileKeys.length === 0) {
          showToast("No changed files available to export");
          return;
        }
        const payload = {
          space_id: change.space_id,
          title: sanitizeChangeTitle(change.title, change.space_id),
          status: change.status,
          exported_at: new Date().toISOString(),
          file_count: fileKeys.length,
          files,
        };
        const slug = safeFilenamePart(sanitizeChangeTitle(change.title, change.space_id, 36), "files");
        const filename = `${safeFilenamePart(change.space_id, "space")}_${slug}_files.json`;
        triggerSafeDownload(filename, `${JSON.stringify(payload, null, 2)}\n`, "application/json;charset=utf-8");
        showToast(`Exported ${fileKeys.length} ${fileKeys.length === 1 ? "file" : "files"} (${filename})`);
      },
      "Export files failed",
      showToast
    );
    setBusyAction("");
  };

  const handleInlineSteer = async (immediate: boolean) => {
    const runId = selectedChange?.run_id;
    const msg = steerInput.trim();
    if (!runId || !msg || steerBusy) return;
    setSteerBusy(immediate ? "now" : "queue");
    await runWithToast(
      async () => {
        if (onSteerRun) {
          await onSteerRun(runId, msg, immediate);
        } else {
          await steerRun(runId, msg, immediate);
          await onRefresh();
        }
        setSteerInput("");
        const res = await getRunSteps(runId);
        setRunSteps(res.steps);
        setRunSteers(res.steers);
        showToast(immediate ? "Steer now sent (interrupting active step)" : "Queued steer for next step");
      },
      "Steer failed",
      showToast
    );
    setSteerBusy("");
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
        showToast(`Created ${changeLabel(forked, spaceFilter)}`);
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
  const isSelectedRunActive = Boolean(
    selectedChange &&
      (selectedChange.status === "forging" || activeRun?.status === "running" || activeRun?.status === "queued")
  );
  const selectedTitle = selectedChange ? sanitizeChangeTitle(selectedChange.title, selectedChange.space_id) : "";
  const gate: ForgeGate | undefined = inspectedChange?.gate;
  const activeDiffMode: DiffMode =
    inspectorMode === "raw" ? "raw" : inspectorMode === "ast" ? "ast" : inspectedChange?.diff_ast ? "ast" : "raw";
  const activeDiffText = inspectedChange
    ? activeDiffMode === "ast"
      ? inspectedChange.diff_ast || inspectedChange.diff_text || ""
      : inspectedChange.diff_text || inspectedChange.diff_ast || ""
    : "";

  const previewHref = selectedChange?.preview_url
    ? selectedChange.preview_url.startsWith("/") || /^https?:\/\//i.test(selectedChange.preview_url)
      ? selectedChange.preview_url
      : `/preview/${encodeURIComponent(selectedChange.id)}/`
    : "";

  const renderExportUtilityBar = (change: ForgeChange) => (
    <div className="flex flex-wrap items-center gap-1.5 pt-2 border-t border-[var(--hairline)]">
      <Button
        variant="ghost"
        size="sm"
        onClick={() => void handleCopyClone(change)}
        title={`git clone ${window.location.origin}/git/${change.space_id}.git`}
      >
        {copiedCloneId === change.id ? (
          <>
            <Check className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400" /> Copied clone
          </>
        ) : (
          <>
            <Copy className="w-3.5 h-3.5" /> Copy clone
          </>
        )}
      </Button>
      <Button
        variant="ghost"
        size="sm"
        disabled={Boolean(busyAction)}
        loading={busyAction === `export-patch:${change.id}`}
        onClick={() => void handleExportPatch(change)}
      >
        <Download className="w-3.5 h-3.5" /> Export patch
      </Button>
      <Button
        variant="ghost"
        size="sm"
        disabled={Boolean(busyAction)}
        loading={busyAction === `export-files:${change.id}`}
        onClick={() => void handleExportFiles(change)}
      >
        <FileCode2 className="w-3.5 h-3.5" /> Export files
      </Button>
    </div>
  );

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
                  {ch.status === "forging" ? (
                    <OculusBeam variant="hairline" tone="oculus" thickness={2} className="absolute inset-x-0 top-0" />
                  ) : (
                    <span
                      aria-hidden="true"
                      className={`absolute inset-x-0 top-0 h-[2px] ${
                        ch.status === "frozen"
                          ? "bg-sky-400/70"
                          : ch.status === "ready" || ch.status === "gate"
                            ? "bg-[var(--amber)]/75"
                            : ch.status === "landed"
                              ? "bg-emerald-500/65"
                              : "bg-[var(--crimson)]/65"
                      }`}
                    />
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
                            {changeLabel(ch, spaceFilter)}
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
                        {sanitizeChangeTitle(ch.title, ch.space_id)}
                      </div>

                      <div className="flex items-center justify-between gap-2 font-mono text-[11px] tabular-nums">
                        <span className="text-[10px] uppercase tracking-wider text-[var(--ink-muted)] truncate">
                          {STATUS_LABELS[ch.status]}
                        </span>
                        <span className="flex items-center gap-2 shrink-0">
                          <span className="text-emerald-600 dark:text-emerald-400">+{ch.additions}</span>
                          <span className="text-[var(--crimson)]">-{ch.deletions}</span>
                        </span>
                      </div>

                      {(ch.model || (ch.step_total || 0) > 0) && (
                        <div className="flex items-center gap-2 font-mono text-[10px] text-[var(--ink-muted)]">
                          {ch.model && <span className="truncate">{modelLabel(ch.model)}</span>}
                          {(ch.step_total || 0) > 0 && (
                            <span className="shrink-0">step {Math.min((ch.step_done || 0) + 1, ch.step_total || 1)} of {ch.step_total}</span>
                          )}
                          {ch.current_step && <span className="truncate">{ch.current_step}</span>}
                        </div>
                      )}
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
                        {changeLabel(selectedChange, spaceFilter)}
                      </span>
                      <StatusBadge status={selectedChange.status} />
                      {latestCheckpoint && <CheckpointBadge checkpoint={latestCheckpoint} />}
                    </div>
                    <h1 className="font-display text-base sm:text-lg font-semibold text-[var(--ink-primary)]">
                      {selectedTitle}
                    </h1>
                    {inspectedChange?.summary && (
                      <p className="text-xs sm:text-sm text-[var(--ink-secondary)] leading-relaxed">
                        {inspectedChange?.summary}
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

                {renderExportUtilityBar(selectedChange)}

                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    {forgingMode === "xray" ? (
                      <Shield className="w-4 h-4 text-[var(--oculus)]" />
                    ) : (
                      <Activity className="w-4 h-4 text-[var(--oculus)]" />
                    )}
                    <span className="font-display text-xs font-semibold uppercase tracking-wider text-[var(--ink-secondary)]">
                      {forgingMode === "xray" ? "X-Ray and Trace Waterfall" : "Glass-Cockpit Steps"}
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
                  <div className="space-y-3">
                    <TraceWaterfallPanel
                      traceId={traceId}
                      spans={traceSpans}
                      loading={traceLoading}
                      error={traceError}
                      hasRun={Boolean(selectedChange.run_id)}
                    />
                    <XRayTelemetryPanel events={xrayEvents} loading={xrayLoading} error={xrayError} />
                  </div>
                ) : (
                  <GlassCockpitStepsPanel
                    change={selectedChange}
                    steps={runSteps}
                    steers={runSteers}
                    activeStep={activeStep}
                    activeRun={activeRun}
                    loading={stepsLoading}
                    error={stepsError}
                    isRunActive={isSelectedRunActive}
                    steerInput={steerInput}
                    steerBusy={steerBusy}
                    onSteerInputChange={setSteerInput}
                    onSubmitSteer={handleInlineSteer}
                  />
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
                        {changeLabel(selectedChange, spaceFilter)}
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
                      {selectedTitle}
                    </h1>
                    {inspectedChange?.summary && (
                      <p className="text-xs sm:text-sm text-[var(--ink-secondary)] leading-relaxed">
                        {inspectedChange?.summary}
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

                {selectedChange.status === "gate" && (
                  <div className="border border-[var(--amber)]/40 bg-[var(--amber)]/8 p-4 space-y-3">
                    <div className="flex items-center gap-2">
                      <ShieldAlert className="w-4 h-4 text-[var(--amber)] shrink-0" />
                      <span className="font-mono text-[11px] uppercase tracking-wider font-semibold text-[var(--amber)]">
                        This change needs you
                      </span>
                    </div>
                    {gate?.question && (
                      <p className="text-sm text-[var(--ink-primary)] leading-relaxed">{gate.question}</p>
                    )}
                    {gate?.at_stake && (
                      <p className="text-xs text-[var(--ink-secondary)]">{gate.at_stake}</p>
                    )}
                    {gate?.causes && gate.causes.length > 0 && (
                      <ul className="space-y-1 text-xs text-[var(--ink-secondary)] font-mono">
                        {gate.causes.map((cause, ci) => (
                          <li key={`${cause.model}-${ci}`}>
                            {modelLabel(cause.model)} · {cause.attempts} attempt{cause.attempts === 1 ? "" : "s"}: {cause.reason}
                          </li>
                        ))}
                      </ul>
                    )}
                    {gate?.options && gate.options.length > 0 && (
                      <ul className="space-y-1 text-xs text-[var(--ink-secondary)] font-mono">
                        {gate.options.map((opt) => (
                          <li key={opt.key}>
                            {opt.label}
                            {opt.model ? ` · ${modelLabel(opt.model)}` : ""}
                            {opt.tier ? ` · ${opt.tier}` : ""}
                          </li>
                        ))}
                      </ul>
                    )}
                    <div className="flex flex-wrap items-center gap-2 pt-1">
                      <Button
                        variant="primary"
                        size="md"
                        disabled={Boolean(busyAction)}
                        loading={busyAction === `decide:${selectedChange.id}`}
                        onClick={() => void handleDecide(selectedChange, "approve")}
                      >
                        <Check className="w-3.5 h-3.5" /> Approve
                      </Button>
                      <Button
                        variant="secondary"
                        size="md"
                        disabled={Boolean(busyAction)}
                        onClick={() => void handleDecide(selectedChange, "retry")}
                      >
                        <RotateCcw className="w-3.5 h-3.5" /> Retry
                      </Button>
                      <Button
                        variant="ghost"
                        size="md"
                        disabled={Boolean(busyAction)}
                        onClick={() => void handleDecide(selectedChange, "decline")}
                      >
                        <X className="w-3.5 h-3.5" /> Decline
                      </Button>
                    </div>
                    <p className="text-[11px] text-[var(--ink-muted)]">
                      A change that needs you is never landed. Land is offered once it is ready.
                    </p>
                  </div>
                )}

                {renderExportUtilityBar(selectedChange)}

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
                    {inspectedChange?.screenshot_artifact_id && (
                      <a
                        href={artifactDownloadUrl(inspectedChange.screenshot_artifact_id)}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="block border border-[var(--hairline)] bg-[var(--stone-1)] overflow-hidden"
                      >
                        <img
                          src={artifactDownloadUrl(inspectedChange.screenshot_artifact_id)}
                          alt={`Screenshot for ${selectedTitle}`}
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

                    {selectedChange.status === "ready" && (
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

                    {(selectedChange.status === "failed" || selectedChange.status === "abandoned" || selectedChange.status === "declined") && (
                      <Button
                        variant="primary"
                        size="md"
                        disabled={Boolean(busyAction)}
                        loading={busyAction === `retry:${selectedChange.id}`}
                        onClick={() => void handleRetry(selectedChange)}
                      >
                        <RotateCcw className="w-3.5 h-3.5" /> Retry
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

                    {selectedChange.status === "conflict" && (
                      <div className="flex flex-wrap items-center gap-1.5">
                        <input
                          value={resolveNotes}
                          onChange={(e) => setResolveNotes(e.target.value)}
                          placeholder="Resolution note (optional)"
                          className="h-9 px-2.5 text-xs border border-[var(--hairline-strong)] bg-[var(--stone-0)] text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)] w-48 sm:w-56"
                        />
                        <Button
                          variant="primary"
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
                  ) : selectedChange.status !== "forging" && inspectorMode === "steps" ? (
                    <Activity className="w-4 h-4 text-[var(--oculus)]" />
                  ) : (
                    <Code2 className="w-4 h-4 text-[var(--oculus)]" />
                  )}
                  <h2 className="font-display text-sm font-semibold text-[var(--ink-primary)]">
                    {selectedChange.status !== "forging" && inspectorMode === "xray"
                      ? "X-Ray and Trace Waterfall"
                      : selectedChange.status !== "forging" && inspectorMode === "steps"
                        ? "Glass-Cockpit Steps"
                        : "Diff"}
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
                    options={
                      selectedChange.run_id
                        ? [
                            { value: "ast", label: "AST diff" },
                            { value: "raw", label: "Raw diff" },
                            { value: "steps", label: "Steps" },
                            { value: "xray", label: "X-Ray" },
                          ]
                        : [
                            { value: "ast", label: "AST diff" },
                            { value: "raw", label: "Raw diff" },
                            { value: "xray", label: "X-Ray" },
                          ]
                    }
                  />
                )}
              </div>

              {selectedChange.status !== "forging" && inspectorMode === "xray" ? (
                <div className="space-y-3">
                  <TraceWaterfallPanel
                    traceId={traceId}
                    spans={traceSpans}
                    loading={traceLoading}
                    error={traceError}
                    hasRun={Boolean(selectedChange.run_id)}
                  />
                  <XRayTelemetryPanel events={xrayEvents} loading={xrayLoading} error={xrayError} />
                </div>
              ) : selectedChange.status !== "forging" && inspectorMode === "steps" ? (
                <GlassCockpitStepsPanel
                  change={selectedChange}
                  steps={runSteps}
                  steers={runSteers}
                  activeStep={activeStep}
                  activeRun={activeRun}
                  loading={stepsLoading}
                  error={stepsError}
                  isRunActive={isSelectedRunActive}
                  steerInput={steerInput}
                  steerBusy={steerBusy}
                  onSteerInputChange={setSteerInput}
                  onSubmitSteer={handleInlineSteer}
                />
              ) : activeDiffText ? (
                <DiffLines content={activeDiffText} />
              ) : (
                <div className="border border-dashed border-[var(--hairline)] bg-[var(--stone-0)] p-6 text-center font-mono text-xs text-[var(--ink-muted)]">
                  {detailLoading ? "Loading the change detail" : "No diff captured for this change"}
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
