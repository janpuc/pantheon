import type { PlanQuota, QuotaWindow, StatusResponse } from "../api";
import { Dialog, shortModelName } from "../ui";

const pctColor = (pct?: number) => {
  if (pct === undefined) return { bar: "bg-[var(--ink-muted)]", text: "text-[var(--ink-secondary)]" };
  if (pct >= 40) return { bar: "bg-emerald-500", text: "text-emerald-600 dark:text-emerald-400" };
  if (pct >= 15) return { bar: "bg-amber-500", text: "text-amber-600 dark:text-amber-400" };
  return { bar: "bg-[var(--crimson)]", text: "text-[var(--crimson)]" };
};

const shortTime = (iso?: string): string => {
  if (!iso) return "";
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return iso;
  const diff = ms - Date.now();
  if (diff <= 0) return "now";
  const mins = Math.floor(diff / 60000);
  if (mins < 60) return `in ${mins}m`;
  const hours = Math.floor(mins / 60);
  if (hours < 24) return `in ${hours}h ${mins % 60}m`;
  return new Date(ms).toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
};

const localClock = (iso?: string): string => {
  if (!iso) return "";
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return iso;
  return new Date(ms).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
};

const windowPct = (q: PlanQuota): number | undefined =>
  q.effective_remaining_pct ?? (q.windows?.length ? Math.min(...(q.windows as QuotaWindow[]).map((w) => w.remaining_pct)) : undefined);

function ProgressBar({ pct }: { pct?: number }) {
  const width = pct === undefined ? 0 : Math.max(0, Math.min(100, pct));
  return <div className="h-1.5 w-full overflow-hidden rounded-full bg-[var(--stone-2)]">
    <div className={`h-full rounded-full ${pctColor(pct).bar}`} style={{ width: `${width}%` }} />
  </div>;
}

function WindowRow({ w }: { w: QuotaWindow }) {
  const color = pctColor(w.remaining_pct);
  return <div className="flex min-w-0 items-center justify-between gap-2 text-xs">
    <span className="min-w-0 truncate text-[var(--ink-secondary)]">{w.label}{w.model_scope ? <span className="ml-1.5 font-mono text-[11px] text-[var(--ink-muted)]">{shortModelName(w.model_scope)}</span> : null}</span>
    <span className="shrink-0 tabular-nums text-[var(--ink-secondary)]">
      <span className={`font-semibold ${color.text}`}>{Math.round(w.remaining_pct)}%</span>
      {w.reset_at ? <span className="ml-2 text-[var(--ink-muted)]">{shortTime(w.reset_at)}</span> : null}
    </span>
  </div>;
}

export default function QuotasDrawer({ onClose, status, refreshing, onRefresh, onSelectModel }: {
  onClose: () => void; status: StatusResponse | null; refreshing: boolean; onRefresh: () => void; onSelectModel?: (model: string) => void;
}) {
  const quotas = (status?.quotas || []).filter((q) => q.status !== "unconfigured");
  const activeModels = (status?.tanks || []).filter((t) => t.enabled);
  return <Dialog open onClose={onClose} closeOnEscape={false} title="Quotas" loading={refreshing} headerRight={
    <button type="button" onClick={onRefresh} disabled={refreshing} className="min-h-10 px-2 text-sm cursor-pointer disabled:opacity-50">Refresh</button>
  }>
    <div className="flex-1 min-h-0 cr-scroll p-4 sm:p-5 space-y-4">
      <section className="space-y-2">
        <h4 className="text-xs font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Pools</h4>
        {!quotas.length && <p className="text-sm text-[var(--ink-secondary)]">No quota data yet</p>}
        {quotas.map((q) => {
          const pct = windowPct(q);
          const color = pctColor(pct);
          const reset = q.limited_until ? shortTime(q.limited_until) : "";
          return <div key={q.pool} className="min-w-0 space-y-2 rounded-xl border border-[var(--hairline)] bg-[var(--stone-0)] p-3">
            <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
              <div className="flex min-w-0 items-center gap-2">
                <span className="min-w-0 truncate text-sm font-medium text-[var(--ink-primary)]">{q.label || q.pool}</span>
                {q.plan && <span className="shrink-0 rounded border border-[var(--hairline)] bg-[var(--stone-2)] px-1.5 py-0.5 text-[11px] text-[var(--ink-secondary)]">{q.plan}</span>}
                {q.stale && <span className="shrink-0 rounded border border-amber-500/40 bg-amber-500/10 px-1.5 py-0.5 text-[11px] text-amber-600 dark:text-amber-400">Stale</span>}
              </div>
              <span className={`shrink-0 text-sm font-semibold tabular-nums ${color.text}`}>{pct === undefined ? "Unknown" : `${Math.round(pct)}%`}</span>
            </div>
            <ProgressBar pct={pct} />
            {q.limited_until && <p className="text-xs text-[var(--amber)]">Limited, resets {reset}{q.limited_until ? ` (${localClock(q.limited_until)})` : ""}</p>}
            {q.error && <p className="min-w-0 break-words text-xs text-[var(--crimson)] [overflow-wrap:anywhere]">{q.error}</p>}
            {q.windows?.length ? <div className="space-y-1 border-t border-[var(--hairline)] pt-2">{q.windows.map((w, i) => <WindowRow key={`${w.label}-${i}`} w={w} />)}</div> : null}
          </div>;
        })}
      </section>

      <section className="space-y-2">
        <h4 className="text-xs font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Active Models</h4>
        {!activeModels.length && <p className="text-sm text-[var(--ink-secondary)]">No active models</p>}
        {activeModels.map((t) => {
          const color = pctColor(t.remaining_pct);
          const active = t.logical_model === status?.foreground_model;
          const row = <div className="flex min-w-0 items-center justify-between gap-2">
            <div className="flex min-w-0 items-center gap-1.5">
              {active && <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--oculus)]" aria-label="Active" />}
              <span className="min-w-0 truncate text-sm text-[var(--ink-primary)]">{shortModelName(t.logical_model)}</span>
              {t.cost_tier && <span className="shrink-0 rounded border border-[var(--hairline)] bg-[var(--stone-2)] px-1.5 py-0.5 text-[11px] text-[var(--ink-secondary)]">{t.cost_tier}</span>}
              {t.stale && <span className="shrink-0 rounded border border-amber-500/40 bg-amber-500/10 px-1.5 py-0.5 text-[11px] text-amber-600 dark:text-amber-400">Stale</span>}
            </div>
            <span className={`shrink-0 text-sm tabular-nums ${color.text}`}>{Math.round(t.remaining_pct)}%</span>
          </div>;
          return onSelectModel
            ? <button key={t.id || t.logical_model} type="button" onClick={() => onSelectModel(t.logical_model)} className="cr-press block min-h-11 w-full min-w-0 rounded-lg border border-[var(--hairline)] bg-[var(--stone-0)] px-3 py-2 text-left cursor-pointer active:scale-[0.99]">{row}</button>
            : <div key={t.id || t.logical_model} className="min-h-11 min-w-0 rounded-lg border border-[var(--hairline)] bg-[var(--stone-0)] px-3 py-2">{row}</div>;
        })}
      </section>
    </div>
  </Dialog>;
}
