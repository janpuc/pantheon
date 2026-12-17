import { Check, ExternalLink, RotateCcw, Sparkles, X } from "lucide-react";
import { authenticatedPreviewUrl, previewDisplayUrl, type MorningReveal } from "../api";

interface MorningRevealCardProps {
  reveal: MorningReveal;
  onDismiss: () => void;
}

function formatTokens(value?: number): string {
  return (value || 0).toLocaleString("en-US");
}

export function MorningRevealCard({ reveal, onDismiss }: MorningRevealCardProps) {
  const shipped = reveal.shipped || [];
  const previews = reveal.previews || [];
  const rolledBack = reveal.rolled_back || [];
  const parked = reveal.parked_notes || [];
  const quota = reveal.quota_spent || { input_tokens: 0, output_tokens: 0, tokens: 0, cost_usd: 0 };
  const pools = Object.entries(quota.pool_used_pct || {});
  return (
    <section
      data-morning-reveal
      aria-label="Morning Reveal"
      className="border border-[var(--hairline)] border-l-2 border-l-[var(--oculus)] bg-[var(--stone-1)]/90 px-3 sm:px-4 py-3 space-y-2.5 min-w-0"
    >
      <div className="flex items-start justify-between gap-2 min-w-0">
        <div className="flex items-center gap-2 min-w-0">
          <span className="shrink-0 font-mono text-[10px] font-semibold uppercase tracking-wider text-[var(--oculus)]">Morning Reveal</span>
          {reveal.goal ? <span className="truncate text-xs font-medium" title={reveal.goal}>{reveal.goal}</span> : null}
        </div>
        <button
          type="button"
          onClick={onDismiss}
          aria-label="Dismiss Morning Reveal"
          title="Dismiss Morning Reveal"
          className="cr-press shrink-0 min-w-[40px] min-h-[40px] -my-2 -mr-2 inline-flex items-center justify-center text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] font-mono text-[var(--ink-secondary)]">
        {shipped.length > 0 ? <span>{shipped.length} shipped</span> : null}
        {previews.length > 0 ? <span>{previews.length} previews</span> : null}
        {rolledBack.length > 0 ? <span>{rolledBack.length} rolled back</span> : null}
        {parked.length > 0 ? <span>{parked.length} parked notes</span> : null}
        <span>{formatTokens(quota.tokens)} tokens</span>
        {quota.cost_usd > 0 ? <span>${quota.cost_usd.toFixed(2)}</span> : null}
        {pools.map(([pool, pct]) => <span key={pool}>{pool} {Math.round(pct)}%</span>)}
      </div>

      {shipped.length > 0 ? (
        <div className="space-y-1" data-reveal-shipped>
          {shipped.map((item, index) => (
            <div key={`${item}-${index}`} className="flex items-start gap-2 text-xs min-w-0">
              <Check className="w-3.5 h-3.5 shrink-0 mt-0.5 text-emerald-600 dark:text-emerald-400" />
              <span className="min-w-0 break-words">{item}</span>
            </div>
          ))}
        </div>
      ) : null}

      {previews.length > 0 ? (
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5" data-reveal-previews>
          {previews.map((url, index) => {
            const href = authenticatedPreviewUrl(url, url);
            const display = previewDisplayUrl(href) || url;
            return (
              <a
                key={`${url}-${index}`}
                href={href}
                target="_blank"
                rel="noreferrer"
                className="cr-press flex items-center justify-between gap-2 border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2.5 py-2 text-xs text-[var(--oculus)] hover:bg-[var(--oculus-dim)] min-w-0"
                title={display}
              >
                <span className="font-mono truncate">{display}</span>
                <ExternalLink className="w-3.5 h-3.5 shrink-0" />
              </a>
            );
          })}
        </div>
      ) : null}

      {rolledBack.length > 0 ? (
        <div className="space-y-1" data-reveal-rolled-back>
          {rolledBack.map((item, index) => (
            <div key={`${item}-${index}`} className="flex items-start gap-2 text-xs min-w-0 text-[var(--amber)]">
              <RotateCcw className="w-3.5 h-3.5 shrink-0 mt-0.5" />
              <span className="min-w-0 break-words">Rolled back  {item}</span>
            </div>
          ))}
        </div>
      ) : null}

      {parked.length > 0 ? (
        <div className="space-y-1" data-reveal-parked>
          {parked.map((note, index) => (
            <p key={`${note}-${index}`} className="text-[11px] text-[var(--ink-secondary)] break-words">Parked  {note}</p>
          ))}
        </div>
      ) : null}

      {reveal.myth_discovery ? (
        <div className="flex items-start gap-2 text-xs text-[var(--ink-secondary)]" data-reveal-myth>
          <Sparkles className="w-3.5 h-3.5 shrink-0 mt-0.5 text-[var(--oculus)]" />
          <span className="min-w-0 break-words">{reveal.myth_discovery}</span>
        </div>
      ) : null}
    </section>
  );
}
