import type { StatusResponse } from "../api";
import { Dialog } from "../ui";

export default function QuotasDrawer({ onClose, status, refreshing, onRefresh }: {
  onClose: () => void; status: StatusResponse | null; refreshing: boolean; onRefresh: () => void;
}) {
  const quotas = (status?.quotas || []).filter((q) => q.status !== "unconfigured");
  return <Dialog open onClose={onClose} closeOnEscape={false} title="Quotas" loading={refreshing} headerRight={
    <button type="button" onClick={onRefresh} disabled={refreshing} className="min-h-10 px-2 text-sm cursor-pointer disabled:opacity-50">Refresh</button>
  }>
    <div className="p-5 overflow-y-auto space-y-3">
      {!quotas.length && <p className="text-sm text-[var(--ink-secondary)]">No quota data yet</p>}
      {quotas.map((q) => {
        const pct = q.effective_remaining_pct ?? (q.windows?.length ? Math.min(...q.windows.map((w) => w.remaining_pct)) : undefined);
        return <div key={q.pool} className="flex items-center justify-between gap-2 border-b border-[var(--hairline)] pb-2 text-sm">
          <span>{q.label || q.pool}</span><span className="shrink-0 text-[var(--ink-secondary)]">{pct === undefined ? "Unknown" : `${Math.round(pct)}% left`}</span>
        </div>;
      })}
    </div>
  </Dialog>;
}
