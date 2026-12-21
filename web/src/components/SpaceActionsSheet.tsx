import { useMemo, useState } from "react";
import { ChevronRight, ExternalLink, GitBranch, Globe, Plus, RefreshCw, Tag, Trash2, Upload, UserCheck } from "lucide-react";
import {
  addProjectRepo, formatApiError, pushSpace, removeProjectRepo, rescueForgeChange, syncSpace, tagSpace, updateProjectDelivery, updateProjectGitIdentity,
  type ForgeChange, type Project, type ProjectRepo,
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

function effectiveSpaceRepos(project: Project): ProjectRepo[] {
  const listed = (project.manifest?.repos || []).filter((r) => r.url?.trim());
  if (listed.length > 0) return listed;
  if (project.repo_url?.trim()) {
    const raw = project.repo_url.trim().replace(/\/+$/, "").replace(/\.git$/, "");
    const fallbackName = raw.split(/[/:]/).pop() || project.id;
    return [{ name: fallbackName, url: project.repo_url.trim(), default_branch: project.default_branch || "main", role: "primary" }];
  }
  return [];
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
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [result, setResult] = useState("");
  const [tagOpen, setTagOpen] = useState(false);
  const [tagRepo, setTagRepo] = useState("");
  const [tag, setTag] = useState("");
  const [tagMessage, setTagMessage] = useState("");
  const [rescuing, setRescuing] = useState("");

  // Multi-repo attachment form state.
  const [addRepoOpen, setAddRepoOpen] = useState(false);
  const [newRepoURL, setNewRepoURL] = useState("");
  const [newRepoName, setNewRepoName] = useState("");
  const [newRepoBranch, setNewRepoBranch] = useState("");

  // Per-Space Git identity override state.
  const existingIdentity = project.manifest?.git_identity;
  const initialMode = (existingIdentity?.mode || (existingIdentity?.author_name || existingIdentity?.author_email ? "custom" : "default")).toLowerCase();
  const [identityMode, setIdentityMode] = useState<"default" | "app" | "custom">(
    initialMode === "app" || initialMode === "custom" ? initialMode : "default"
  );
  const [customAuthorName, setCustomAuthorName] = useState(existingIdentity?.author_name || "");
  const [customAuthorEmail, setCustomAuthorEmail] = useState(existingIdentity?.author_email || "");
  const [identityBusy, setIdentityBusy] = useState(false);

  const delivery = (project.delivery || "auto").toLowerCase() === "review" ? "review" : "auto";
  const repos = useMemo(() => effectiveSpaceRepos(project), [project]);
  const isMulti = repos.length > 1;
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

  const saveGitIdentity = async (mode: "default" | "app" | "custom", name = customAuthorName, email = customAuthorEmail) => {
    setIdentityBusy(true);
    setError("");
    try {
      if (mode === "custom" && (!name.trim() || !email.trim())) {
        setError("Custom Git identity needs both name and email");
        setIdentityBusy(false);
        return;
      }
      await updateProjectGitIdentity(project.id, mode === "custom"
        ? { mode: "custom", author_name: name.trim(), author_email: email.trim() }
        : { mode });
      setIdentityMode(mode);
      showToast(mode === "default" ? "Git identity: Default" : mode === "app" ? "Git identity: Pantheon Forge" : `Git identity: ${name.trim()}`);
      await onRefresh();
    } catch (err) {
      setError(formatApiError(err, "Could not update Git identity").message);
    } finally {
      setIdentityBusy(false);
    }
  };

  const runSync = async (repo?: string) => {
    setBusy(repo ? `sync:${repo}` : "sync");
    setError("");
    setResult("");
    try {
      const res = await syncSpace(project.id, repo);
      if (res.repos && res.repos.length > 1) {
        const updatedCount = res.repos.filter((r) => r.updated).length;
        const failedCount = res.repos.filter((r) => r.error).length;
        const label = failedCount > 0
          ? `Synced ${res.repos.length - failedCount}/${res.repos.length} repos (${failedCount} failed)`
          : updatedCount > 0
            ? `Updated ${updatedCount} of ${res.repos.length} repos`
            : `All ${res.repos.length} repos up to date`;
        setResult(label);
        showToast(label);
      } else {
        const sha = shortCommit(res.commit || res.repos?.[0]?.commit);
        const label = res.updated === false ? "Already up to date" : `Updated${sha ? ` ${sha}` : ""}`;
        setResult(repo ? `${repo}: ${label}` : label);
        showToast(`Sync: ${label}`);
      }
      await onRefresh();
    } catch (err) {
      setError(formatApiError(err, "Could not sync this Space").message);
    } finally {
      setBusy("");
    }
  };

  const runPush = async (repo?: string) => {
    setBusy(repo ? `push:${repo}` : "push");
    setError("");
    setResult("");
    try {
      const res = await pushSpace(project.id, repo);
      if (res.repos && res.repos.length > 1) {
        const pushedCount = res.repos.filter((r) => r.pushed).length;
        const failedCount = res.repos.filter((r) => r.error).length;
        const label = failedCount > 0
          ? `Pushed ${pushedCount}/${res.repos.length} repos (${failedCount} failed)`
          : `Pushed ${pushedCount} ${pushedCount === 1 ? "repo" : "repos"}`;
        setResult(label);
        showToast(label);
      } else {
        const sha = shortCommit(res.commit || res.repos?.[0]?.commit);
        const label = res.up_to_date || res.pushed === false ? "Already up to date" : `Pushed${sha ? ` ${sha}` : ""}`;
        setResult(repo ? `${repo}: ${label}` : label);
        showToast(`Push: ${label}`);
      }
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
    const targetRepo = isMulti ? (tagRepo || repos[0]?.name || "") : tagRepo;
    setBusy("tag");
    setError("");
    setResult("");
    try {
      const res = await tagSpace(project.id, value, tagMessage.trim() || undefined, targetRepo || undefined);
      const sha = shortCommit(res.commit);
      const targetLabel = res.repo ? `${res.repo} ` : "";
      setResult(`Tagged ${targetLabel}${res.tag || value}${sha ? ` at ${sha}` : ""}`);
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

  const handleAttachRepo = async () => {
    const url = newRepoURL.trim();
    if (!url) {
      setError("Repository URL is required");
      return;
    }
    setBusy("add-repo");
    setError("");
    setResult("");
    try {
      const res = await addProjectRepo(project.id, {
        url,
        ...(newRepoName.trim() ? { name: newRepoName.trim() } : {}),
        ...(newRepoBranch.trim() ? { default_branch: newRepoBranch.trim() } : {}),
      });
      setNewRepoURL("");
      setNewRepoName("");
      setNewRepoBranch("");
      setAddRepoOpen(false);
      setResult(`Attached /workspace/${res.repo}`);
      showToast(`Attached ${res.repo}`);
      await onRefresh();
    } catch (err) {
      setError(formatApiError(err, "Could not attach repository").message);
    } finally {
      setBusy("");
    }
  };

  const handleRemoveRepo = async (name: string) => {
    setBusy(`rm:${name}`);
    setError("");
    setResult("");
    try {
      await removeProjectRepo(project.id, name);
      setResult(`Detached ${name}`);
      showToast(`Detached ${name}`);
      await onRefresh();
    } catch (err) {
      setError(formatApiError(err, "Could not detach repository").message);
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
            <button type="button" className={actionClass} disabled={Boolean(busy) || repos.length === 0} onClick={() => void runSync()}>
              <RefreshCw size={17} className="text-[var(--oculus)]" aria-hidden="true" />
              <span className="truncate">{busy === "sync" ? "Syncing" : isMulti ? "Sync all" : "Sync"}</span>
            </button>
            <button type="button" className={actionClass} disabled={Boolean(busy) || repos.length === 0} onClick={() => void runPush()}>
              <Upload size={17} className="text-[var(--oculus)]" aria-hidden="true" />
              <span className="truncate">{busy === "push" ? "Pushing" : isMulti ? "Push all" : "Push"}</span>
            </button>
            <button
              type="button"
              className={`${actionClass} ${tagOpen ? "border-[var(--oculus)]/50 bg-[var(--oculus-dim)]" : ""}`}
              aria-pressed={tagOpen}
              disabled={Boolean(busy) || repos.length === 0}
              onClick={() => { if (!tagRepo && repos.length > 0) setTagRepo(repos[0].name); setTagOpen((value) => !value); }}
            >
              <Tag size={17} className="text-[var(--oculus)]" aria-hidden="true" />
              <span className="truncate">Tag</span>
            </button>
          </div>

          {tagOpen && (
            <form onSubmit={(e) => { e.preventDefault(); void runTag(); }} className="space-y-2 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] p-3">
              {isMulti && (
                <select
                  value={tagRepo || repos[0]?.name || ""}
                  onChange={(e) => setTagRepo(e.target.value)}
                  aria-label="Target repository"
                  className={fieldClass}
                >
                  {repos.map((r) => (
                    <option key={r.name} value={r.name}>{r.name}</option>
                  ))}
                </select>
              )}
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

        <section className="space-y-2" aria-label="Repositories">
          <div className="flex items-center justify-between px-1">
            <h4 className="text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">
              Repositories ({repos.length})
            </h4>
            <button
              type="button"
              onClick={() => setAddRepoOpen((v) => !v)}
              className="cr-press inline-flex min-h-8 items-center gap-1 rounded-full border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2.5 text-xs font-medium text-[var(--oculus)] hover:bg-[var(--stone-2)] cursor-pointer"
            >
              <Plus size={13} aria-hidden="true" />
              <span>Add repo</span>
            </button>
          </div>

          {addRepoOpen && (
            <form onSubmit={(e) => { e.preventDefault(); void handleAttachRepo(); }} className="space-y-2 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] p-3">
              <input
                value={newRepoURL}
                onChange={(e) => { setNewRepoURL(e.target.value); setError(""); }}
                placeholder="https://github.com/org/repo.git"
                aria-label="Repository URL"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                className={fieldClass}
              />
              <div className="grid grid-cols-2 gap-2">
                <input
                  value={newRepoName}
                  onChange={(e) => setNewRepoName(e.target.value)}
                  placeholder="Directory alias (optional)"
                  aria-label="Repository alias"
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  className={fieldClass}
                />
                <input
                  value={newRepoBranch}
                  onChange={(e) => setNewRepoBranch(e.target.value)}
                  placeholder="Branch (main)"
                  aria-label="Default branch"
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  className={fieldClass}
                />
              </div>
              <button
                type="submit"
                disabled={busy === "add-repo"}
                className="cr-press inline-flex min-h-10 w-full items-center justify-center rounded-full bg-[var(--oculus)] px-4 text-xs font-semibold text-[var(--oculus-ink)] cursor-pointer disabled:opacity-50"
              >
                {busy === "add-repo" ? "Attaching" : "Attach repository"}
              </button>
            </form>
          )}

          {repos.length === 0 ? (
            <div className="rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] px-3.5 py-3 text-xs text-[var(--ink-secondary)]">
              Internal Space repository only (notes, plans, scripts). Attach a Git repo whenever you need one.
            </div>
          ) : (
            <div className="overflow-hidden rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] divide-y divide-[var(--hairline)]">
              {repos.map((r) => (
                <div key={r.name} className="px-3.5 py-2.5 space-y-2 min-w-0">
                  <div className="flex items-center gap-2 min-w-0">
                    <GitBranch size={14} className="shrink-0 text-[var(--oculus)]" aria-hidden="true" />
                    <span className="font-mono text-xs font-semibold text-[var(--ink-primary)] shrink-0">{r.name}</span>
                    <a
                      href={r.url}
                      target="_blank"
                      rel="noreferrer"
                      className="min-w-0 flex-1 truncate text-[11px] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)]"
                    >
                      {r.url.replace(/^https?:\/\//, "")}
                    </a>
                    <a href={r.url} target="_blank" rel="noreferrer" aria-label={`Open ${r.name}`} className="shrink-0 text-[var(--ink-muted)] hover:text-[var(--ink-primary)]">
                      <ExternalLink size={12} aria-hidden="true" />
                    </a>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <button
                      type="button"
                      disabled={Boolean(busy)}
                      onClick={() => void runSync(r.name)}
                      className="cr-press inline-flex min-h-8 items-center gap-1 rounded-full border border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 text-[11px] font-medium text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer disabled:opacity-50"
                    >
                      <RefreshCw size={11} aria-hidden="true" />
                      <span>{busy === `sync:${r.name}` ? "Syncing" : "Sync"}</span>
                    </button>
                    <button
                      type="button"
                      disabled={Boolean(busy)}
                      onClick={() => void runPush(r.name)}
                      className="cr-press inline-flex min-h-8 items-center gap-1 rounded-full border border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 text-[11px] font-medium text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer disabled:opacity-50"
                    >
                      <Upload size={11} aria-hidden="true" />
                      <span>{busy === `push:${r.name}` ? "Pushing" : "Push"}</span>
                    </button>
                    <button
                      type="button"
                      disabled={Boolean(busy)}
                      onClick={() => { setTagRepo(r.name); setTagOpen(true); }}
                      className="cr-press inline-flex min-h-8 items-center gap-1 rounded-full border border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 text-[11px] font-medium text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer disabled:opacity-50"
                    >
                      <Tag size={11} aria-hidden="true" />
                      <span>Tag</span>
                    </button>
                    <button
                      type="button"
                      disabled={Boolean(busy)}
                      onClick={() => void handleRemoveRepo(r.name)}
                      aria-label={`Detach ${r.name}`}
                      className="ml-auto cr-press inline-flex min-h-8 items-center gap-1 rounded-full border border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 text-[11px] font-medium text-[var(--ink-muted)] hover:border-[var(--crimson)]/40 hover:text-[var(--crimson)] cursor-pointer disabled:opacity-50"
                    >
                      <Trash2 size={11} aria-hidden="true" />
                      <span>Detach</span>
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </section>

        <section className="space-y-3 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5" aria-label="Space info">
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

          <div className="space-y-1.5">
            <span className="inline-flex items-center gap-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">
              <UserCheck size={12} aria-hidden="true" />
              <span>Git Identity</span>
            </span>
            <div className="grid grid-cols-3 gap-1 rounded-xl bg-[var(--stone-2)] p-1" role="group" aria-label="Git commit identity">
              {([["default", "Personal"], ["app", "Forge"], ["custom", "Custom"]] as const).map(([value, label]) => {
                const active = identityMode === value;
                return (
                  <button
                    key={value}
                    type="button"
                    aria-pressed={active}
                    disabled={identityBusy}
                    onClick={() => {
                      if (value === "custom") setIdentityMode("custom");
                      else void saveGitIdentity(value);
                    }}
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
            {identityMode === "custom" && (
              <form
                onSubmit={(e) => { e.preventDefault(); void saveGitIdentity("custom"); }}
                className="space-y-2 pt-1"
              >
                <div className="grid grid-cols-2 gap-2">
                  <input
                    value={customAuthorName}
                    onChange={(e) => setCustomAuthorName(e.target.value)}
                    placeholder="Author name"
                    aria-label="Git author name"
                    className={fieldClass}
                  />
                  <input
                    value={customAuthorEmail}
                    onChange={(e) => setCustomAuthorEmail(e.target.value)}
                    placeholder="author@domain.com"
                    aria-label="Git author email"
                    autoCapitalize="none"
                    autoCorrect="off"
                    spellCheck={false}
                    className={fieldClass}
                  />
                </div>
                <button
                  type="submit"
                  disabled={identityBusy}
                  className="cr-press inline-flex min-h-9 w-full items-center justify-center rounded-full bg-[var(--oculus)] px-3 text-xs font-semibold text-[var(--oculus-ink)] cursor-pointer disabled:opacity-50"
                >
                  {identityBusy ? "Saving" : "Save Git identity"}
                </button>
              </form>
            )}
          </div>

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
