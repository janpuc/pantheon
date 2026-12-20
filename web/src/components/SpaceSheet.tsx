import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { Check, Globe } from "lucide-react";
import { createProject, formatApiError, type AgentV2, type ForgeChange, type Project } from "../api";
import { agentDisplayName, agentStatusTone, formatAgentElapsed, isAgentActive } from "../agents";
import { isTouchPrimary } from "../hooks/useVisualViewport";
import { Dialog } from "../ui";
import { spaceStageLabel } from "../utils";

const FAILED_CHANGE_STATUSES = new Set(["failed", "abandoned", "declined"]);

const fieldClass =
  "w-full min-h-11 rounded-lg border border-[var(--hairline)] bg-[var(--stone-0)] px-3 py-2 text-[16px] sm:text-sm text-[var(--ink-primary)] placeholder:text-[var(--ink-muted)] focus:outline-none focus:border-[var(--oculus)]";

const rowClass = "cr-press flex w-full min-w-0 items-center gap-2 px-2.5 text-left rounded-lg hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.995]";

const sectionLabel = "px-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]";

// activeAgentsInSpace lists the agents still working inside one Space.
export function activeAgentsInSpace(agents: AgentV2[], spaceId: string): AgentV2[] {
  return agents.filter((agent) => agent.space_id === spaceId && isAgentActive(agent.status));
}

// spaceHasFailedChange is true when any change in the Space needs a rescue.
export function spaceHasFailedChange(changes: ForgeChange[], spaceId: string): boolean {
  if (!spaceId) return false;
  return changes.some((change) => change.space_id === spaceId && FAILED_CHANGE_STATUSES.has((change.status || "").toLowerCase()));
}

interface SpaceSheetProps {
  projects: Project[];
  agents: AgentV2[];
  changes: ForgeChange[];
  current: string;
  previous: string;
  creating?: boolean;
  onClose: () => void;
  onSpace: (id: string) => void;
  onAgent: (id: string) => void;
  onCreated: (id: string) => void;
}

export default function SpaceSheet({ projects, agents, changes, current, previous, creating: startCreating = false, onClose, onSpace, onAgent, onCreated }: SpaceSheetProps) {
  const touch = isTouchPrimary();
  const [creating, setCreating] = useState(startCreating);
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState(0);
  const searchRef = useRef<HTMLInputElement | null>(null);

  const [spaceId, setSpaceId] = useState("");
  const [spaceName, setSpaceName] = useState("");
  const [repoURL, setRepoURL] = useState("");
  const [delivery, setDelivery] = useState<"auto" | "review">("auto");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const search = query.trim().toLowerCase();

  // Keep desktop focus on the search field without ever popping the iOS keyboard.
  useEffect(() => {
    if (creating || touch) return;
    searchRef.current?.focus();
  }, [creating, touch]);

  const sortedProjects = useMemo(() => {
    const matches = projects.filter((project) => !search || `${project.name} ${project.id}`.toLowerCase().includes(search));
    const copy = matches.slice();
    copy.sort((a, b) => {
      if (search) return (a.name || a.id).localeCompare(b.name || b.id);
      const pa = a.id === previous ? 0 : 1;
      const pb = b.id === previous ? 0 : 1;
      if (pa !== pb) return pa - pb;
      return (a.name || a.id).localeCompare(b.name || b.id);
    });
    return copy;
  }, [projects, previous, search]);

  const activeAgents = useMemo(() => {
    const live = agents.filter((agent) => isAgentActive(agent.status));
    if (!search) return live;
    const recent = agents.filter((agent) => !isAgentActive(agent.status));
    return [...live, ...recent].filter((agent) => `${agentDisplayName(agent)} ${agent.space_id} ${agent.id}`.toLowerCase().includes(search));
  }, [agents, search]);

  const destinations = useMemo(
    () => [
      { key: "stream", run: () => onSpace("") },
      ...sortedProjects.map((project) => ({ key: `space:${project.id}`, run: () => onSpace(project.id) })),
      ...activeAgents.map((agent) => ({ key: `agent:${agent.id}`, run: () => onAgent(agent.id) })),
    ],
    [activeAgents, onAgent, onSpace, sortedProjects],
  );
  const index = Math.min(selected, Math.max(0, destinations.length - 1));
  const activeKey = destinations[index]?.key || "";

  const onArrow = (key: string) => {
    if (key !== "ArrowDown" && key !== "ArrowUp") return;
    const next = Math.max(0, Math.min(destinations.length - 1, index + (key === "ArrowDown" ? 1 : -1)));
    setSelected(next);
    document.getElementById(`space-sheet-item-${next}`)?.scrollIntoView({ block: "nearest" });
  };

  const submitCreate = async (e: FormEvent) => {
    e.preventDefault();
    const id = spaceId.trim().toLowerCase();
    if (!id) {
      setError("A Space ID is required");
      return;
    }
    if (!/^[a-z0-9][a-z0-9-]*$/.test(id)) {
      setError("The Space ID must be a lowercase slug, letters, numbers and dashes only");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const name = spaceName.trim();
      const repo = repoURL.trim();
      const created = await createProject({
        id,
        ...(name ? { name } : {}),
        ...(repo ? { repo_url: repo } : {}),
        delivery,
      });
      onCreated(created?.id || id);
    } catch (err) {
      setError(formatApiError(err, "Could not create the Space").message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={onClose}
      closeOnEscape={false}
      title={creating ? "New Space" : "Go into"}
      headerRight={
        <button
          type="button"
          onClick={() => setCreating((value) => !value)}
          className="cr-press inline-flex min-h-11 shrink-0 items-center justify-center rounded-lg px-2.5 text-sm font-medium text-[var(--oculus)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.99]"
        >
          {creating ? "Back" : "+ New"}
        </button>
      }
    >
      {creating ? (
        <form onSubmit={submitCreate} className="flex-1 min-h-0 cr-scroll p-4 space-y-3">
          <label className="block space-y-1">
            <span className="text-xs font-medium text-[var(--ink-secondary)]">Space ID</span>
            <input
              required
              value={spaceId}
              onChange={(e) => { setSpaceId(e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, "")); setError(""); }}
              placeholder="my-space"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className={fieldClass}
            />
          </label>
          <label className="block space-y-1">
            <span className="text-xs font-medium text-[var(--ink-secondary)]">Display name</span>
            <input
              value={spaceName}
              onChange={(e) => setSpaceName(e.target.value)}
              placeholder="My Space"
              className={fieldClass}
            />
          </label>
          <label className="block space-y-1">
            <span className="text-xs font-medium text-[var(--ink-secondary)]">Git repo URL</span>
            <input
              value={repoURL}
              onChange={(e) => setRepoURL(e.target.value)}
              placeholder="https://github.com/owner/repo"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              inputMode="url"
              className={fieldClass}
            />
          </label>
          <div className="space-y-1">
            <span className="text-xs font-medium text-[var(--ink-secondary)]">Delivery</span>
            <div className="grid grid-cols-2 gap-2" role="group" aria-label="Delivery mode">
              {([["auto", "Auto"], ["review", "Review"]] as const).map(([value, label]) => {
                const active = delivery === value;
                return (
                  <button
                    key={value}
                    type="button"
                    aria-pressed={active}
                    onClick={() => setDelivery(value)}
                    className={`cr-press inline-flex min-h-11 items-center justify-center rounded-lg border px-3 text-sm cursor-pointer active:scale-[0.99] ${
                      active
                        ? "border-[var(--oculus)]/50 bg-[var(--oculus-dim)] font-semibold text-[var(--oculus)]"
                        : "border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-secondary)]"
                    }`}
                  >
                    {label}
                  </button>
                );
              })}
            </div>
          </div>
          {error && (
            <p role="alert" className="rounded-lg border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 px-3 py-2 text-xs text-[var(--crimson)] break-words [overflow-wrap:anywhere]">
              {error}
            </p>
          )}
          <button
            type="submit"
            disabled={busy}
            className="cr-press inline-flex min-h-11 w-full items-center justify-center rounded-lg bg-[var(--oculus)] px-4 text-sm font-semibold text-[var(--stone-0)] hover:opacity-90 cursor-pointer active:scale-[0.99] disabled:opacity-50"
          >
            {busy ? "Creating" : "Create Space"}
          </button>
        </form>
      ) : (
        <form
          onSubmit={(e) => { e.preventDefault(); destinations[index]?.run(); }}
          className="flex-1 min-h-0 flex flex-col"
        >
          <div className="shrink-0 px-3 pt-3 pb-2">
            <input
              ref={searchRef}
              autoFocus={!touch}
              value={query}
              onChange={(e) => { setQuery(e.target.value); setSelected(0); }}
              onKeyDown={(e) => onArrow(e.key)}
              aria-label="Find a Space or Agent"
              placeholder="Find a Space or Agent"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className={`${fieldClass} bg-[var(--stone-1)]`}
            />
          </div>
          <div className="flex-1 min-h-0 cr-scroll px-3 pb-3 space-y-3">
            <button
              id={activeKey === "stream" ? `space-sheet-item-${index}` : undefined}
              type="button"
              onClick={() => onSpace("")}
              className={`${rowClass} min-h-11 ${activeKey === "stream" ? "bg-[var(--stone-2)]" : ""}`}
            >
              <span className="min-w-0 flex-1 truncate text-sm">Stream</span>
              {current === "" && <Check size={16} className="shrink-0 text-[var(--oculus)]" aria-label="Current Space" />}
            </button>

            <section className="space-y-1.5">
              <h4 className={sectionLabel}>Spaces</h4>
              {!sortedProjects.length && <p className="px-1 py-2 text-sm text-[var(--ink-secondary)]">{search ? "No Space matches that search" : "No Spaces yet"}</p>}
              {sortedProjects.map((project) => {
                const key = `space:${project.id}`;
                const live = activeAgentsInSpace(agents, project.id).length;
                const failed = spaceHasFailedChange(changes, project.id);
                const isCurrent = project.id === current;
                return (
                  <button
                    key={project.id}
                    id={activeKey === key ? `space-sheet-item-${index}` : undefined}
                    type="button"
                    onClick={() => onSpace(project.id)}
                    className={`${rowClass} min-h-12 py-1.5 ${activeKey === key ? "bg-[var(--stone-2)]" : ""}`}
                  >
                    <span className="min-w-0 flex-1 truncate text-sm text-[var(--ink-primary)]">{project.name || project.id}</span>
                    <span className="shrink-0 rounded border border-[var(--hairline)] bg-[var(--stone-2)] px-1.5 py-0.5 text-[11px] text-[var(--ink-secondary)]">
                      {spaceStageLabel(project)}
                    </span>
                    {live > 0 && (
                      <span className="shrink-0 rounded-full border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] px-1.5 py-0.5 text-[11px] font-semibold tabular-nums text-[var(--oculus)]">
                        {live}
                      </span>
                    )}
                    {failed && <span aria-label="Failed change" className="h-2 w-2 shrink-0 rounded-full bg-[var(--crimson)]" />}
                    {project.live_url && <Globe size={13} className="shrink-0 text-[var(--oculus)]" aria-label="Live URL" />}
                    {isCurrent && <Check size={16} className="shrink-0 text-[var(--oculus)]" aria-label="Current Space" />}
                  </button>
                );
              })}
            </section>

            <section className="space-y-1.5">
              <h4 className={sectionLabel}>Active Agents</h4>
              {!activeAgents.length && <p className="px-1 py-2 text-sm text-[var(--ink-secondary)]">No active Agents</p>}
              {activeAgents.map((agent) => {
                const key = `agent:${agent.id}`;
                return (
                  <button
                    key={agent.id}
                    id={activeKey === key ? `space-sheet-item-${index}` : undefined}
                    type="button"
                    onClick={() => onAgent(agent.id)}
                    className={`${rowClass} min-h-12 py-1.5 ${activeKey === key ? "bg-[var(--stone-2)]" : ""}`}
                  >
                    <span className={`h-2 w-2 shrink-0 rounded-full bg-current ${agentStatusTone(agent.status)}`} aria-hidden="true" />
                    <span className="min-w-0 flex-1 truncate text-sm text-[var(--ink-primary)]">{agentDisplayName(agent)}</span>
                    <span className="min-w-0 shrink truncate font-mono text-[11px] text-[var(--ink-secondary)]">{agent.space_id || "Stream"}</span>
                    <span className="shrink-0 font-mono text-[11px] tabular-nums text-[var(--ink-muted)]">
                      {formatAgentElapsed(agent.started_at, agent.finished_at)}
                    </span>
                  </button>
                );
              })}
            </section>
          </div>
        </form>
      )}
    </Dialog>
  );
}
