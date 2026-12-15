import React, { useEffect, useState } from "react";
import { Activity, CheckCircle2, ChevronDown, ChevronRight, Send, XCircle } from "lucide-react";
import { RunItem, RunSteer, RunStep } from "./api";
import { Button, OculusBeam, OculusBeamText, SlideDrawer } from "./ui";

export function formatRouteBadge(role?: string, model?: string, reason?: string): string {
  const shortModel = model ? model.split("/").pop() || model : "";
  const parts: string[] = [];
  if (role) parts.push(role);
  if (shortModel) parts.push(shortModel);
  const head = parts.join(" / ");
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
  const [, setTick] = useState(0);

  const active = runs.filter((r) => r.status === "running" || r.status === "queued");

  useEffect(() => {
    if (active.length === 0) return;
    const id = window.setInterval(() => setTick((t) => t + 1), 1000);
    return () => window.clearInterval(id);
  }, [active.length]);

  if (active.length === 0) return null;

  const primary = active[0];
  const step = activeSteps[primary.id];
  const isWaitingGate =
    primary.status === "waiting" ||
    Boolean(step?.phase && /wait|gate|approv|human/i.test(step.phase));
  const beamTone = isWaitingGate ? "amber" : "oculus";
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
    <div
      className={`relative overflow-hidden shrink-0 border-b border-[var(--hairline)] px-4 py-1.5 ${
        isWaitingGate ? "bg-amber-500/10" : "bg-[var(--oculus-dim)]"
      }`}
    >
      <OculusBeam
        variant="hairline"
        tone={beamTone}
        thickness={2}
        className="absolute inset-x-0 top-0"
      />
      <div className="flex items-center justify-between gap-3 text-xs">
        <div className="flex items-center gap-2 min-w-0">
          <OculusBeam variant="micro" tone={beamTone} />
          <OculusBeamText tone={beamTone} className="font-semibold shrink-0">
            {isWaitingGate ? "Waiting for approval" : "Now Running"}
          </OculusBeamText>
          <span className="font-mono truncate text-[var(--ink-primary)]">{primary.project_id}</span>
          {step?.phase && (
            <span className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] border border-[var(--oculus)]/35 bg-[var(--oculus-dim)] text-[var(--oculus)] shrink-0">
              {step.phase}
            </span>
          )}
          {badge && <span className="hidden md:inline font-mono text-[11px] text-[var(--ink-secondary)] truncate">{badge}</span>}
          <span className="font-mono text-[11px] text-[var(--ink-secondary)] tabular-nums shrink-0">
            {formatElapsed(step?.elapsed_ms, step?.started_at || primary.started_at)}
          </span>
          {active.length > 1 && (
            <span className="font-mono text-[10px] text-[var(--ink-secondary)] shrink-0">+{active.length - 1} more</span>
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
            placeholder="Steer active run before its next iteration"
            className="flex-1 rounded-[2px] text-xs border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2.5 py-1.5 focus:outline-none focus:border-[var(--oculus)]"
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
  loadError?: { message: string; detail?: string } | null;
  onRetryLoad?: () => void;
  onClose: () => void;
  onSteer: (runId: string, message: string) => Promise<void>;
  onCancel: (runId: string) => Promise<void>;
  zIndexClass?: string;
  closeOnEscape?: boolean;
}

export function StepRailModal({
  run,
  steps,
  steers,
  loadError,
  onRetryLoad,
  onClose,
  onSteer,
  onCancel,
  zIndexClass,
  closeOnEscape = true,
}: StepRailModalProps) {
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
      zIndexClass={zIndexClass}
      closeOnEscape={closeOnEscape}
      loading={isActive}
      loadingTone="oculus"
      title={
        <>
          <Activity className="w-4 h-4 text-[var(--oculus)] shrink-0" />
          <span className="truncate">Step Rail: {run.project_id}</span>
          <span
            className={`text-[10px] font-mono px-2 py-0.5 rounded-[2px] border shrink-0 ${
              run.status === "succeeded"
                ? "border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-secondary)]"
                : isActive
                ? "border-[var(--oculus)]/35 bg-[var(--oculus-dim)] text-[var(--oculus)]"
                : "border-[var(--crimson)]/35 bg-[var(--crimson)]/10 text-[var(--crimson)]"
            }`}
          >
            {run.status}
          </span>
        </>
      }
      subtitle={badge || undefined}
      headerActions={
        <>
          {run.status === "succeeded" && (
            <a
              href={`/preview/${encodeURIComponent(run.id)}/`}
              target="_blank"
              rel="noreferrer"
              className="h-8 inline-flex items-center px-2.5 rounded-[2px] text-xs font-medium border border-[var(--hairline-strong)] bg-[var(--stone-2)] text-[var(--ink-primary)] hover:bg-[var(--stone-3)] transition-colors"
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
              className="flex-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-3 py-2 text-xs focus:outline-none focus:border-[var(--oculus)]"
            />
            <Button type="submit" variant="primary" disabled={sending || !steerText.trim()}>
              <Send className="w-3.5 h-3.5" /> Steer
            </Button>
          </form>
        ) : undefined
      }
    >
      {loadError && (
        <div className="mb-3 border-l-2 border-[var(--crimson)] bg-[var(--stone-0)] px-3 py-2 text-xs font-mono text-[var(--crimson)] space-y-1.5">
          <div className="flex items-center justify-between gap-2">
            <span>{loadError.message}</span>
            {onRetryLoad && (
              <button
                type="button"
                onClick={onRetryLoad}
                className="shrink-0 underline underline-offset-2 text-[11px] hover:opacity-80 cursor-pointer"
              >
                Retry
              </button>
            )}
          </div>
          {loadError.detail && (
            <details className="text-[11px] text-[var(--ink-secondary)]">
              <summary className="cursor-pointer select-none hover:text-[var(--ink-primary)]">
                Technical details
              </summary>
              <pre className="mt-1.5 max-h-36 overflow-auto bg-[var(--stone-1)] border border-[var(--hairline)] p-2 whitespace-pre-wrap break-all">
                {loadError.detail}
              </pre>
            </details>
          )}
        </div>
      )}
      {steps.length === 0 ? (
        isActive ? (
          <OculusBeam variant="shaft" tone="oculus" label="Waiting for first step" />
        ) : (
          <p className="text-xs text-[var(--ink-secondary)] font-mono">No steps recorded</p>
        )
      ) : (
        <ol className="relative border-l border-[var(--hairline)] ml-2 space-y-3">
          {steps.map((st) => {
            const isOpen = !!expanded[st.id];
            const hasTail = Boolean(st.stdout_tail || st.stderr_tail);
            const stBadge = formatRouteBadge(st.role, st.model, st.route_reason);
            const isStepRunning = st.status !== "done" && st.status !== "failed";
            return (
              <li key={st.id} className="relative ml-4">
                {isStepRunning && (
                  <OculusBeam
                    variant="vertical"
                    tone="oculus"
                    thickness={2}
                    className="absolute -left-[17px] top-0 bottom-0"
                  />
                )}
                <span
                  className={`absolute -left-[21px] mt-2.5 w-2 h-2 border border-[var(--stone-1)] ${
                    st.status === "done"
                      ? "bg-[var(--oculus)]"
                      : st.status === "failed"
                      ? "bg-[var(--crimson)]"
                      : "bg-[var(--oculus)]"
                  }`}
                />
                <div className="relative overflow-hidden border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5 space-y-1.5">
                  {isStepRunning && (
                    <OculusBeam
                      variant="hairline"
                      tone="oculus"
                      thickness={1}
                      className="absolute inset-x-0 top-0"
                    />
                  )}
                  <div className="flex items-center justify-between gap-2 text-xs">
                    <div className="flex items-center gap-2 min-w-0">
                      {st.status === "done" ? (
                        <CheckCircle2 className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
                      ) : st.status === "failed" ? (
                        <XCircle className="w-3.5 h-3.5 text-[var(--crimson)] shrink-0" />
                      ) : (
                        <OculusBeam variant="micro" tone="oculus" />
                      )}
                      {isStepRunning ? (
                        <OculusBeamText tone="oculus" className="font-mono font-semibold text-[11px]">
                          {st.phase}
                        </OculusBeamText>
                      ) : (
                        <span className="font-mono font-semibold text-[11px] text-[var(--ink-secondary)]">{st.phase}</span>
                      )}
                      <span className="font-medium truncate">{st.step_name}</span>
                    </div>
                    <div className="flex items-center gap-2 font-mono text-[10px] text-[var(--ink-secondary)] shrink-0">
                      {st.tokens_per_sec && st.tokens_per_sec > 0 ? (
                        <span className="text-[var(--oculus)]">{st.tokens_per_sec.toFixed(1)} tok/s</span>
                      ) : null}
                      <span>{formatElapsed(st.elapsed_ms, st.started_at)}</span>
                    </div>
                  </div>

                  {stBadge && <div className="font-mono text-[10px] text-[var(--ink-secondary)]">{stBadge}</div>}
                  {st.summary && <p className="text-xs text-[var(--ink-primary)]/90">{st.summary}</p>}

                  {st.files_touched && st.files_touched.length > 0 && (
                    <div className="flex flex-wrap gap-1 pt-0.5">
                      {st.files_touched.map((f) => (
                        <span
                          key={f}
                          className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-2)] text-[var(--ink-primary)]"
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
                        className="inline-flex items-center gap-1 text-[11px] font-mono text-[var(--oculus)] hover:underline cursor-pointer"
                      >
                        {isOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                        {isOpen ? "Hide output tail" : "Show output tail"}
                      </button>
                      {isOpen && (
                        <div className="mt-1.5 space-y-1.5">
                          {st.stdout_tail && (
                            <pre className="text-[10px] font-mono whitespace-pre-wrap bg-[var(--stone-1)] border border-[var(--hairline)] p-2.5 max-h-48 overflow-y-auto text-[var(--ink-primary)]">
                              {st.stdout_tail}
                            </pre>
                          )}
                          {st.stderr_tail && (
                            <pre className="text-[10px] font-mono whitespace-pre-wrap bg-[var(--crimson)]/5 border border-[var(--crimson)]/30 p-2.5 max-h-48 overflow-y-auto text-[var(--crimson)]">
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
        <div className="pt-4 border-t border-[var(--hairline)] space-y-2">
          <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">Steering notes</h4>
          {steers.map((st) => (
            <div
              key={st.id}
              className="border border-[var(--amber)]/30 bg-[var(--amber)]/8 px-3 py-2 text-xs flex items-center justify-between gap-2"
            >
              <span>{st.message}</span>
              <span className="font-mono text-[10px] text-[var(--ink-secondary)] shrink-0">
                {st.applied_at ? `applied (${st.applied_step || "next"})` : "queued"}
              </span>
            </div>
          ))}
        </div>
      )}
    </SlideDrawer>
  );
}
