import { useState, type FormEvent } from "react";
import { ExternalLink, Sparkles } from "lucide-react";
import {
  artifactDownloadUrl,
  authenticatedPreviewUrl,
  formatApiError,
  previewDisplayUrl,
  type Arena,
  type ArenaVariant,
} from "../api";
import { shortModelName } from "../ui";

export interface ArenaCardProps {
  arena: Arena;
  onPick: (agentID: string) => Promise<void>;
  onRemix: (instruction: string) => Promise<void>;
}

function variantActive(arena: Arena): boolean {
  const status = (arena.status || "").trim().toLowerCase();
  return status !== "picked" && status !== "discarded";
}

function PreviewLink({ variant, className = "" }: { variant: ArenaVariant; className?: string }) {
  const href = authenticatedPreviewUrl(variant.preview_url, variant.agent_id);
  if (!href) return null;
  const display = previewDisplayUrl(href) || (variant.agent_id ? `/preview/${variant.agent_id}/` : "Preview");
  return (
    <a
      href={href}
      target="_blank"
      rel="noreferrer"
      className={`cr-press inline-flex min-h-[40px] items-center gap-1.5 border border-[var(--oculus)]/35 px-2.5 text-[11px] font-mono text-[var(--oculus)] hover:bg-[var(--oculus-dim)] min-w-0 ${className}`}
      title={display}
    >
      <ExternalLink className="w-3.5 h-3.5 shrink-0" />
      <span className="truncate">{display}</span>
    </a>
  );
}

function VariantBody({ variant }: { variant: ArenaVariant }) {
  const name = (variant.name || variant.agent_id || "variant").trim();
  const model = shortModelName(variant.model);
  const label = (variant.label || "").trim();
  const status = (variant.status || "ready").trim();
  const shot = variant.screenshot_artifact_id ? artifactDownloadUrl(variant.screenshot_artifact_id, true) : "";
  return (
    <article className="border border-[var(--hairline)] bg-[var(--stone-1)] flex flex-col min-w-0" data-arena-variant={variant.agent_id || name}>
      <div className="flex items-center gap-2 px-2.5 py-2 border-b border-[var(--hairline)] min-w-0">
        {label && (
          <span className="shrink-0 inline-flex items-center justify-center min-w-5 h-5 px-1 border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] font-mono text-[10px] font-semibold text-[var(--oculus)]">
            {label}
          </span>
        )}
        <span className="flex-1 min-w-0 truncate text-xs font-medium">{name}</span>
        {model && <span className="shrink-0 max-w-[42%] truncate font-mono text-[10px] text-[var(--ink-secondary)]" title={variant.model || ""}>{model}</span>}
      </div>
      {shot && (
        <a href={authenticatedPreviewUrl(variant.preview_url, variant.agent_id)} target="_blank" rel="noreferrer" className="block border-b border-[var(--hairline)] bg-[var(--stone-0)]" title={`Open preview for ${name}`}>
          <img src={shot} alt={`Preview screenshot for ${name}`} loading="lazy" className="w-full h-36 object-cover object-top" />
        </a>
      )}
      <div className="flex-1 px-2.5 py-2 space-y-1.5 min-w-0">
        {variant.summary && <p className="text-xs leading-snug text-[var(--ink-secondary)] line-clamp-2">{variant.summary}</p>}
        <div className="flex items-center gap-2 min-w-0">
          <span className={`shrink-0 font-mono text-[10px] ${status === "failed" ? "text-[var(--crimson)]" : "text-emerald-600 dark:text-emerald-400"}`}>{status}</span>
          <PreviewLink variant={variant} className="flex-1 min-w-0" />
        </div>
      </div>
    </article>
  );
}

export function ArenaCard({ arena, onPick, onRemix }: ArenaCardProps) {
  const [busy, setBusy] = useState("");
  const [remix, setRemix] = useState("");
  const [error, setError] = useState("");
  if (!arena || !variantActive(arena)) return null;
  const variants = arena.variants || [];
  const remixes = arena.remixes || [];
  if (variants.length === 0 && remixes.length === 0) return null;

  async function pick(variant: ArenaVariant) {
    if (busy) return;
    setBusy(`pick:${variant.agent_id}`);
    setError("");
    try {
      await onPick(variant.agent_id);
    } catch (err) {
      setError(formatApiError(err, "Could not pick the variant").message);
    } finally {
      setBusy("");
    }
  }

  async function submitRemix(event: FormEvent) {
    event.preventDefault();
    const value = remix.trim();
    if (!value || busy) return;
    setBusy("remix");
    setError("");
    try {
      await onRemix(value);
      setRemix("");
    } catch (err) {
      setError(formatApiError(err, "Could not remix the variants").message);
    } finally {
      setBusy("");
    }
  }

  return (
    <section className="border border-[var(--hairline)] bg-[var(--stone-1)]/95 min-w-0" data-arena-card aria-label="Creative Arena">
      <div className="flex items-center justify-between gap-2 px-3 py-2 border-b border-[var(--hairline)] min-w-0">
        <div className="flex items-center gap-2 min-w-0">
          <span className="shrink-0 inline-flex items-center gap-1 font-mono text-[10px] font-semibold uppercase tracking-wider text-[var(--oculus)]">
            <Sparkles className="w-3.5 h-3.5" />
            <span>Arena</span>
          </span>
          <span className="truncate text-xs text-[var(--ink-secondary)]">{arena.prompt || "Compare variants"}</span>
        </div>
        <span className="shrink-0 font-mono text-[10px] text-[var(--ink-secondary)]">{variants.length} variants</span>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2 p-2 min-w-0">
        {variants.map((variant) => (
          <div key={variant.agent_id || variant.name || variant.label} className="flex flex-col gap-1.5 min-w-0">
            <VariantBody variant={variant} />
            <button
              type="button"
              onClick={() => void pick(variant)}
              disabled={Boolean(busy)}
              className="cr-press w-full min-h-[40px] inline-flex items-center justify-center gap-1.5 border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] px-3 text-xs font-medium text-[var(--oculus)] hover:bg-[var(--oculus)]/20 disabled:opacity-40 cursor-pointer"
              title={`Pick ${variant.name || variant.agent_id}`}
            >
              {busy === `pick:${variant.agent_id}` ? "Picking" : "Pick"}
            </button>
          </div>
        ))}
      </div>

      {remixes.length > 0 && (
        <div className="border-t border-[var(--hairline)] px-2 py-2 space-y-1.5 min-w-0" data-arena-remix>
          <div className="px-0.5 font-mono text-[10px] uppercase tracking-wider text-[var(--amber)]">Remix</div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 min-w-0">
            {remixes.map((variant) => (
              <VariantBody key={variant.agent_id || variant.name || "remix"} variant={variant} />
            ))}
          </div>
        </div>
      )}

      <form onSubmit={(event) => void submitRemix(event)} className="border-t border-[var(--hairline)] p-2 flex items-center gap-1.5 min-w-0">
        <input
          value={remix}
          onChange={(event) => setRemix(event.target.value)}
          placeholder="take B's motion with A's speed"
          aria-label="Remix Arena variants"
          className="flex-1 min-w-0 min-h-[40px] bg-[var(--stone-0)] border border-[var(--hairline-strong)] px-2.5 text-[16px] sm:text-xs focus:outline-none focus:border-[var(--oculus)]"
        />
        <button
          type="submit"
          disabled={Boolean(busy) || !remix.trim()}
          className="cr-press shrink-0 min-h-[40px] px-3 inline-flex items-center justify-center border border-[var(--hairline-strong)] bg-[var(--stone-2)] text-xs font-medium text-[var(--ink-primary)] hover:border-[var(--oculus)]/45 disabled:opacity-40 cursor-pointer"
        >
          {busy === "remix" ? "Remixing" : "Remix"}
        </button>
      </form>
      {error && <p className="px-3 pb-2 text-[11px] font-mono text-[var(--crimson)]">{error}</p>}
    </section>
  );
}

export default ArenaCard;
