import { useMemo } from "react";
import { ChevronRight, Sparkles } from "lucide-react";
import { Project, TaskItem } from "../api";
import { Button } from "../ui";

interface ProjectsViewProps {
  projects: Project[];
  inbox: TaskItem[];
  onOpenSpark: () => void;
  onOpenProject: (id: string) => void;
}

export default function ProjectsView({ projects, inbox, onOpenSpark, onOpenProject }: ProjectsViewProps) {
  const columns = useMemo(() => {
    const waitingIds = new Set(inbox.map((c) => c.project_id));
    return [
      { title: "Active", items: projects.filter((p) => ["shaping", "building", "shipping"].includes(p.stage)), dot: "bg-[var(--oculus)]" },
      { title: "Waiting on You", items: projects.filter((p) => waitingIds.has(p.id)), dot: "bg-[var(--amber)]" },
      { title: "Autopilot", items: projects.filter((p) => p.stage === "maintaining"), dot: "bg-[#059669] dark:bg-[#34d399]" },
      { title: "Sparks & Parked", items: projects.filter((p) => ["spark", "parked", "archived"].includes(p.stage)), dot: "bg-zinc-400" },
    ];
  }, [projects, inbox]);

  return (
    <div className="cr-view-enter max-w-5xl mx-auto p-4 sm:p-6 space-y-6">
      <div className="flex items-center justify-between">
        <div>
          <h1 className="font-display text-lg font-semibold tracking-tight">Projects</h1>
          <p className="text-xs text-[var(--ink-secondary)]">Projects organized by current stage.</p>
        </div>
        <Button variant="primary" onClick={onOpenSpark}>
          <Sparkles className="w-3.5 h-3.5" /> New Spark
        </Button>
      </div>

      <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-6">
        {columns.map((col) => (
          <section key={col.title} className="border-t border-[var(--hairline)] pt-3 space-y-2.5">
            <div className="flex items-center justify-between">
              <span className="flex items-center gap-2 text-xs font-semibold">
                <span className={`w-2 h-2 ${col.dot}`} /> {col.title}
              </span>
              {col.items.length > 0 && <span className="text-[11px] font-mono text-[var(--ink-secondary)]">{col.items.length}</span>}
            </div>
            {col.items.length === 0 ? (
              <p className="text-xs text-[var(--ink-secondary)] py-3">None</p>
            ) : (
              col.items.map((p) => (
                <button
                  key={p.id}
                  onClick={() => onOpenProject(p.id)}
                  className="cr-press w-full text-left border border-[var(--hairline)] bg-[var(--stone-1)] p-3 hover:border-[var(--oculus)]/50 transition cursor-pointer"
                >
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-medium truncate">{p.name}</span>
                    <ChevronRight className="w-3.5 h-3.5 text-[var(--ink-secondary)] shrink-0" />
                  </div>
                  <div className="flex items-center gap-2 mt-1.5 text-[11px] font-mono text-[var(--ink-secondary)]">
                    <span>{p.stage}</span>
                    <span>{p.id}</span>
                  </div>
                </button>
              ))
            )}
          </section>
        ))}
      </div>
    </div>
  );
}
