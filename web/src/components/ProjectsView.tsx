import { useMemo } from "react";
import { Sparkles } from "lucide-react";
import { ForgeChange, Project } from "../api";
import { Button } from "../ui";
import { canonicalSpaceStage, formatRelativeTime } from "../utils";

interface ProjectsViewProps {
  projects: Project[];
  changes: ForgeChange[];
  onOpenSpark: () => void;
  onOpenProject: (id: string) => void;
}

// The four stages of a Space. Every Space lands in exactly one group.
const STAGE_GROUPS: Array<{ stage: "idea" | "building" | "live" | "parked"; title: string; dot: string }> = [
  { stage: "idea", title: "Ideas", dot: "bg-zinc-400" },
  { stage: "building", title: "Building", dot: "bg-[var(--oculus)]" },
  { stage: "live", title: "Built", dot: "bg-[#059669] dark:bg-[#34d399]" },
  { stage: "parked", title: "Parked", dot: "bg-[var(--amber)]" },
];

export default function ProjectsView({ projects, changes, onOpenSpark, onOpenProject }: ProjectsViewProps) {
  const needsYou = useMemo(() => {
    const ids = new Set<string>();
    for (const ch of changes || []) {
      if (ch.status === "gate" || ch.status === "conflict") ids.add(ch.space_id);
    }
    return ids;
  }, [changes]);

  const columns = useMemo(
    () =>
      STAGE_GROUPS.map((group) => ({
        ...group,
        items: projects.filter((p) => canonicalSpaceStage(p.stage) === group.stage),
      })),
    [projects]
  );

  // Empty stages stay out of the way. With no Spaces at all the board shows one line instead.
  const shown = columns.filter((col) => col.items.length > 0);

  return (
    <div className="cr-view-enter max-w-5xl mx-auto p-4 sm:p-6 space-y-6">
      <div className="flex items-center justify-between">
        <div>
          <p className="text-sm text-[var(--ink-secondary)]">{projects.length ? `${projects.length} ${projects.length === 1 ? "Space" : "Spaces"} by stage` : "No Spaces yet"}</p>
        </div>
        <Button variant="primary" onClick={onOpenSpark}>
          <Sparkles className="w-3.5 h-3.5" /> New idea
        </Button>
      </div>

      {projects.length === 0 && (
        <p className="text-sm text-[var(--ink-secondary)]">Describe an idea and Pantheon turns it into a Space it can build.</p>
      )}
      <div className={`grid grid-cols-1 gap-6 ${shown.length >= 4 ? "md:grid-cols-2 lg:grid-cols-4" : shown.length === 3 ? "md:grid-cols-3" : shown.length === 2 ? "md:grid-cols-2" : ""}`}>
        {shown.map((col) => (
          <section key={col.stage} className="border-t border-[var(--hairline)] pt-3 space-y-2.5">
            <div className="flex items-center justify-between">
              <span className="flex items-center gap-2 text-xs font-semibold">
                <span className={`w-2 h-2 ${col.dot}`} /> {col.title}
              </span>
              {col.items.length > 0 && <span className="text-xs tabular-nums text-[var(--ink-secondary)]">{col.items.length}</span>}
            </div>
            {col.items.map((p) => (
                <button
                  key={p.id}
                  onClick={() => onOpenProject(p.id)}
                  className="cr-press w-full text-left border border-[var(--hairline)] bg-[var(--stone-1)] p-3 hover:border-[var(--oculus)]/50 transition cursor-pointer"
                >
                  <div className="text-sm font-medium truncate">{p.name || p.id}</div>
                  <div className="flex items-center gap-2 mt-1.5 text-xs tabular-nums text-[var(--ink-secondary)]">
                    {formatRelativeTime(p.last_touched_at || p.updated_at || p.created_at) && <span>{formatRelativeTime(p.last_touched_at || p.updated_at || p.created_at)}</span>}
                    {needsYou.has(p.id) && (
                      <span className="border border-[var(--amber)]/40 bg-[var(--amber)]/12 text-[var(--amber)] px-1 py-0.5">needs you</span>
                    )}
                  </div>
                </button>
            ))}
          </section>
        ))}
      </div>
    </div>
  );
}
