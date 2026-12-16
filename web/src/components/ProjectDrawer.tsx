import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Activity, GitBranch, Layers, Play, Plus, Trash2 } from "lucide-react";
import { apiFetch, ProjectDetail, RunItem } from "../api";
import { Button, SlideDrawer } from "../ui";
import { canonicalSpaceStage, formatRelativeTime, formatRouteBadge, runWithToast, sanitizeHumanText, spaceStageLabel } from "../utils";

const INPUT_CLS = "rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2.5 py-1.5 text-base sm:text-xs font-mono focus:outline-none focus:border-[var(--oculus)]";

function DisclosureSection({ title, badge, toggleLabel, onToggle, children }: { title: string; badge?: string; toggleLabel: ReactNode; onToggle: () => void; children: ReactNode }) {
  return (
    <section className="space-y-2.5 border-t border-[var(--hairline)] pt-4">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">{title}</h4>
          {badge && <span className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] bg-[var(--stone-2)] text-[var(--ink-secondary)]">{badge}</span>}
        </div>
        <Button variant="ghost" size="sm" onClick={onToggle} className="h-7 px-2 text-[11px]">{toggleLabel}</Button>
      </div>
      {children}
    </section>
  );
}

interface ProjectDrawerProps {
  project: ProjectDetail | null;
  onClose: () => void;
  onOpenInStream: (id: string) => void;
  onReloadProject: (id: string) => Promise<void>;
  onRefresh: () => Promise<void>;
  onDeletedProject: (id: string) => void;
  onOpenArtifact: (artifactId: string) => void;
  onOpenStepRail: (run: RunItem) => void;
  showToast: (msg: string) => void;
}

export default function ProjectDrawer({
  project, onClose, onOpenInStream, onReloadProject, onRefresh, onDeletedProject, onOpenArtifact, onOpenStepRail, showToast,
}: ProjectDrawerProps) {
  const [wakeInput, setWakeInput] = useState("");
  const [repoDraft, setRepoDraft] = useState({ alias: "", url: "", branch: "main" });
  const [splitDraft, setSplitDraft] = useState({ id: "", name: "" });
  const [openSec, setOpenSec] = useState({ repo: false, wake: false, manage: false });
  const [confirmDeleteId, setConfirmDeleteId] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!project) return;
    setWakeInput(project.project.wake_condition || "");
    setRepoDraft({ alias: "", url: "", branch: "main" });
    setSplitDraft({ id: "", name: "" });
    setOpenSec({ repo: false, wake: Boolean(project.project.wake_condition), manage: false });
    setConfirmDeleteId("");
  }, [project?.project.id, project?.project.wake_condition, project?.project.manifest?.repos?.length]);

  async function mutate(fn: (pid: string) => Promise<void>, errPrefix: string) {
    if (!project || busy) return;
    setBusy(true);
    await runWithToast(() => fn(project.project.id), errPrefix, showToast);
    setBusy(false);
  }

  const updateWake = (nextWake: string) =>
    void mutate(async (pid) => {
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/stage`, { method: "POST", json: { stage: nextWake ? "parked" : canonicalSpaceStage(project!.project.stage), wake_condition: nextWake } });
      await onReloadProject(pid);
      await onRefresh();
      showToast(nextWake ? `Parked with wake: ${nextWake}` : "Cleared wake condition");
    }, "Update failed");

  const handleAddRepo = (e: FormEvent) => {
    e.preventDefault();
    if (!repoDraft.url.trim()) return;
    void mutate(async (pid) => {
      const existing = project!.project.manifest?.repos || [];
      const name = repoDraft.alias.trim() || repoDraft.url.trim().split("/").pop()?.replace(/\.git$/, "") || `repo-${existing.length + 1}`;
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/repos`, { method: "PUT", json: { repos: [...existing, { name, url: repoDraft.url.trim(), default_branch: repoDraft.branch.trim() || "main" }] } });
      await onReloadProject(pid);
      await onRefresh();
      showToast(`Added repo ${name}`);
    }, "Add repo failed");
  };

  const handleRemoveRepo = (repoName: string) =>
    void mutate(async (pid) => {
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/repos`, { method: "PUT", json: { repos: (project!.project.manifest?.repos || []).filter((r) => r.name !== repoName) } });
      await onReloadProject(pid);
      await onRefresh();
      showToast(`Removed repo ${repoName}`);
    }, "Remove repo failed");

  const handleSplit = (e: FormEvent) => {
    e.preventDefault();
    if (!splitDraft.id.trim()) return;
    void mutate(async (pid) => {
      const nextId = splitDraft.id.trim();
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}/split`, { method: "POST", json: { new_id: nextId, new_name: splitDraft.name.trim() || nextId } });
      await onReloadProject(nextId);
      await onRefresh();
      showToast(`Split into ${nextId}`);
    }, "Split failed");
  };

  const handleDelete = () =>
    void mutate(async (pid) => {
      await apiFetch(`/api/v1/projects/${encodeURIComponent(pid)}`, { method: "DELETE" });
      setConfirmDeleteId("");
      onDeletedProject(pid);
      await onRefresh();
      showToast(`Deleted project ${pid}`);
    }, "Delete failed");

  const repos = project?.project.manifest?.repos || [];

  return (
    <SlideDrawer
      open={Boolean(project)}
      onClose={() => { setConfirmDeleteId(""); onClose(); }}
      closeOnEscape={false}
      loading={busy}
      loadingTone="oculus"
      title={project?.project.name}
      subtitle={project ? `${project.project.id} / ${spaceStageLabel(project.project)}` : undefined}
      headerActions={project ? <Button variant="primary" size="sm" onClick={() => onOpenInStream(project.project.id)}><Play className="w-3 h-3" /> Open in Stream</Button> : undefined}
    >
      {project && (
        <>
          {project.project.resume && (
            <section className="rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-4 space-y-2 text-xs">
              <h4 className="text-xs font-semibold text-[var(--oculus)]">Where we left off</h4>
              <ul className="space-y-1.5 text-[var(--ink-primary)]/85">
                <li><span className="font-medium text-[var(--ink-primary)]">Current state: </span>{sanitizeHumanText(project.project.resume.current_state)}</li>
                <li>
                  <span className="font-medium text-[var(--ink-primary)]">Last verified: </span>
                  {project.project.resume.last_verified_artifact ? (
                    <button type="button" onClick={() => onOpenArtifact(project.project.resume!.last_verified_artifact!)} className="font-medium text-[var(--oculus)] hover:underline cursor-pointer">Inspect verified bundle</button>
                  ) : <span className="text-[var(--ink-muted)]">none yet</span>}
                </li>
                <li><span className="font-medium text-[var(--ink-primary)]">Next action: </span>{sanitizeHumanText(project.project.resume.next_suggested_action)}</li>
              </ul>
            </section>
          )}

          {project.runs?.length > 0 && (
            <section className="space-y-2">
              <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5"><Activity className="w-3.5 h-3.5" /> Recent runs ({project.runs.length})</h4>
              <div className="divide-y divide-[var(--hairline)] rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)]">
                {project.runs.slice(0, 6).map((r) => (
                  <div key={r.id} className="p-3 flex items-center justify-between gap-2 text-xs">
                    <div className="min-w-0">
                      <div className="font-mono text-[11px] truncate">{formatRouteBadge(r.role || "code", r.model, r.route_reason)}</div>
                      <div className="text-[11px] font-mono text-[var(--ink-muted)] flex flex-wrap items-center gap-2.5">
                        <span>{r.status}</span><span>{formatRelativeTime(r.started_at)}</span><span>{r.steps} {r.steps === 1 ? "step" : "steps"}</span>
                      </div>
                    </div>
                    <Button variant="ghost" size="sm" onClick={() => onOpenStepRail(r)}>Step Rail</Button>
                  </div>
                ))}
              </div>
            </section>
          )}

          {project.compiled_context && (
            <section className="space-y-1.5">
              <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5"><Layers className="w-3.5 h-3.5" /> Project context ({project.compiled_context.token_count} tokens)</h4>
              <pre className="text-xs font-mono whitespace-pre-wrap rounded-none bg-[var(--stone-0)] border border-[var(--hairline-strong)] p-3 max-h-48 overflow-y-auto">{project.compiled_context.packet_markdown}</pre>
            </section>
          )}

          {(project.tasks?.length || 0) > 0 && (
            <section className="space-y-2">
              <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5"><GitBranch className="w-3.5 h-3.5" /> Tasks ({project.tasks.length})</h4>
              <div className="divide-y divide-[var(--hairline)] rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)]">
                {project.tasks.map((t) => <div key={t.id} className="px-3 py-2.5 flex items-center justify-between gap-2 text-xs"><span className="truncate font-medium">{t.title}</span><span className="font-mono text-[11px] text-[var(--ink-muted)] shrink-0">{t.status}</span></div>)}
              </div>
            </section>
          )}

          {(project.claims?.length || 0) > 0 && (
            <section className="space-y-2">
              <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">Active memories ({project.claims.length})</h4>
              <div className="divide-y divide-[var(--hairline)] rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)]">
                {project.claims.map((c) => <div key={c.id} className="p-3 text-xs space-y-1"><span className="font-mono text-[10px] text-[var(--oculus)]">{c.layer}</span><p className="text-[var(--ink-primary)]/85 leading-relaxed">{sanitizeHumanText(c.statement)}</p></div>)}
              </div>
            </section>
          )}

          <DisclosureSection title={`Repositories${repos.length ? ` (${repos.length})` : ""}`} toggleLabel={<><Plus className="w-3 h-3" /> {openSec.repo ? "Cancel" : "Add repo"}</>} onToggle={() => setOpenSec((s) => ({ ...s, repo: !s.repo }))}>
            {repos.length > 0 && (
              <div className="divide-y divide-[var(--hairline)] rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)]">
                {repos.map((r) => (
                  <div key={r.name} className="px-3 py-2 flex items-center justify-between gap-2 text-xs">
                    <div className="min-w-0 font-mono">
                      <span className="text-[var(--oculus)]">{r.name}</span><span className="text-[var(--ink-muted)]"> / {r.default_branch || "main"}</span>
                      <div className="text-[11px] text-[var(--ink-muted)] truncate">{r.url}</div>
                    </div>
                    <button type="button" disabled={busy} onClick={() => handleRemoveRepo(r.name)} className="p-1 text-[var(--ink-muted)] hover:text-[var(--crimson)] cursor-pointer" title="Remove repo"><Trash2 className="w-3.5 h-3.5" /></button>
                  </div>
                ))}
              </div>
            )}
            {openSec.repo && (
              <form onSubmit={handleAddRepo} className="rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-3 grid grid-cols-1 sm:grid-cols-3 gap-2">
                <input value={repoDraft.alias} onChange={(e) => setRepoDraft((d) => ({ ...d, alias: e.target.value }))} placeholder="alias" className={INPUT_CLS} />
                <input value={repoDraft.url} onChange={(e) => setRepoDraft((d) => ({ ...d, url: e.target.value }))} placeholder="https://github.com/org/repo" className={`sm:col-span-2 ${INPUT_CLS}`} />
                <input value={repoDraft.branch} onChange={(e) => setRepoDraft((d) => ({ ...d, branch: e.target.value }))} placeholder="branch (main)" className={INPUT_CLS} />
                <Button type="submit" variant="primary" size="sm" disabled={busy || !repoDraft.url.trim()} className="sm:col-span-2">Attach repository</Button>
              </form>
            )}
          </DisclosureSection>

          <DisclosureSection title="Watch & Wake" badge={project.project.wake_condition} toggleLabel={openSec.wake ? "Hide" : project.project.wake_condition ? "Edit wake" : "Set wake"} onToggle={() => setOpenSec((s) => ({ ...s, wake: !s.wake }))}>
            {openSec.wake && (
              <form onSubmit={(e) => { e.preventDefault(); updateWake(wakeInput.trim()); }} className="flex items-center gap-2">
                <input value={wakeInput} onChange={(e) => setWakeInput(e.target.value)} placeholder="after:24h, inbox_clear, or url:https://example.com" className="flex-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2.5 py-1.5 text-base sm:text-xs font-mono focus:outline-none focus:border-[var(--oculus)]" />
                {wakeInput.trim() && <Button type="submit" variant="primary" size="sm" disabled={busy}>Save</Button>}
                {project.project.wake_condition && <Button variant="secondary" size="sm" disabled={busy} onClick={() => { setWakeInput(""); updateWake(""); }}>Clear</Button>}
              </form>
            )}
          </DisclosureSection>

          <DisclosureSection title="Manage project" toggleLabel={openSec.manage ? "Hide" : "Split or Delete"} onToggle={() => setOpenSec((s) => { if (s.manage) setConfirmDeleteId(""); return { ...s, manage: !s.manage }; })}>
            {openSec.manage && (
              <div className="rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-3.5 space-y-4">
                <form onSubmit={handleSplit} className="space-y-2">
                  <div className="text-[11px] font-medium text-[var(--ink-secondary)]">Split into a new project</div>
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                    <input value={splitDraft.id} onChange={(e) => setSplitDraft((d) => ({ ...d, id: e.target.value }))} placeholder="new-project-id" className={INPUT_CLS} />
                    <input value={splitDraft.name} onChange={(e) => setSplitDraft((d) => ({ ...d, name: e.target.value }))} placeholder="New project name" className="rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2.5 py-1.5 text-base sm:text-xs focus:outline-none focus:border-[var(--oculus)]" />
                    <Button type="submit" variant="secondary" size="sm" disabled={busy || !splitDraft.id.trim()}>Split</Button>
                  </div>
                </form>
                <div className="pt-3 border-t border-[var(--hairline)] flex flex-wrap items-center justify-between gap-3">
                  <div className="text-[11px] text-[var(--ink-secondary)]">
                    {confirmDeleteId === project.project.id ? `Confirm permanent deletion of "${project.project.id}", its runs, artifacts, and project memories.` : "Permanently remove this project, its runs, and project memories."}
                  </div>
                  {confirmDeleteId === project.project.id ? (
                    <div className="flex items-center gap-2 shrink-0">
                      <Button variant="secondary" size="sm" disabled={busy} onClick={() => setConfirmDeleteId("")}>Cancel</Button>
                      <Button variant="danger" size="sm" loading={busy} onClick={handleDelete}>Confirm delete</Button>
                    </div>
                  ) : (
                    <Button variant="danger" size="sm" className="shrink-0" onClick={() => setConfirmDeleteId(project.project.id)}>Delete project</Button>
                  )}
                </div>
              </div>
            )}
          </DisclosureSection>
        </>
      )}
    </SlideDrawer>
  );
}
