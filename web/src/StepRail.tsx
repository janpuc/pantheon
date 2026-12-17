import { useState, type FormEvent } from "react";
import { Activity, CheckCircle2, ChevronDown, ChevronRight, Send, XCircle, Zap } from "lucide-react";
import { RunItem, RunSteer, RunStep } from "./api";
import { Button, ChevronPulse, NoticeBanner, OculusBeam, OculusBeamText, SlideDrawer } from "./ui";
import { computeOutputTokensPerSec, formatElapsed, formatRouteBadge } from "./utils";

interface StepRailModalProps {
  run: RunItem;
  steps: RunStep[];
  steers: RunSteer[];
  loadError?: { message: string; detail?: string } | null;
  onRetryLoad?: () => void;
  onClose: () => void;
  onSteer: (runId: string, message: string, immediate?: boolean) => Promise<void>;
  onCancel: (runId: string) => Promise<void>;
  zIndexClass?: string;
  closeOnEscape?: boolean;
}

export default function StepRailModal({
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

  async function submitSteer(immediate: boolean) {
    if (!steerText.trim() || sending) return;
    setSending(true);
    try {
      await onSteer(run.id, steerText.trim(), immediate);
      setSteerText("");
    } finally {
      setSending(false);
    }
  }

  async function handleSubmitSteer(e: FormEvent) {
    e.preventDefault();
    await submitSteer(false);
  }

  return (
    <SlideDrawer
      open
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
            className={`text-[10px] font-mono px-2 py-0.5 border shrink-0 ${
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
              className="h-8 inline-flex items-center px-2.5 text-xs font-medium border border-[var(--hairline-strong)] bg-[var(--stone-2)] text-[var(--ink-primary)] hover:bg-[var(--stone-3)] transition-colors"
            >
              Preview
            </a>
          )}
          {isActive && <Button variant="danger" size="sm" onClick={() => void onCancel(run.id)}>Cancel Run</Button>}
        </>
      }
      footer={
        isActive ? (
          <form onSubmit={handleSubmitSteer} className="flex flex-wrap items-center gap-2">
            <input
              value={steerText}
              onChange={(e) => setSteerText(e.target.value)}
              placeholder="Steer active run or interrupt current step"
              className="flex-1 min-w-[180px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-3 py-2 text-xs focus:outline-none focus:border-[var(--oculus)]"
            />
            <Button type="submit" variant="secondary" disabled={sending || !steerText.trim()}>
              <Send className="w-3.5 h-3.5" /> Queue steer
            </Button>
            <Button type="button" variant="primary" disabled={sending || !steerText.trim()} onClick={() => void submitSteer(true)}>
              <Zap className="w-3.5 h-3.5" /> Steer now
            </Button>
          </form>
        ) : undefined
      }
    >
      {loadError && <NoticeBanner tone="error" message={loadError.message} detail={loadError.detail} onRetry={onRetryLoad} className="mb-3" />}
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
            const detail = st.phase === "tool" ? st.detail : undefined;
            const hasTail = Boolean(detail || st.stdout_tail || st.stderr_tail);
            const stBadge = formatRouteBadge(st.role, st.model, st.route_reason);
            const isStepRunning = st.status === "running";
            const safeTokPerSec = computeOutputTokensPerSec({
              outputTokens: st.output_tokens,
              durationMs: st.elapsed_ms,
              reportedTokPerSec: st.tokens_per_sec,
            });
            return (
              <li key={st.id} className="relative ml-4">
                {isStepRunning && <OculusBeam variant="vertical" tone="oculus" thickness={2} className="absolute -left-[17px] top-0 bottom-0" />}
                <span className={`absolute -left-[21px] mt-2.5 w-2 h-2 border border-[var(--stone-1)] ${st.status === "failed" ? "bg-[var(--crimson)]" : "bg-[var(--oculus)]"}`} />
                <div className="relative overflow-hidden border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5 space-y-1.5">
                  {isStepRunning && <OculusBeam variant="hairline" tone="oculus" thickness={1} className="absolute inset-x-0 top-0" />}
                  <div className="flex items-center justify-between gap-2 text-xs">
                    <div className="flex items-center gap-2 min-w-0">
                      {st.status === "done" ? <CheckCircle2 className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" /> : isStepRunning ? <ChevronPulse tone="oculus" /> : <XCircle className={`w-3.5 h-3.5 shrink-0 ${st.status === "failed" ? "text-[var(--crimson)]" : "text-[var(--ink-muted)]"}`} />}
                      {st.status === "cancelled" && <span className="sr-only">Cancelled</span>}
                      {isStepRunning ? <OculusBeamText tone="oculus" className="font-mono font-semibold text-[11px]">{st.phase}</OculusBeamText> : <span className="font-mono font-semibold text-[11px] text-[var(--ink-secondary)]">{st.phase}</span>}
                      <span className="font-medium truncate">{st.step_name}</span>
                    </div>
                    <div className="flex items-center gap-2 font-mono text-[10px] text-[var(--ink-secondary)] shrink-0 tabular-nums">
                      {st.output_tokens && st.output_tokens > 0 ? <span>{st.output_tokens} tok</span> : null}
                      {safeTokPerSec ? <span className="text-[var(--oculus)]">{safeTokPerSec.toFixed(1)} tok/s</span> : null}
                      <span>{formatElapsed(st.elapsed_ms, st.started_at)}</span>
                    </div>
                  </div>
                  {stBadge && <div className="font-mono text-[10px] text-[var(--ink-secondary)]">{stBadge}</div>}
                  {st.thinking && st.thinking.trim() && (
                    <pre className="text-[11px] font-mono whitespace-pre-wrap break-words text-[var(--ink-muted)] bg-[var(--stone-1)]/70 border-l-2 border-[var(--hairline-strong)] px-2.5 py-1.5 max-h-28 overflow-y-auto">
                      {st.thinking.trim()}
                    </pre>
                  )}
                  {st.summary && <p className="text-xs text-[var(--ink-primary)]/90">{st.summary}</p>}
                  {st.files_touched && st.files_touched.length > 0 && (
                    <div className="flex flex-wrap gap-1 pt-0.5">
                      {st.files_touched.map((f) => (
                        <span key={f} className="font-mono text-[10px] px-1.5 py-0.5 border border-[var(--hairline)] bg-[var(--stone-2)] text-[var(--ink-primary)]">{f}</span>
                      ))}
                    </div>
                  )}
                  {hasTail && (
                    <div className="pt-1">
                      <button type="button" onClick={() => setExpanded((prev) => ({ ...prev, [st.id]: !prev[st.id] }))} className="inline-flex items-center gap-1 text-[11px] font-mono text-[var(--oculus)] hover:underline cursor-pointer">
                        {isOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                        {isOpen ? "Hide" : "Show"} {detail ? "tool details" : "output tail"}
                      </button>
                      {isOpen && (
                        <div className="mt-1.5 space-y-1.5">
                          {(detail || st.stdout_tail) && <pre className="text-[10px] font-mono whitespace-pre-wrap break-words bg-[var(--stone-1)] border border-[var(--hairline)] p-2.5 max-h-48 overflow-y-auto text-[var(--ink-primary)]">{detail || st.stdout_tail}</pre>}
                          {st.stderr_tail && <pre className="text-[10px] font-mono whitespace-pre-wrap bg-[var(--crimson)]/5 border border-[var(--crimson)]/30 p-2.5 max-h-48 overflow-y-auto text-[var(--crimson)]">{st.stderr_tail}</pre>}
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
            <div key={st.id} className="border border-[var(--amber)]/30 bg-[var(--amber)]/8 px-3 py-2 text-xs flex items-center justify-between gap-2">
              <span>{st.message}</span>
              <span className="font-mono text-[10px] text-[var(--ink-secondary)] shrink-0">
                {st.applied_at ? `Applied steer (${st.applied_step || "next"})` : "Queued steer"}
              </span>
            </div>
          ))}
        </div>
      )}
    </SlideDrawer>
  );
}
