import { useMemo, useState } from "react";
import { ChevronRight, ExternalLink, GitBranch, Globe, RefreshCw, Tag, Upload } from "lucide-react";
import {
  formatApiError, pushSpace, rescueForgeChange, syncSpace, tagSpace, updateProjectDelivery,
  type ForgeChange, type Project,
} from "../api";
import { Dialog } from "../ui";
import { spaceStageLabel } from "../utils";

type Tone = "oculus" | "amber" | "emerald" | "crimson" | "muted";

const PILL_CLASS: Record<Tone, string> = {
  oculus: "border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)]",
  amber: "border-[var(--amber)]/40 bg-[var(--amber)]/10 text-[var(--amber)]",
  emerald: "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400",
  crimson: "border-[var(--crimson)]/40 bg-[var(--crimson)]/10 text-[var(--crimson)]",
  muted: "border-[var(--hairline)] bg-[var(--stone-2)] text-[var(--ink-secondary)]",
};

const RESCUE_STATUSES = new Set(["failed", "abandoned", "declined"]);

const fieldClass =
  "w-full min-h-11 rounded-xl border border-[var(--hairline)] bg-[var(--stone-1)] px-3.5 py-2 text-[16px] sm:text-sm text-[var(--ink-primary)] placeholder:text-[var(--ink-muted)] focus:outline-none focus:border-[var(--oculus)]";

const actionClass =
  "cr-press flex min-h-14 w-full min-w-0 flex-col items-center justify-center gap-1 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] px-2 py-2 text-xs font-medium text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.98] disabled:opacity-50";

export function changeTone(status?: string): Tone {
  switch ((status || "").trim().toLowerCase()) {
    case "landed":
      return "emerald";
    case "forging":
      return "oculus";
    case "failed":
    case "declined":
    case "conflict":
      return "crimson";
    case "ready":
    case "gate":
    case "frozen":
      return "amber";
    case "abandoned":
    default:
      return "muted";
  }
}

export function recentChangesForSpace(changes: ForgeChange[], spaceId: string, limit = 20): ForgeChange[] {
  if (!spaceId) return [];
  return changes
    .filter((change) => change.space_id === spaceId)
    .slice()
    .sort((a, b) => {
      const at = Date.parse(a.created_at || "");
      const bt = Date.parse(b.created_at || "");
      if (Number.isFinite(at) && Number.isFinite(bt) && at !== bt) return bt - at;
      return (b.number || 0) - (a.number || 0);
    })
    .slice(0, limit);
}

export function shortCommit(commit?: string): string {
  const value = (commit || "").trim();
  return value ? value.slice(0, 7) : "";
}

function diffStat(change: ForgeChange): string {
  const add = change.additions || 0;
  const del = change.deletions || 0;
  if (!add && !del) return "";
  return `+${add} -${del}`;
}

interface SpaceActionsSheetProps {
  project: Project;
  changes: ForgeChange[];
  onClose: () => void;
  onRefresh: () => Promise<void>;
  showToast: (message: string) => void;
  onOpenAgent: (id: string) => void;
}

export default function SpaceActionsSheet({ project, changes, onClose, onRefresh, showToast, onOpenAgent }: SpaceActionsSheetProps) {
  const [deliveryBusy, setDeliveryBusy] = useState(false);
  const [busy, setBusy] = useState<"" | "sync" | "push" | "tag">("");
  const [error, setError] = useState("");
  const [result, setResult] = useState("");
  const [tagOpen, setTagOpen] = useState(false);
  const [tag, setTag] = useState("");
  const [tagMessage, setTagMessage] = useState("");
  const [rescuing, setRescuing] = useState("");

  const delivery = (project.delivery || "auto").toLowerCase() === "review" ? "review" : "auto";
  const rows = useMemo(() => recentChangesForSpace(changes, project.id), [changes, project.id]);

  const switchDelivery = async (next: "auto" | "review") => {
    if (deliveryBusy || next === delivery) return;
    setDeliveryBusy(true);
    setError("");
    try {
      await updateProjectDelivery(project.id, next);
      showToast(`Delivery set to ${next}`);
      await onRefresh();
    } catch (err) {
      setError(formatApiError(err, "Could not change delivery").message);
    } finally {
      setDeliveryBusy(false);
    }
  };

  const runSync = async () => {
    setBusy("sync");
    setError("");
    setResult("");
    try {
      const res = await syncSpace(project.id);
      const sha = shortCommit(res.commit);
      const label = res.updated === false ? "Already up to date" : `Updated${sha ? ` ${sha}` : ""}`;
      setResult(label);
      showToast(`Sync: ${label}`);
      await onRefresh();
    } catch (err) {
      setError(formatApiError(err, "Could not sync this Space").message);
    } finally {
      setBusy("");
    }
  };

  const runPush = async () => {
    setBusy("push");
    setError("");
    setResult("");
    try {
      const res = await pushSpace(project.id);
      const sha = shortCommit(res.commit);
      const label = res.up_to_date || res.pushed === false ? "Already up to date" : `Pushed${sha ? ` ${sha}` : ""}`;
      setResult(label);
      showToast(`Push: ${label}`);
      await onRefresh();
    } catch (err) {
      setError(formatApiError(err, "Could not push this Space").message);
    } finally {
      setBusy("");
    }
  };

  const runTag = async () => {
    const value = tag.trim();
    if (!value) {
      setError("A tag name is required");
      return;
    }
    setBusy("tag");
    setError("");
    setResult("");
    try {
      const res = await tagSpace(project.id, value, tagMessage.trim() || undefined);
      const sha = shortCommit(res.commit);
      setResult(`Tagged ${res.tag || value}${sha ? ` at ${sha}` : ""}`);
      showToast(`Tagged ${res.tag || value}`);
      setTag("");
      setTagMessage("");
      setTagOpen(false);
      await onRefresh();
    } catch (err) {
      setError(formatApiError(err, "Could not tag this Space").message);
    } finally {
      setBusy("");
    }
  };

  const rescue = async (change: ForgeChange) => {
    if (rescuing) return;
    setRescuing(change.id);
    setError("");
    try {
      const res = await rescueForgeChange(change.id);
      showToast("Rescue started");
      await onRefresh();
      const runID = res.run?.id || "";
      if (runID) {
        onOpenAgent(runID);
        onClose();
      }
    } catch (err) {
      setError(formatApiError(err, "Could not rescue this change").message);
    } finally {
      setRescuing("");
    }
  };

  return (
    <Dialog open onClose={onClose} closeOnEscape={false} title={project.name || project.id}>
      <div className="flex-1 min-h-0 cr-scroll p-4 space-y-4">
        <section className="space-y-2" aria-label="Git and release">
          <div className="grid grid-cols-3 gap-2">
            <button type="button" className={actionClass} disabled={Boolean(busy)} onClick={() => void runSync()}>
              <RefreshCw size={17} className="text-[var(--oculus)]" aria-hidden="true" />
              <span className="truncate">{busy === "sync" ? "Syncing" : "Sync"}</span>
            </button>
            <button type="button" className={actionClass} disabled={Boolean(busy)} onClick={() => void runPush()}>
              <Upload size={17} className="text-[var(--oculus)]" aria-hidden="true" />
              <span className="truncate">{busy === "push" ? "Pushing" : "Push"}</span>
            </button>
            <button type="button" className={`${actionClass} ${tagOpen ? "border-[var(--oculus)]/50 bg-[var(--oculus-dim)]" : ""}`} aria-pressed={tagOpen} disabled={Boolean(busy)} onClick={() => setTagOpen((value) => !value)}>
              <Tag size={17} className="text-[var(--oculus)]" aria-hidden="true" />
              <span className="truncate">Tag</span>
            </button>
          </div>

          {tagOpen && (
            <form onSubmit={(e) => { e.preventDefault(); void runTag(); }} className="space-y-2 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] p-3">
              <input
                value={tag}
                onChange={(e) => { setTag(e.target.value); setError(""); }}
                placeholder="v1.0.0"
                aria-label="Release tag"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                className={fieldClass}
              />
              <input
                value={tagMessage}
                onChange={(e) => setTagMessage(e.target.value)}
                placeholder="Release notes (optional)"
                aria-label="Release message"
                className={fieldClass}
              />
              <button
                type="submit"
                disabled={busy === "tag"}
                className="cr-press inline-flex min-h-11 w-full items-center justify-center rounded-full bg-[var(--oculus)] px-4 text-sm font-semibold text-[var(--oculus-ink)] hover:opacity-90 cursor-pointer active:scale-[0.99] disabled:opacity-50"
              >
                {busy === "tag" ? "Tagging" : "Push tag"}
              </button>
            </form>
          )}
          {result && (
            <p className="rounded-xl border border-[var(--hairline)] bg-[var(--stone-0)] px-3 py-2 text-xs text-[var(--ink-secondary)] break-words [overflow-wrap:anywhere]">{result}</p>
          )}
          {error && (
            <p role="alert" className="rounded-xl border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 px-3 py-2 text-xs text-[var(--crimson)] break-words [overflow-wrap:anywhere]">{error}</p>
          )}
        </section>

        <section className="space-y-2.5 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5" aria-label="Space info">
          <div className="flex min-w-0 items-center justify-between gap-2">
            <span className="min-w-0 truncate font-mono text-xs text-[var(--ink-secondary)]" title={project.id}>{project.id}</span>
            <span className={`shrink-0 rounded-full border px-2 py-0.5 text-[11px] font-medium ${PILL_CLASS.muted}`}>{spaceStageLabel(project)}</span>
          </div>

          <div className="space-y-1">
            <span className="text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Delivery</span>
            <div className="grid grid-cols-2 gap-1.5 rounded-xl bg-[var(--stone-2)] p-1" role="group" aria-label="Delivery mode">
              {([["auto", "Auto"], ["review", "Review"]] as const).map(([value, label]) => {
                const active = delivery === value;
                return (
                  <button
                    key={value}
                    type="button"
                    aria-pressed={active}
                    disabled={deliveryBusy}
                    onClick={() => void switchDelivery(value)}
                    className={`cr-press inline-flex min-h-9 items-center justify-center rounded-lg text-xs font-semibold cursor-pointer disabled:opacity-50 ${
                      active
                        ? "bg-[var(--stone-1)] text-[var(--ink-primary)] shadow-xs"
                        : "text-[var(--ink-secondary)]"
                    }`}
                  >
                    {label}
                  </button>
                );
              })}
            </div>
          </div>

          {project.repo_url && (
            <a
              href={project.repo_url}
              target="_blank"
              rel="noreferrer"
              className="cr-press flex min-h-10 min-w-0 items-center gap-2 rounded-xl border border-[var(--hairline)] bg-[var(--stone-1)] px-3 text-xs text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer"
            >
              <GitBranch size={14} className="shrink-0" aria-hidden="true" />
              <span className="min-w-0 flex-1 truncate">{project.repo_url.replace(/^https?:\/\//, "")}</span>
              <ExternalLink size={13} className="shrink-0 opacity-70" aria-hidden="true" />
            </a>
          )}

          {project.live_url && (
            <a
              href={project.live_url}
              target="_blank"
              rel="noreferrer"
              className="cr-press flex min-h-10 min-w-0 items-center gap-2 rounded-xl border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] px-3 text-xs font-medium text-[var(--oculus)] active:scale-[0.99]"
            >
              <Globe size={14} className="shrink-0" aria-hidden="true" />
              <span className="min-w-0 flex-1 truncate">{project.live_url}</span>
              <ExternalLink size={13} className="shrink-0" aria-hidden="true" />
            </a>
          )}
        </section>

        <section className="space-y-1.5" aria-label="Recent changes">
          <h4 className="px-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Recent Changes</h4>
          {!rows.length ? (
            <p className="px-1 text-sm text-[var(--ink-secondary)]">No changes yet</p>
          ) : (
            <div className="overflow-hidden rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] divide-y divide-[var(--hairline)]">
              {rows.map((change) => {
                const tone = changeTone(change.status);
                const canRescue = RESCUE_STATUSES.has((change.status || "").toLowerCase());
                const stat = diffStat(change);
                const rowBody = (
                  <>
                    <span className="min-w-0 flex-1 space-y-0.5">
                      <span className="flex items-center gap-1.5 min-w-0">
                        <span className="shrink-0 font-mono text-[11px] font-medium tabular-nums text-[var(--ink-secondary)]">{change.display_id || `#${change.number}`}</span>
                        <span className="min-w-0 flex-1 truncate text-sm font-medium text-[var(--ink-primary)]">{change.title || "Untitled change"}</span>
                      </span>
                      {stat && <span className="block font-mono text-[11px] tabular-nums text-[var(--ink-muted)]">{stat}</span>}
                    </span>
                    <span className={`shrink-0 rounded-full border px-2 py-0.5 text-[11px] font-medium ${PILL_CLASS[tone]}`}>{change.status}</span>
                    {change.run_id && <ChevronRight size={15} className="shrink-0 text-[var(--ink-muted)]" aria-hidden="true" />}
                  </>
                );
                return (
                  <div key={change.id} className="min-w-0">
                    {change.run_id ? (
                      <button
                        type="button"
                        onClick={() => { onOpenAgent(change.run_id || ""); onClose(); }}
                        className="cr-press flex min-h-14 w-full min-w-0 items-center gap-2.5 px-3.5 py-2 text-left hover:bg-[var(--stone-2)] cursor-pointer"
                      >
                        {rowBody}
                      </button>
                    ) : (
                      <div className="flex min-h-13 w-full min-w-0 items-center gap-2.5 px-3.5 py-2">{rowBody}</div>
                    )}
                    {canRescue && (
                      <div className="px-3.5 pb-3">
                        <button
                          type="button"
                          disabled={rescuing === change.id}
                          onClick={(e) => { e.stopPropagation(); void rescue(change); }}
                          className="cr-press inline-flex min-h-10 w-full items-center justify-center rounded-full border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 px-3 text-xs font-semibold text-[var(--crimson)] cursor-pointer active:scale-[0.98] disabled:opacity-50"
                        >
                          {rescuing === change.id ? "Rescuing" : "Rescue change"}
                        </button>
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </section>
      </div>
    </Dialog>
  );
}
