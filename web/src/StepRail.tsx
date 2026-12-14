import React, { useState } from "react";
import { Activity, CheckCircle2, ChevronDown, ChevronRight, RefreshCw, Send, X, XCircle } from "lucide-react";
import { RunItem, RunSteer, RunStep } from "./api";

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
  const badge = formatRouteBadge(step?.role || primary.role, step?.model || primary.model, step?.route_reason || primary.route_reason);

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
    <div className="shrink-0 border-b border-blue-500/25 bg-blue-500/8 dark:bg-blue-500/10 px-4 py-1.5">
      <div className="flex items-center justify-between gap-3 text-xs">
        <div className="flex items-center gap-2 min-w-0">
          <RefreshCw className="w-3.5 h-3.5 text-blue-500 animate-spin shrink-0" />
          <span className="font-semibold text-blue-700 dark:text-blue-300 shrink-0">Now Running</span>
          <span className="font-mono truncate text-zinc-700 dark:text-zinc-200">{primary.project_id}</span>
          {step?.phase && (
            <span className="font-mono text-[10px] px-1.5 py-0.5 rounded bg-blue-500/15 text-blue-700 dark:text-blue-300 shrink-0">
              {step.phase}
            </span>
          )}
          {badge && <span className="hidden md:inline font-mono text-[11px] text-zinc-500 truncate">{badge}</span>}
          <span className="font-mono text-[11px] text-zinc-500 shrink-0">
            {formatElapsed(step?.elapsed_ms, step?.started_at || primary.started_at)}
          </span>
          {active.length > 1 && (
            <span className="font-mono text-[10px] text-zinc-500 shrink-0">+{active.length - 1} more</span>
          )}
        </div>
        <div className="flex items-center gap-1.5 shrink-0">
          <button
            onClick={() => onInspect(primary)}
            className="px-2 py-0.5 rounded border border-blue-500/30 text-blue-700 dark:text-blue-300 hover:bg-blue-500/15 font-medium cursor-pointer"
          >
            Inspect
          </button>
          <button
            onClick={() => setSteerOpen((s) => !s)}
            className="px-2 py-0.5 rounded border border-zinc-300 dark:border-zinc-700 hover:bg-zinc-200/50 dark:hover:bg-zinc-800 font-medium cursor-pointer"
          >
            Steer
          </button>
          <button
            onClick={() => void onCancel(primary.id)}
            className="px-2 py-0.5 rounded border border-red-500/30 text-red-600 dark:text-red-400 hover:bg-red-500/10 font-medium cursor-pointer"
          >
            Cancel
          </button>
        </div>
      </div>
      {steerOpen && (
        <form onSubmit={submitSteer} className="mt-2 flex items-center gap-2">
          <input
            value={steerMsg}
            onChange={(e) => setSteerMsg(e.target.value)}
            placeholder={`Steer run ${primary.id.slice(0, 10)} before its next iteration`}
            className="flex-1 text-xs rounded-lg border border-zinc-300 dark:border-zinc-700 bg-white dark:bg-[#0d0f12] px-2.5 py-1.5 focus:outline-none focus:ring-1 focus:ring-blue-500"
          />
          <button
            type="submit"
            disabled={busy || !steerMsg.trim()}
            className="inline-flex items-center gap-1 text-xs font-medium px-3 py-1.5 rounded-lg bg-zinc-900 dark:bg-zinc-100 text-white dark:text-zinc-950 disabled:opacity-40 cursor-pointer"
          >
            <Send className="w-3 h-3" /> Send
          </button>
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
    <div onClick={onClose} className="fixed inset-0 z-50 bg-black/50 backdrop-blur-xs flex justify-end">
      <div
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-xl bg-white dark:bg-[#13161b] h-full border-l border-zinc-200 dark:border-zinc-800 flex flex-col overflow-hidden"
      >
        <div className="px-5 py-3.5 border-b border-zinc-200 dark:border-zinc-800 flex items-center justify-between gap-3">
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <Activity className="w-4 h-4 text-blue-500 shrink-0" />
              <h3 className="text-sm font-semibold truncate">Step Rail: {run.project_id}</h3>
              <span
                className={`text-[10px] font-mono px-2 py-0.5 rounded-full ${
                  run.status === "succeeded"
                    ? "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
                    : isActive
                    ? "bg-blue-500/15 text-blue-600 dark:text-blue-400"
                    : "bg-red-500/15 text-red-600 dark:text-red-400"
                }`}
              >
                {run.status}
              </span>
            </div>
            <p className="text-[11px] font-mono text-zinc-500 truncate mt-0.5">
              {run.id} {badge ? `· ${badge}` : ""}
            </p>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            {isActive && (
              <button
                onClick={() => void onCancel(run.id)}
                className="text-xs font-medium px-2.5 py-1 rounded-lg border border-red-500/30 text-red-600 dark:text-red-400 hover:bg-red-500/10 cursor-pointer"
              >
                Cancel Run
              </button>
            )}
            <button onClick={onClose} className="p-1 text-zinc-400 hover:text-zinc-700 cursor-pointer">
              <X className="w-4 h-4" />
            </button>
          </div>
        </div>

        <div className="flex-1 overflow-y-auto p-5 space-y-3">
          {steps.length === 0 ? (
            <p className="text-xs text-zinc-500 font-mono">Waiting for first step event</p>
          ) : (
            <ol className="relative border-l border-zinc-200 dark:border-zinc-800 ml-2 space-y-3">
              {steps.map((st) => {
                const isOpen = !!expanded[st.id];
                const hasTail = Boolean(st.stdout_tail || st.stderr_tail);
                const stBadge = formatRouteBadge(st.role, st.model, st.route_reason);
                return (
                  <li key={st.id} className="ml-4">
                    <span
                      className={`absolute -left-[7px] mt-1.5 w-3 h-3 rounded-full border-2 border-white dark:border-[#13161b] ${
                        st.status === "done"
                          ? "bg-emerald-500"
                          : st.status === "failed"
                          ? "bg-red-500"
                          : "bg-blue-500 animate-pulse"
                      }`}
                    />
                    <div className="rounded-xl border border-zinc-200/80 dark:border-zinc-800 bg-stone-50/70 dark:bg-[#0d0f12] p-3 space-y-1.5">
                      <div className="flex items-center justify-between gap-2 text-xs">
                        <div className="flex items-center gap-2 min-w-0">
                          {st.status === "done" ? (
                            <CheckCircle2 className="w-3.5 h-3.5 text-emerald-500 shrink-0" />
                          ) : st.status === "failed" ? (
                            <XCircle className="w-3.5 h-3.5 text-red-500 shrink-0" />
                          ) : (
                            <RefreshCw className="w-3.5 h-3.5 text-blue-500 animate-spin shrink-0" />
                          )}
                          <span className="font-mono font-semibold text-[11px] uppercase text-zinc-500">{st.phase}</span>
                          <span className="font-medium truncate">{st.step_name}</span>
                        </div>
                        <div className="flex items-center gap-2 font-mono text-[10px] text-zinc-500 shrink-0">
                          {st.tokens_per_sec && st.tokens_per_sec > 0 ? (
                            <span className="text-emerald-600 dark:text-emerald-400">{st.tokens_per_sec.toFixed(1)} tok/s</span>
                          ) : null}
                          <span>{formatElapsed(st.elapsed_ms, st.started_at)}</span>
                        </div>
                      </div>

                      {stBadge && <div className="font-mono text-[10px] text-zinc-500">{stBadge}</div>}
                      {st.summary && <p className="text-xs text-zinc-700 dark:text-zinc-300">{st.summary}</p>}

                      {st.files_touched && st.files_touched.length > 0 && (
                        <div className="flex flex-wrap gap-1 pt-0.5">
                          {st.files_touched.map((f) => (
                            <span
                              key={f}
                              className="font-mono text-[10px] px-1.5 py-0.5 rounded bg-zinc-200/70 dark:bg-zinc-800 text-zinc-700 dark:text-zinc-300"
                            >
                              {f}
                            </span>
                          ))}
                        </div>
                      )}

                      {hasTail && (
                        <div className="pt-1">
                          <button
                            onClick={() => setExpanded((prev) => ({ ...prev, [st.id]: !prev[st.id] }))}
                            className="inline-flex items-center gap-1 text-[11px] font-mono text-blue-600 dark:text-blue-400 hover:underline cursor-pointer"
                          >
                            {isOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                            {isOpen ? "Hide output tail" : "Show output tail"}
                          </button>
                          {isOpen && (
                            <div className="mt-1.5 space-y-1.5">
                              {st.stdout_tail && (
                                <pre className="text-[10px] font-mono whitespace-pre-wrap rounded-lg bg-white dark:bg-[#13161b] border border-zinc-200 dark:border-zinc-800 p-2 max-h-48 overflow-y-auto text-zinc-700 dark:text-zinc-300">
                                  {st.stdout_tail}
                                </pre>
                              )}
                              {st.stderr_tail && (
                                <pre className="text-[10px] font-mono whitespace-pre-wrap rounded-lg bg-red-500/5 border border-red-500/25 p-2 max-h-48 overflow-y-auto text-red-600 dark:text-red-400">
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
            <div className="pt-3 border-t border-zinc-200 dark:border-zinc-800 space-y-1.5">
              <h4 className="text-[11px] font-semibold uppercase tracking-wider text-zinc-400">Operator Steers</h4>
              {steers.map((st) => (
                <div
                  key={st.id}
                  className="rounded-lg border border-amber-500/25 bg-amber-500/5 px-3 py-2 text-xs flex items-center justify-between gap-2"
                >
                  <span>{st.message}</span>
                  <span className="font-mono text-[10px] text-zinc-500 shrink-0">
                    {st.applied_at ? `applied (${st.applied_step || "next"})` : "queued"}
                  </span>
                </div>
              ))}
            </div>
          )}
        </div>

        {isActive && (
          <form onSubmit={handleSubmitSteer} className="p-4 border-t border-zinc-200 dark:border-zinc-800 flex items-center gap-2">
            <input
              value={steerText}
              onChange={(e) => setSteerText(e.target.value)}
              placeholder="Steer this active run (injected before next code/retry step)"
              className="flex-1 rounded-lg border border-zinc-200 dark:border-zinc-800 bg-stone-50 dark:bg-[#0d0f12] px-3 py-2 text-xs focus:outline-none focus:ring-1 focus:ring-blue-500"
            />
            <button
              type="submit"
              disabled={sending || !steerText.trim()}
              className="inline-flex items-center gap-1.5 text-xs font-medium px-3.5 py-2 rounded-lg bg-zinc-900 dark:bg-zinc-100 text-white dark:text-zinc-950 disabled:opacity-40 cursor-pointer"
            >
              <Send className="w-3.5 h-3.5" /> Steer
            </button>
          </form>
        )}
      </div>
    </div>
  );
}
