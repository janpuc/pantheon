import { useEffect, useState, type FormEvent } from "react";
import { Send, Zap } from "lucide-react";
import { RunItem, RunStep } from "./api";
import { Button, ChevronPulse, OculusBeam, OculusBeamText } from "./ui";
import { formatElapsed, formatRouteBadge } from "./utils";

interface NowRunningBarProps {
  runs: RunItem[];
  activeSteps: Record<string, RunStep>;
  onInspect: (run: RunItem) => void;
  onSteer: (runId: string, message: string, immediate?: boolean) => Promise<void>;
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
  const isWaitingGate = primary.status === "waiting" || Boolean(step?.phase && /wait|gate|approv|human/i.test(step.phase));
  const beamTone = isWaitingGate ? "amber" : "oculus";
  const badge = formatRouteBadge(step?.role || primary.role, step?.model || primary.model, step?.route_reason || primary.route_reason);

  async function dispatchSteer(immediate: boolean) {
    if (!steerMsg.trim() || busy) return;
    setBusy(true);
    try {
      await onSteer(primary.id, steerMsg.trim(), immediate);
      setSteerMsg("");
      setSteerOpen(false);
    } finally {
      setBusy(false);
    }
  }

  async function submitSteer(e: FormEvent) {
    e.preventDefault();
    await dispatchSteer(false);
  }

  return (
    <div className={`relative overflow-hidden shrink-0 border-b border-[var(--hairline)] px-4 py-1.5 ${isWaitingGate ? "bg-amber-500/10" : "bg-[var(--oculus-dim)]"}`}>
      <OculusBeam variant="hairline" tone={beamTone} thickness={2} className="absolute inset-x-0 top-0" />
      <div className="flex items-center justify-between gap-3 text-xs">
        <div className="flex items-center gap-2 min-w-0">
          <ChevronPulse tone={beamTone} />
          <OculusBeamText tone={beamTone} className="font-semibold shrink-0">
            {isWaitingGate ? "Waiting for approval" : "Now Running"}
          </OculusBeamText>
          <span className="font-mono truncate text-[var(--ink-primary)]">{primary.project_id}</span>
          {step?.phase && (
            <span className="font-mono text-[10px] px-1.5 py-0.5 border border-[var(--oculus)]/35 bg-[var(--oculus-dim)] text-[var(--oculus)] shrink-0">
              {step.phase}
            </span>
          )}
          {badge && <span className="hidden md:inline font-mono text-[11px] text-[var(--ink-secondary)] truncate">{badge}</span>}
          <span className="font-mono text-[11px] text-[var(--ink-secondary)] tabular-nums shrink-0">
            {formatElapsed(step?.elapsed_ms, step?.started_at || primary.started_at)}
          </span>
          {active.length > 1 && <span className="font-mono text-[10px] text-[var(--ink-secondary)] shrink-0">+{active.length - 1} more</span>}
        </div>
        <div className="flex items-center gap-1.5 shrink-0">
          <Button variant="secondary" size="sm" onClick={() => onInspect(primary)} className="h-7 px-2.5">Inspect</Button>
          <Button variant="secondary" size="sm" onClick={() => setSteerOpen((s) => !s)} className="h-7 px-2.5">Steer</Button>
          <Button variant="danger" size="sm" onClick={() => void onCancel(primary.id)} className="h-7 px-2.5">Cancel</Button>
        </div>
      </div>
      {steerOpen && (
        <form onSubmit={submitSteer} className="mt-2 flex flex-wrap items-center gap-2">
          <input
            value={steerMsg}
            onChange={(e) => setSteerMsg(e.target.value)}
            placeholder="Steer active run or interrupt current step"
            className="flex-1 min-w-[180px] text-xs border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2.5 py-1.5 focus:outline-none focus:border-[var(--oculus)]"
          />
          <Button type="submit" variant="secondary" size="sm" disabled={busy || !steerMsg.trim()}>
            <Send className="w-3 h-3" /> Queue steer
          </Button>
          <Button type="button" variant="primary" size="sm" disabled={busy || !steerMsg.trim()} onClick={() => void dispatchSteer(true)}>
            <Zap className="w-3 h-3" /> Steer now
          </Button>
        </form>
      )}
    </div>
  );
}
