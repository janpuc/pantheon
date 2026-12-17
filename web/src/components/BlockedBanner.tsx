import { useState, type FormEvent } from "react";
import { AlertCircle, ArrowUp } from "lucide-react";
import type { BlockedItemV2 } from "../api";
import { formatApiError } from "../api";
import { OculusBeam } from "../ui";

interface BlockedBannerProps {
  items: BlockedItemV2[];
  onAnswer: (id: string, answer: string) => Promise<void>;
}

export function BlockedBanner({ items, onAnswer }: BlockedBannerProps) {
  const [answer, setAnswer] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const item = items[0];
  if (!item) return null;
  const extra = items.length - 1;
  const resume = (item.resume || item.body || "Waiting for your answer").replace(/\s+/g, " ").trim();

  async function submit(event: FormEvent) {
    event.preventDefault();
    const value = answer.trim();
    if (!value || busy || !item) return;
    setBusy(true);
    setError("");
    try {
      await onAnswer(item.id, value);
      setAnswer("");
    } catch (err) {
      setError(formatApiError(err, "Could not answer the blocked item").message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="relative shrink-0 border-b border-[var(--amber)]/35 bg-[var(--amber)]/8 px-3 sm:px-4 py-2 space-y-1.5 min-w-0" data-blocked-banner aria-label="Blocked items">
      <OculusBeam variant="hairline" tone="amber" thickness={1} className="absolute inset-x-0 top-0" />
      <div className="flex items-center gap-2 min-w-0 text-xs">
        <span className="shrink-0 inline-flex items-center gap-1 font-mono text-[10px] font-semibold uppercase tracking-wider text-[var(--amber)]">
          <AlertCircle className="w-3.5 h-3.5" />
          <span>Blocked</span>
        </span>
        <span className="font-medium truncate" data-blocked-item={item.id}>{item.title || "Needs your answer"}</span>
        {extra > 0 && <span className="shrink-0 font-mono text-[10px] text-[var(--ink-secondary)]">+{extra} more</span>}
      </div>
      <div className="flex flex-col sm:flex-row sm:items-center gap-2 min-w-0">
        <p className="flex-1 min-w-0 text-xs text-[var(--ink-secondary)] truncate" title={resume}>{resume}</p>
        <form onSubmit={(event) => void submit(event)} className="flex items-center gap-1.5 min-w-0 sm:w-72">
          <input
            value={answer}
            onChange={(event) => setAnswer(event.target.value)}
            placeholder="Answer to resume"
            aria-label={`Answer ${item.title || "blocked item"}`}
            className="flex-1 min-w-0 min-h-[40px] bg-[var(--stone-1)] border border-[var(--hairline-strong)] px-2.5 text-[16px] sm:text-xs focus:outline-none focus:border-[var(--amber)]"
          />
          <button
            type="submit"
            disabled={busy || !answer.trim()}
            className="cr-press shrink-0 min-w-[40px] min-h-[40px] inline-flex items-center justify-center border border-[var(--amber)]/45 bg-[var(--amber)]/15 text-[var(--amber)] disabled:opacity-40 cursor-pointer"
            title="Send answer"
            aria-label="Send answer"
          >
            <ArrowUp className="w-4 h-4" />
          </button>
        </form>
      </div>
      {error && <p className="text-[11px] font-mono text-[var(--crimson)]">{error}</p>}
    </section>
  );
}
