import { useState } from "react";
import { Activity, Copy, KeyRound, RefreshCw } from "lucide-react";
import { RunItem, StatusResponse } from "../api";
import { Button, ChevronPulse, OculusBeamText, shortModelName, SlideDrawer } from "../ui";
import { formatRelativeTime, formatResetCountdown, formatRouteBadge, sanitizeHumanText } from "../utils";

interface QuotasDrawerProps {
  open: boolean;
  onClose: () => void;
  status: StatusResponse | null;
  refreshingQuotas: boolean;
  onRefreshQuotas: () => void;
  onOpenStepRail: (run: RunItem) => void;
  onOpenArtifact: (id: string) => void;
}

export default function QuotasDrawer({
  open,
  onClose,
  status,
  refreshingQuotas,
  onRefreshQuotas,
  onOpenStepRail,
  onOpenArtifact,
}: QuotasDrawerProps) {
  const [copiedCmd, setCopiedCmd] = useState("");
  const copyCommand = async (cmd: string) => {
    try {
      await navigator.clipboard.writeText(cmd);
      setCopiedCmd(cmd);
      window.setTimeout(() => setCopiedCmd(""), 1800);
    } catch { /* ignore */ }
  };

  const activeQuotas = (status?.quotas || []).filter((q) => q.status !== "unconfigured");
  const ledger = status?.usage || [];
  const metered = ledger.reduce((acc, u) => acc + (u.cost_usd || 0), 0);
  const saved = ledger.reduce((acc, u) => acc + (u.saved_usd || 0), 0);

  return (
    <SlideDrawer
      open={open}
      onClose={onClose}
      closeOnEscape={false}
      loading={refreshingQuotas}
      loadingTone="oculus"
      title="Quotas & Workers"
      headerActions={
        <Button variant="secondary" size="sm" onClick={onRefreshQuotas} disabled={refreshingQuotas}>
          {refreshingQuotas ? (
            <><ChevronPulse tone="oculus" /><OculusBeamText tone="oculus">Probing quotas</OculusBeamText></>
          ) : (
            <><RefreshCw className="w-3.5 h-3.5" /> Refresh</>
          )}
        </Button>
      }
    >
      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5">
          <Activity className="w-3.5 h-3.5" /> Quotas
        </h4>
        {activeQuotas.length === 0 ? (
          <p className="text-xs text-[var(--ink-secondary)]">No quota data yet.</p>
        ) : (
          <div className="divide-y divide-[var(--hairline)] rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)]">
            {activeQuotas.map((q) => {
              const showPill = q.status === "parse_error" || q.stale || q.status === "stale";
              const pillCls = q.status === "parse_error" ? "bg-red-500/15 text-[var(--crimson)]" : "bg-amber-500/15 text-[var(--amber)]";
              const pillText = q.status === "parse_error" ? (q.stale ? "parse_error (stale)" : "parse_error") : "stale";
              return (
                <div key={q.pool} className="p-3.5 text-xs space-y-2.5">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span className="font-semibold truncate">{q.label || q.pool}</span>
                      {q.plan && <span className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] bg-[var(--stone-2)] border border-[var(--hairline)] text-[var(--ink-secondary)]">{q.plan}</span>}
                    </div>
                    {showPill && <span title={q.error || ""} className={`font-mono text-[10px] px-2 py-0.5 rounded-[2px] shrink-0 ${pillCls}`}>{pillText}</span>}
                  </div>
                  {q.limited_until && <div className="text-[11px] font-mono text-[var(--crimson)]">Rate limited ({formatResetCountdown(q.limited_until)})</div>}
                  {(q.windows || []).length > 0 ? (
                    <div className="space-y-2">
                      {(q.windows || []).map((w, idx) => {
                        const barColor = w.remaining_pct <= 15 ? "bg-[var(--crimson)]" : w.remaining_pct <= 30 ? "bg-[var(--amber)]" : "bg-[var(--oculus)]/80";
                        return (
                          <div key={`${q.pool}-${w.label}-${w.model_scope || idx}`} className="space-y-1">
                            <div className="flex items-center justify-between gap-2 text-[11px] font-mono">
                              <span className="flex items-center gap-1.5 min-w-0">
                                <span className="text-[var(--ink-primary)]">{w.label}</span>
                                {w.model_scope && <span className="text-[10px] px-1.5 py-0.5 rounded-[2px] bg-[var(--stone-2)] border border-[var(--hairline)] text-[var(--ink-secondary)] truncate">{w.model_scope}</span>}
                              </span>
                              <span className="text-[var(--ink-muted)] shrink-0">
                                {Math.round(w.remaining_pct)}% left{w.reset_at ? `  ${formatResetCountdown(w.reset_at)}` : ""}
                              </span>
                            </div>
                            <div className="h-1 rounded-none bg-[var(--stone-2)] overflow-hidden">
                              <div className={`h-full rounded-none transition-all ${barColor}`} style={{ width: `${Math.max(0, Math.min(100, w.remaining_pct))}%` }} />
                            </div>
                          </div>
                        );
                      })}
                    </div>
                  ) : (
                    <div className="text-[11px] font-mono text-[var(--ink-muted)]">{q.status === "ok" ? "Live 429 tracked (no provider quota API)" : q.error || "No quota windows reported"}</div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </section>

      {ledger.length > 0 && (
        <section className="space-y-2.5">
          <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">Spend and savings</h4>
          <div className="rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-3.5 space-y-3 text-xs">
            <div className="grid grid-cols-2 gap-2.5">
              {[["Included Saved", saved, "$0.00 actual spend"], ["Usage Cost", metered, "direct API spend"]].map(([label, amount, sub]) => (
                <div key={String(label)} className="rounded-none border border-[var(--hairline)] bg-[var(--stone-1)] p-2.5">
                  <div className="text-[11px] text-[var(--ink-secondary)]">{label}</div>
                  <div className="font-mono font-semibold text-[var(--ink-primary)] mt-0.5">${Number(amount).toFixed(4)}</div>
                  <div className="text-[10px] text-[var(--ink-muted)]">{sub}</div>
                </div>
              ))}
            </div>
            <div className="divide-y divide-[var(--hairline)] max-h-36 overflow-y-auto">
              {ledger.slice(0, 6).map((u) => (
                <div key={u.logical_model} className="py-1.5 flex items-center justify-between text-[11px] font-mono">
                  <span className="truncate pr-2 text-[var(--ink-primary)]/85" title={u.logical_model}>{u.display_name || shortModelName(u.logical_model)}</span>
                  <span className="shrink-0 text-[var(--ink-muted)]">
                    {u.cost_usd > 0 ? `$${u.cost_usd.toFixed(4)}` : u.saved_usd > 0 ? `$0 (saved $${u.saved_usd.toFixed(4)})` : `${u.requests} req`}
                  </span>
                </div>
              ))}
            </div>
          </div>
        </section>
      )}

      {status?.subscription_runner?.enabled && (
        <section className="space-y-2.5">
          <div className="flex items-center justify-between">
            <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5"><KeyRound className="w-3.5 h-3.5" /> Subscription CLIs</h4>
            {!status.subscription_runner.reachable && <span className="text-[10px] font-mono px-2 py-0.5 rounded-[2px] bg-amber-500/15 text-[var(--amber)]">offline</span>}
          </div>
          <div className="divide-y divide-[var(--hairline)] rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)]">
            {(status.subscription_runner.clis || []).map((cli) => {
              const execCmd = `kubectl -n ${status.namespace || "pantheon"} exec -it deploy/pantheon-sub-runner -- ${cli.login_command}`;
              return (
                <div key={cli.name} className="p-3 text-xs space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span className="font-mono font-semibold text-[var(--ink-primary)]">{cli.name}</span>
                      {cli.version && <span className="font-mono text-[10px] text-[var(--ink-muted)] truncate">{cli.version}</span>}
                    </div>
                    <span className={`font-mono text-[10px] px-2 py-0.5 rounded-[2px] shrink-0 ${cli.authenticated ? "text-[var(--ink-muted)]" : cli.installed ? "bg-amber-500/15 text-[var(--amber)]" : "bg-[var(--stone-2)] text-[var(--ink-muted)]"}`}>
                      {cli.authenticated ? "logged in" : cli.installed ? "login needed" : "not installed"}
                    </span>
                  </div>
                  {!cli.authenticated && (
                    <button type="button" onClick={() => void copyCommand(execCmd)} className="w-full flex items-center justify-between gap-2 rounded-[2px] bg-[var(--stone-1)] border border-[var(--hairline-strong)] px-2.5 py-1.5 font-mono text-[10px] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:border-[var(--oculus)]/60 transition-colors cursor-pointer">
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
          <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">Recent runs</h4>
          <div className="divide-y divide-[var(--hairline)] rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)]">
            {(status?.recent_runs || []).map((run) => (
              <div key={run.id} className="p-3.5 space-y-1.5 text-xs">
                <div className="flex items-center justify-between">
                  <span className="font-mono font-semibold">{run.project_id}</span>
                  <span className={`font-mono px-2 py-0.5 rounded-[2px] text-[10px] ${run.status === "succeeded" ? "text-[var(--ink-muted)]" : run.status === "running" ? "bg-[var(--oculus-dim)] text-[var(--oculus)]" : "bg-red-500/15 text-[var(--crimson)]"}`}>{run.status}</span>
                </div>
                <div className="font-mono text-[11px] text-[var(--ink-secondary)] flex flex-wrap items-center gap-2.5">
                  <span>{formatRouteBadge(run.role || "code", run.model, run.route_reason)}</span>
                  <span>{formatRelativeTime(run.started_at)}</span>
                  <span>{run.steps} {run.steps === 1 ? "step" : "steps"}</span>
                </div>
                {run.verdict?.summary && <p className="text-[var(--ink-primary)]/85">{sanitizeHumanText(run.verdict.summary)}</p>}
                <div className="flex items-center gap-3 pt-0.5">
                  <button type="button" onClick={() => onOpenStepRail(run)} className="text-[11px] font-mono text-[var(--oculus)] hover:underline cursor-pointer">Open Step Rail</button>
                  {run.verdict?.artifact_id && (
                    <button type="button" onClick={() => onOpenArtifact(run.verdict!.artifact_id!)} className="text-[11px] font-mono text-[var(--oculus)] hover:underline cursor-pointer">Inspect bundle</button>
                  )}
                </div>
              </div>
            ))}
          </div>
        </section>
      )}
    </SlideDrawer>
  );
}
