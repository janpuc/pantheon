import React, { useState } from "react";
import { Activity, CheckCircle2, ChevronDown, ChevronRight, RefreshCw, Send, XCircle } from "lucide-react";
import { RunItem, RunSteer, RunStep } from "./api";
import { Button, SlideDrawer } from "./ui";

export function formatRouteBadge(role?: string, model?: string, reason?: string): string {
  const shortModel = model ? model.split("/").pop() || model : "";
  const parts: string[] = [];
  if (role) parts.push(role);
  if (shortModel) parts.push(shortModel);
  const head = parts.join(" · ");
  if (!head) return "";
  return reason ? `${head} (${reason})` : head;
}

function formatElapsed(ms?: number, startedAt?: string): string {
  let val = ms || 0;
  if (val <= 0 && startedAt) {
    val = Math.max(0, Date.now() - new Date(startedAt).getTime());
  }
  if (val < 1000) return `${Math.round(val)}ms`;
  const secs = Math.floor(val / 1000);
  if (secs < 60) return `${secs}s`;
  return `${Math.floor(secs / 60)}m ${secs % 60}s`;
}

interface NowRunningBarProps {
  runs: RunItem[];
  activeSteps: Record<string, RunStep>;
  onInspect: (run: RunItem) => void;
  onSteer: (runId: string, message: string) => Promise<void>;
  onCancel: (runId: string) => Promise<void>;
}

export function NowRunningBar({ runs, activeSteps, onInspect, onSteer, onCancel }: NowRunningBarProps) {
  const [steerOpen, setSteerOpen] = useState(false);
  const [steerMsg, setSteerMsg] = useState("");
  const [busy, setBusy] = useState(false);

  const active = runs.filter((r) => r.status === "running" || r.status === "queued");
  if (active.length === 0) return null;

  const primary = active[0];
  const step = activeSteps[primary.id];
  const badge = formatRouteBadge(
    step?.role || primary.role,
    step?.model || primary.model,
    step?.route_reason || primary.route_reason
  );

  async function submitSteer(e: React.FormEvent) {
    e.preventDefault();
    if (!steerMsg.trim()) return;
    setBusy(true);
    try {
      await onSteer(primary.id, steerMsg.trim());
      setSteerMsg("");
      setSteerOpen(false);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="shrink-0 border-b border-[var(--cr-border)] bg-[var(--cr-accent-dim)] px-4 py-1.5">
      <div className="flex items-center justify-between gap-3 text-xs">
        <div className="flex items-center gap-2 min-w-0">
          <RefreshCw className="w-3.5 h-3.5 text-[#0891b2] dark:text-[#22d3ee] animate-spin shrink-0" />
          <span className="font-semibold text-[#0891b2] dark:text-[#22d3ee] shrink-0">Now Running</span>
          <span className="font-mono truncate text-[var(--cr-text)]">{primary.project_id}</span>
          {step?.phase && (
            <span className="font-mono text-[10px] px-1.5 py-0.5 rounded border border-[var(--cr-border-accent)] bg-[var(--cr-accent-dim)] text-[#0891b2] dark:text-[#22d3ee] shrink-0">
              {step.phase}
            </span>
          )}
          {badge && <span className="hidden md:inline font-mono text-[11px] text-[var(--cr-muted)] truncate">{badge}</span>}
          <span className="font-mono text-[11px] text-[var(--cr-muted)] shrink-0">
            {formatElapsed(step?.elapsed_ms, step?.started_at || primary.started_at)}
          </span>
          {active.length > 1 && (
            <span className="font-mono text-[10px] text-[var(--cr-muted)] shrink-0">+{active.length - 1} more</span>
          )}
        </div>
        <div className="flex items-center gap-1.5 shrink-0">
          <Button variant="secondary" size="sm" onClick={() => onInspect(primary)} className="h-7 px-2.5">
            Inspect
          </Button>
          <Button variant="secondary" size="sm" onClick={() => setSteerOpen((s) => !s)} className="h-7 px-2.5">
            Steer
          </Button>
          <Button variant="danger" size="sm" onClick={() => void onCancel(primary.id)} className="h-7 px-2.5">
            Cancel
          </Button>
        </div>
      </div>
      {steerOpen && (
        <form onSubmit={submitSteer} className="mt-2 flex items-center gap-2">
          <input
            value={steerMsg}
            onChange={(e) => setSteerMsg(e.target.value)}
            placeholder={`Steer run ${primary.id.slice(0, 10)} before its next iteration`}
            className="flex-1 rounded-md text-xs border border-[var(--cr-border)] bg-[var(--cr-bg)] px-2.5 py-1.5 focus:outline-none focus:border-[#0891b2] dark:focus:border-[#22d3ee]"
          />
          <Button type="submit" variant="primary" size="sm" disabled={busy || !steerMsg.trim()}>
            <Send className="w-3 h-3" /> Send
          </Button>
        </form>
      )}
    </div>
  );
}

interface StepRailModalProps {
  run: RunItem;
  steps: RunStep[];
  steers: RunSteer[];
  onClose: () => void;
  onSteer: (runId: string, message: string) => Promise<void>;
  onCancel: (runId: string) => Promise<void>;
}

export function StepRailModal({ run, steps, steers, onClose, onSteer, onCancel }: StepRailModalProps) {
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [steerText, setSteerText] = useState("");
  const [sending, setSending] = useState(false);

  const isActive = run.status === "running" || run.status === "queued";
  const badge = formatRouteBadge(run.role, run.model, run.route_reason);

  async function handleSubmitSteer(e: React.FormEvent) {
    e.preventDefault();
    if (!steerText.trim()) return;
    setSending(true);
    try {
      await onSteer(run.id, steerText.trim());
      setSteerText("");
    } finally {
      setSending(false);
    }
  }

  return (
    <SlideDrawer
      open={true}
      onClose={onClose}
      title={
        <>
          <Activity className="w-4 h-4 text-[#0891b2] dark:text-[#22d3ee] shrink-0" />
          <span className="truncate">Step Rail: {run.project_id}</span>
          <span
            className={`text-[10px] font-mono px-2 py-0.5 rounded border shrink-0 ${
              run.status === "succeeded"
                ? "border-[var(--cr-border)] bg-[var(--cr-bg)] text-[var(--cr-muted)]"
                : isActive
                ? "border-[var(--cr-border-accent)] bg-[var(--cr-accent-dim)] text-[#0891b2] dark:text-[#22d3ee]"
                : "border-red-500/35 bg-red-500/10 text-[#dc2626] dark:text-[#ef4444]"
            }`}
          >
            {run.status}
          </span>
        </>
      }
      subtitle={`${run.id}${badge ? ` · ${badge}` : ""}`}
      headerActions={
        <>
          {run.status === "succeeded" && (
            <a
              href={`/preview/${encodeURIComponent(run.id)}/`}
              target="_blank"
              rel="noreferrer"
              className="h-8 inline-flex items-center px-2.5 rounded-md text-xs font-medium border border-[var(--cr-border)] bg-[var(--cr-bg)] text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] transition"
            >
              Preview
            </a>
          )}
          {isActive && (
            <Button variant="danger" size="sm" onClick={() => void onCancel(run.id)}>
              Cancel Run
            </Button>
          )}
        </>
      }
      footer={
        isActive ? (
          <form onSubmit={handleSubmitSteer} className="flex items-center gap-2">
            <input
              value={steerText}
              onChange={(e) => setSteerText(e.target.value)}
              placeholder="Steer this active run before the next step"
              className="flex-1 rounded-md border border-[var(--cr-border)] bg-[var(--cr-bg)] px-3 py-2 text-xs focus:outline-none focus:border-[#0891b2] dark:focus:border-[#22d3ee]"
            />
            <Button type="submit" variant="primary" disabled={sending || !steerText.trim()}>
              <Send className="w-3.5 h-3.5" /> Steer
            </Button>
          </form>
        ) : undefined
      }
    >
      {steps.length === 0 ? (
        <p className="text-xs text-[var(--cr-muted)] font-mono">Waiting for first step event</p>
      ) : (
        <ol className="relative border-l border-[var(--cr-border)] ml-2 space-y-3">
          {steps.map((st) => {
            const isOpen = !!expanded[st.id];
            const hasTail = Boolean(st.stdout_tail || st.stderr_tail);
            const stBadge = formatRouteBadge(st.role, st.model, st.route_reason);
            return (
              <li key={st.id} className="ml-4">
                <span
                  className={`absolute -left-[5.5px] mt-2.5 w-2.5 h-2.5 rounded-full border border-[var(--cr-surface)] ${
                    st.status === "done"
                      ? "bg-[#0891b2] dark:bg-[#22d3ee]"
                      : st.status === "failed"
                      ? "bg-[#dc2626] dark:bg-[#ef4444]"
                      : "bg-[#d97706] dark:bg-[#f59e0b]"
                  }`}
                />
                <div className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3.5 space-y-1.5">
                  <div className="flex items-center justify-between gap-2 text-xs">
                    <div className="flex items-center gap-2 min-w-0">
                      {st.status === "done" ? (
                        <CheckCircle2 className="w-3.5 h-3.5 text-[#0891b2] dark:text-[#22d3ee] shrink-0" />
                      ) : st.status === "failed" ? (
                        <XCircle className="w-3.5 h-3.5 text-[#dc2626] dark:text-[#ef4444] shrink-0" />
                      ) : (
                        <RefreshCw className="w-3.5 h-3.5 text-[#d97706] dark:text-[#f59e0b] animate-spin shrink-0" />
                      )}
                      <span className="font-mono font-semibold text-[11px] text-[var(--cr-muted)]">{st.phase}</span>
                      <span className="font-medium truncate">{st.step_name}</span>
                    </div>
                    <div className="flex items-center gap-2 font-mono text-[10px] text-[var(--cr-muted)] shrink-0">
                      {st.tokens_per_sec && st.tokens_per_sec > 0 ? (
                        <span className="text-[#0891b2] dark:text-[#22d3ee]">{st.tokens_per_sec.toFixed(1)} tok/s</span>
                      ) : null}
                      <span>{formatElapsed(st.elapsed_ms, st.started_at)}</span>
                    </div>
                  </div>

                  {stBadge && <div className="font-mono text-[10px] text-[var(--cr-muted)]">{stBadge}</div>}
                  {st.summary && <p className="text-xs text-[var(--cr-text)]/90">{st.summary}</p>}

                  {st.files_touched && st.files_touched.length > 0 && (
                    <div className="flex flex-wrap gap-1 pt-0.5">
                      {st.files_touched.map((f) => (
                        <span
                          key={f}
                          className="font-mono text-[10px] px-1.5 py-0.5 rounded border border-[var(--cr-border)] bg-[var(--cr-elevated)] text-[var(--cr-text)]"
                        >
                          {f}
                        </span>
                      ))}
                    </div>
                  )}

                  {hasTail && (
                    <div className="pt-1">
                      <button
                        type="button"
                        onClick={() => setExpanded((prev) => ({ ...prev, [st.id]: !prev[st.id] }))}
                        className="inline-flex items-center gap-1 text-[11px] font-mono text-[#0891b2] dark:text-[#22d3ee] hover:underline cursor-pointer"
                      >
                        {isOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                        {isOpen ? "Hide output tail" : "Show output tail"}
                      </button>
                      {isOpen && (
                        <div className="mt-1.5 space-y-1.5">
                          {st.stdout_tail && (
                            <pre className="rounded-md text-[10px] font-mono whitespace-pre-wrap bg-[var(--cr-surface)] border border-[var(--cr-border)] p-2.5 max-h-48 overflow-y-auto text-[var(--cr-text)]">
                              {st.stdout_tail}
                            </pre>
                          )}
                          {st.stderr_tail && (
                            <pre className="rounded-md text-[10px] font-mono whitespace-pre-wrap bg-red-500/5 border border-red-500/30 p-2.5 max-h-48 overflow-y-auto text-[#dc2626] dark:text-[#ef4444]">
                              {st.stderr_tail}
                            </pre>
                          )}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              </li>
            );
          })}
        </ol>
      )}

      {steers.length > 0 && (
        <div className="pt-4 border-t border-[var(--cr-border)] space-y-2">
          <h4 className="text-xs font-semibold text-[var(--cr-muted)]">Steering notes</h4>
          {steers.map((st) => (
            <div
              key={st.id}
              className="rounded-md border border-amber-500/30 bg-amber-500/8 px-3 py-2 text-xs flex items-center justify-between gap-2"
            >
              <span>{st.message}</span>
              <span className="font-mono text-[10px] text-[var(--cr-muted)] shrink-0">
                {st.applied_at ? `applied (${st.applied_step || "next"})` : "queued"}
              </span>
            </div>
          ))}
        </div>
      )}
    </SlideDrawer>
  );
}
