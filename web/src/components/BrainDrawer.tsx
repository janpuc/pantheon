import { useCallback, useEffect, useMemo, useState, type FormEvent } from "react";
import { Brain, ChevronDown, ChevronRight, Plus, RefreshCw, Trash2 } from "lucide-react";
import { apiFetch, ClaimItem, Project } from "../api";
import { Button, Select, SlideDrawer } from "../ui";
import { computeRelatedClaims, runWithToast, sanitizeHumanText } from "../utils";

interface BrainDrawerProps {
  open: boolean;
  onClose: () => void;
  projects: Project[];
  mountedProject: string;
  showToast: (msg: string) => void;
}

export default function BrainDrawer({ open, onClose, projects, mountedProject, showToast }: BrainDrawerProps) {
  const [claims, setClaims] = useState<ClaimItem[]>([]);
  const [refreshing, setRefreshing] = useState(false);
  const [recallQuery, setRecallQuery] = useState("");
  const [newText, setNewText] = useState("");
  const [newLayer, setNewLayer] = useState<"decision" | "constraint" | "world_fact" | "experience">("decision");
  const [addOpen, setAddOpen] = useState(false);
  const [projectFilter, setProjectFilter] = useState("");
  const [layerFilter, setLayerFilter] = useState("all");
  const [expandedRelated, setExpandedRelated] = useState<Record<string, boolean>>({});
  const [highlightedId, setHighlightedId] = useState("");

  const loadClaims = useCallback(async () => {
    try {
      const res = await apiFetch<{ claims: ClaimItem[] }>("/api/v1/brain/claims");
      setClaims(res.claims || []);
    } catch (err) {
      console.error("load claims error:", err);
    }
  }, []);

  useEffect(() => {
    if (open) void loadClaims();
  }, [open, loadClaims]);

  const scopeOptions = useMemo(() => {
    const seen = new Set<string>(["global"]);
    const opts: Array<{ value: string; label: string; sublabel?: string; title?: string }> = [
      { value: "", label: "All scopes", title: "Show notes across all scopes" },
      { value: "global", label: "global", title: "Global notes" },
    ];
    for (const p of projects) {
      const sc = `project:${p.id}`;
      if (!seen.has(sc)) { seen.add(sc); opts.push({ value: sc, label: p.id, sublabel: sc, title: `${p.name} (${sc})` }); }
    }
    for (const c of claims) {
      if (c.scope && !seen.has(c.scope)) { seen.add(c.scope); opts.push({ value: c.scope, label: c.scope.replace(/^project:/, ""), sublabel: c.scope, title: c.scope }); }
    }
    return opts;
  }, [projects, claims]);

  const relatedMap = useMemo(() => computeRelatedClaims(claims), [claims]);

  const filtered = useMemo(
    () =>
      claims.filter((c) => {
        if (projectFilter && c.scope !== projectFilter) return false;
        if (layerFilter !== "all") {
          const norm = c.layer.toLowerCase();
          if (layerFilter === "fact" ? norm !== "world_fact" && norm !== "fact" : norm !== layerFilter) return false;
        }
        return true;
      }),
    [claims, projectFilter, layerFilter]
  );

  const handleRecall = (e: FormEvent) => {
    e.preventDefault();
    if (!recallQuery.trim()) { void loadClaims(); return; }
    void runWithToast(
      async () => {
        const res = await apiFetch<{ claims: ClaimItem[] }>("/api/v1/brain/recall", { method: "POST", json: { query: recallQuery.trim(), limit: 15 } });
        setClaims(res.claims || []);
      },
      "Recall failed",
      showToast
    );
  };

  const handleRetain = (e: FormEvent) => {
    e.preventDefault();
    if (!newText.trim()) return;
    const scope = projectFilter || (mountedProject ? `project:${mountedProject}` : "global");
    void runWithToast(
      async () => {
        await apiFetch("/api/v1/brain/retain", { method: "POST", json: { scope, layer: newLayer, statement: newText.trim(), confidence: 0.95 } });
        setNewText("");
        setAddOpen(false);
        await loadClaims();
        showToast("Saved note");
      },
      "Save failed",
      showToast
    );
  };

  const handlePrune = (id: string) =>
    void runWithToast(
      async () => {
        await apiFetch(`/api/v1/brain/claims/${encodeURIComponent(id)}/status`, { method: "POST", json: { status: "superseded" } });
        await loadClaims();
      },
      "Update failed",
      showToast
    );

  return (
    <SlideDrawer
      open={open}
      onClose={onClose}
      closeOnEscape={false}
      loading={refreshing}
      loadingTone="oculus"
      title={<><Brain className="w-4 h-4 text-[var(--oculus)]" /><span>Brain</span></>}
      headerActions={
        <>
          <Button
            variant="ghost"
            size="sm"
            disabled={refreshing}
            onClick={() => {
              setRefreshing(true);
              void apiFetch("/api/v1/brain/reflect", { method: "POST", json: { project_id: mountedProject } })
                .then(() => showToast("Refreshed project notes"))
                .finally(() => setRefreshing(false));
            }}
          >
            <RefreshCw className="w-3.5 h-3.5" /> Refresh
          </Button>
          <Button variant={addOpen ? "secondary" : "primary"} size="sm" onClick={() => setAddOpen((v) => !v)}>
            <Plus className="w-3.5 h-3.5" /> Add
          </Button>
        </>
      }
    >
      {addOpen && (
        <form onSubmit={handleRetain} className="rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-3.5 space-y-2.5">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-[var(--ink-primary)]">Leave a note</span>
            <Select
              size="sm"
              align="right"
              value={newLayer}
              onChange={(val) => setNewLayer(val as typeof newLayer)}
              options={[
                { value: "decision", label: "decision" },
                { value: "constraint", label: "constraint" },
                { value: "world_fact", label: "fact" },
                { value: "experience", label: "experience" },
              ]}
              className="w-32"
              ariaLabel="Note layer"
            />
          </div>
          <div className="flex gap-2">
            <input
              value={newText}
              onChange={(e) => setNewText(e.target.value)}
              placeholder="Record a durable decision, constraint, or fact"
              className="flex-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-3 py-2 text-base sm:text-xs focus:outline-none focus:border-[var(--oculus)]"
            />
            <Button type="submit" variant="primary" size="sm" disabled={!newText.trim()}>Save</Button>
          </div>
        </form>
      )}

      <div className="space-y-3">
        <div className="flex flex-col sm:flex-row gap-2">
          <form onSubmit={handleRecall} className="flex-1 flex gap-2">
            <input
              value={recallQuery}
              onChange={(e) => setRecallQuery(e.target.value)}
              placeholder="Search saved decisions and notes"
              className="flex-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-3 py-1.5 text-base sm:text-xs focus:outline-none focus:border-[var(--oculus)]"
            />
            <Button type="submit" variant="secondary" size="sm">Search</Button>
          </form>
          <Select size="sm" align="right" value={projectFilter} onChange={setProjectFilter} options={scopeOptions} className="sm:w-44" ariaLabel="Filter notes by project" />
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5">
            {(["all", "decision", "constraint", "fact", "experience"] as const).map((layer) => (
              <button
                key={layer}
                type="button"
                onClick={() => setLayerFilter(layer)}
                className={`rounded-[2px] px-2.5 py-1 text-xs font-medium border transition-colors cursor-pointer ${
                  layerFilter === layer ? "border-[var(--oculus)]/50 bg-[var(--stone-2)] text-[var(--ink-primary)]" : "border-[var(--hairline)] bg-transparent text-[var(--ink-secondary)] hover:text-[var(--ink-primary)]"
                }`}
              >
                {layer.charAt(0).toUpperCase() + layer.slice(1)}
              </button>
            ))}
          </div>
          <span className="text-xs tabular-nums text-[var(--ink-muted)]">
            {filtered.length} {filtered.length === 1 ? "note" : "notes"}
          </span>
        </div>
      </div>

      {filtered.length === 0 ? (
        <div className="rounded-none border border-dashed border-[var(--hairline-strong)] p-8 text-center text-xs text-[var(--ink-secondary)]">
          No matching notes.
          {(projectFilter || layerFilter !== "all") && (
            <div className="mt-2">
              <Button variant="ghost" size="sm" onClick={() => { setProjectFilter(""); setLayerFilter("all"); }}>Clear filters</Button>
            </div>
          )}
        </div>
      ) : (
        <div className="divide-y divide-[var(--hairline)] rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)]">
          {filtered.map((c) => {
            const related = relatedMap.get(c.id) || [];
            const relOpen = !!expandedRelated[c.id];
            return (
              <div key={c.id} id={`claim-${c.id}`} className={`p-3.5 text-xs space-y-2 transition-colors ${highlightedId === c.id ? "bg-[var(--oculus-dim)]" : ""}`}>
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5 flex-wrap min-w-0">
                    <button
                      type="button"
                      onClick={() => setProjectFilter((cur) => (cur === c.scope ? "" : c.scope))}
                      title={projectFilter === c.scope ? "Click to clear scope filter" : `Filter by ${c.scope}`}
                      className="tabular-nums text-xs px-1.5 py-0.5 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--oculus)] hover:border-[var(--oculus)]/60 transition-colors cursor-pointer"
                    >
                      {c.scope.replace(/^project:/, "")}
                    </button>
                    <span className="tabular-nums text-xs px-1.5 py-0.5 rounded-[2px] bg-[var(--stone-2)] text-[var(--ink-secondary)]">{c.layer}</span>
                    {c.score ? <span className="tabular-nums text-xs text-[var(--ink-muted)]">{c.score.toFixed(2)}</span> : null}
                  </div>
                  <button type="button" onClick={() => handlePrune(c.id)} title="Remove note" className="p-1 rounded-[2px] text-[var(--ink-muted)] hover:text-[var(--crimson)] cursor-pointer">
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
                <p className="text-[var(--ink-primary)]/90 leading-relaxed">{sanitizeHumanText(c.statement)}</p>
                {(c.author || c.model || (c.about && c.about.length > 0)) && (
                  <p className="text-xs tabular-nums text-[var(--ink-muted)]">
                    {[c.author && `by ${c.author}`, c.model, c.about && c.about.length > 0 && `for ${c.about.join(", ")}`].filter(Boolean).join(" · ")}
                  </p>
                )}
                {related.length > 0 && (
                  <div className="pt-0.5">
                    <button type="button" onClick={() => setExpandedRelated((p) => ({ ...p, [c.id]: !p[c.id] }))} className="inline-flex items-center gap-1 text-xs tabular-nums text-[var(--ink-secondary)] hover:text-[var(--oculus)] transition-colors cursor-pointer">
                      {relOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                      <span>Related ({related.length})</span>
                    </button>
                    {relOpen && (
                      <div className="mt-2 pl-3 border-l border-[var(--hairline-strong)] space-y-1.5">
                        {related.map((rc) => (
                          <button
                            key={rc.id}
                            type="button"
                            onClick={() => {
                              setProjectFilter("");
                              setLayerFilter("all");
                              setHighlightedId(rc.id);
                              window.setTimeout(() => document.getElementById(`claim-${rc.id}`)?.scrollIntoView({ behavior: "smooth", block: "nearest" }), 40);
                            }}
                            className="w-full text-left rounded-[2px] px-2.5 py-1.5 bg-[var(--stone-1)] border border-[var(--hairline)] hover:border-[var(--oculus)]/60 transition-colors cursor-pointer"
                          >
                            <div className="flex items-center gap-1.5 tabular-nums text-xs text-[var(--ink-secondary)]">
                              <span className="text-[var(--oculus)]">{rc.scope.replace(/^project:/, "")}</span>
                              <span>{rc.layer}</span>
                            </div>
                            <p className="text-xs text-[var(--ink-primary)]/85 line-clamp-2 mt-0.5">{sanitizeHumanText(rc.statement)}</p>
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </SlideDrawer>
  );
}
