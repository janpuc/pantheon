import React, { useEffect, useState } from "react";
import { Award, SlidersHorizontal, X } from "lucide-react";
import { apiFetch, ModelPolicyView, Project, ScoreboardResponse } from "./api";

interface PolicyDrawerProps {
  open: boolean;
  onClose: () => void;
  projects: Project[];
  availableModels: string[];
  initialProject?: string;
  onChanged: () => void;
}

export function PolicyDrawer({ open, onClose, projects, availableModels, initialProject, onChanged }: PolicyDrawerProps) {
  const [tab, setTab] = useState<"policy" | "scoreboard">("policy");
  const [scopeProject, setScopeProject] = useState(initialProject || "");
  const [policies, setPolicies] = useState<ModelPolicyView[]>([]);
  const [scoreboard, setScoreboard] = useState<ScoreboardResponse | null>(null);
  const [savingRole, setSavingRole] = useState("");
  const [notice, setNotice] = useState("");

  async function load() {
    const q = scopeProject ? `?project_id=${encodeURIComponent(scopeProject)}` : "";
    const [polRes, sbRes] = await Promise.all([
      apiFetch<{ policies: ModelPolicyView[] }>(`/api/v1/policy${q}`),
      apiFetch<ScoreboardResponse>("/api/v1/scoreboard"),
    ]);
    setPolicies(polRes.policies || []);
    setScoreboard(sbRes);
  }

  useEffect(() => {
    if (!open) return;
    void load();
  }, [open, scopeProject]);

  if (!open) return null;

  async function handleUpdatePolicy(pol: ModelPolicyView, primary: string, enabled: boolean) {
    setSavingRole(pol.role);
    setNotice("");
    try {
      await apiFetch("/api/v1/policy", {
        method: "PUT",
        body: JSON.stringify({
          scope: scopeProject ? `project:${scopeProject}` : "global",
          role: pol.role,
          primary_model: primary,
          fallbacks: pol.fallbacks,
          enabled,
        }),
      });
      await load();
      onChanged();
      setNotice(`Saved ${pol.role} policy`);
    } finally {
      setSavingRole("");
    }
  }

  async function handleResetOverride(role: string) {
    if (!scopeProject) return;
    setSavingRole(role);
    try {
      await apiFetch(`/api/v1/policy?scope=${encodeURIComponent("project:" + scopeProject)}&role=${encodeURIComponent(role)}`, {
        method: "DELETE",
      });
      await load();
      onChanged();
      setNotice(`Reset ${role} override to global default`);
    } finally {
      setSavingRole("");
    }
  }

  return (
    <div onClick={onClose} className="fixed inset-0 z-50 bg-black/45 backdrop-blur-xs flex justify-end">
      <div
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl bg-white dark:bg-[#13161b] h-full border-l border-zinc-200 dark:border-zinc-800 flex flex-col overflow-hidden"
      >
        <div className="px-5 py-3.5 border-b border-zinc-200 dark:border-zinc-800 flex items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <button
              onClick={() => setTab("policy")}
              className={`inline-flex items-center gap-1.5 text-xs font-medium px-3 py-1.5 rounded-lg cursor-pointer ${
                tab === "policy"
                  ? "bg-zinc-900 dark:bg-zinc-100 text-white dark:text-zinc-950"
                  : "text-zinc-500 hover:bg-zinc-100 dark:hover:bg-zinc-800"
              }`}
            >
              <SlidersHorizontal className="w-3.5 h-3.5" /> 5-Role Policy
            </button>
            <button
              onClick={() => setTab("scoreboard")}
              className={`inline-flex items-center gap-1.5 text-xs font-medium px-3 py-1.5 rounded-lg cursor-pointer ${
                tab === "scoreboard"
                  ? "bg-zinc-900 dark:bg-zinc-100 text-white dark:text-zinc-950"
                  : "text-zinc-500 hover:bg-zinc-100 dark:hover:bg-zinc-800"
              }`}
            >
              <Award className="w-3.5 h-3.5" /> Scoreboard
            </button>
          </div>
          <button onClick={onClose} className="p-1 text-zinc-400 hover:text-zinc-700 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="flex-1 overflow-y-auto p-5 space-y-4">
          {notice && <div className="text-xs font-mono text-emerald-600 dark:text-emerald-400">{notice}</div>}

          {tab === "policy" ? (
            <>
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs text-zinc-500">Scope (global defaults or per-project override):</span>
                <select
                  value={scopeProject}
                  onChange={(e) => setScopeProject(e.target.value)}
                  className="text-xs font-mono rounded-lg border border-zinc-200 dark:border-zinc-800 bg-stone-50 dark:bg-[#0d0f12] px-2.5 py-1.5"
                >
                  <option value="">global defaults</option>
                  {projects.map((p) => (
                    <option key={p.id} value={p.id}>
                      project:{p.id}
                    </option>
                  ))}
                </select>
              </div>

              <div className="space-y-3">
                {policies.map((pol) => (
                  <div
                    key={pol.role}
                    className="rounded-xl border border-zinc-200/80 dark:border-zinc-800 p-3.5 space-y-2 text-xs"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-2">
                        <span className="font-mono font-semibold uppercase text-blue-600 dark:text-blue-400">{pol.role}</span>
                        {pol.is_override && (
                          <span className="text-[10px] font-mono px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-600 dark:text-amber-400">
                            project override
                          </span>
                        )}
                        {pol.role === "review" && (
                          <label className="inline-flex items-center gap-1.5 text-[11px] font-mono text-zinc-500 cursor-pointer">
                            <input
                              type="checkbox"
                              checked={pol.enabled}
                              disabled={savingRole === pol.role}
                              onChange={(e) => void handleUpdatePolicy(pol, pol.primary_model, e.target.checked)}
                            />
                            {pol.enabled ? "enabled" : "opt-in only (OFF)"}
                          </label>
                        )}
                      </div>
                      {pol.is_override && scopeProject && (
                        <button
                          onClick={() => void handleResetOverride(pol.role)}
                          className="text-[11px] font-mono text-zinc-500 hover:text-red-500 cursor-pointer"
                        >
                          Reset to global
                        </button>
                      )}
                    </div>
                    <p className="text-[11px] text-zinc-500">{pol.description}</p>
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-[10px] text-zinc-400 shrink-0">Primary:</span>
                      <select
                        value={pol.primary_model}
                        disabled={savingRole === pol.role}
                        onChange={(e) => void handleUpdatePolicy(pol, e.target.value, pol.enabled)}
                        className="flex-1 text-xs font-mono rounded-lg border border-zinc-200 dark:border-zinc-800 bg-stone-50 dark:bg-[#0d0f12] px-2.5 py-1.5"
                      >
                        {!availableModels.includes(pol.primary_model) && (
                          <option value={pol.primary_model}>{pol.primary_model}</option>
                        )}
                        {availableModels.map((m) => (
                          <option key={m} value={m}>
                            {m}
                          </option>
                        ))}
                      </select>
                    </div>
                    {pol.fallbacks.length > 0 && (
                      <div className="font-mono text-[10px] text-zinc-400 truncate">
                        Fallbacks: {pol.fallbacks.join(" -> ")}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </>
          ) : (
            <div className="space-y-4">
              {scoreboard && (
                <div className="grid grid-cols-3 gap-2.5 text-xs">
                  <div className="rounded-xl border border-zinc-200/80 dark:border-zinc-800 p-3">
                    <div className="text-[10px] font-mono uppercase text-zinc-400">Actual Spend</div>
                    <div className="text-sm font-mono font-semibold mt-0.5">
                      ${scoreboard.totals.actual_spend_usd.toFixed(4)}
                    </div>
                  </div>
                  <div className="rounded-xl border border-zinc-200/80 dark:border-zinc-800 p-3">
                    <div className="text-[10px] font-mono uppercase text-zinc-400">List Value</div>
                    <div className="text-sm font-mono font-semibold mt-0.5">
                      ${scoreboard.totals.list_value_usd.toFixed(4)}
                    </div>
                  </div>
                  <div className="rounded-xl border border-emerald-500/25 bg-emerald-500/5 p-3">
                    <div className="text-[10px] font-mono uppercase text-emerald-600 dark:text-emerald-400">Sub Savings</div>
                    <div className="text-sm font-mono font-semibold text-emerald-600 dark:text-emerald-400 mt-0.5">
                      ${scoreboard.totals.savings_usd.toFixed(4)}
                    </div>
                  </div>
                </div>
              )}

              {!scoreboard || scoreboard.rows.length === 0 ? (
                <p className="text-xs text-zinc-500 font-mono">No runs or turns recorded on the scoreboard yet.</p>
              ) : (
                <div className="overflow-x-auto rounded-xl border border-zinc-200/80 dark:border-zinc-800">
                  <table className="w-full text-left text-[11px] font-mono">
                    <thead className="bg-stone-50 dark:bg-[#0d0f12] text-zinc-500 border-b border-zinc-200/80 dark:border-zinc-800">
                      <tr>
                        <th className="px-2.5 py-2">Role</th>
                        <th className="px-2.5 py-2">Model</th>
                        <th className="px-2 py-2 text-right">Runs</th>
                        <th className="px-2 py-2 text-right">Pass</th>
                        <th className="px-2 py-2 text-right">Steps</th>
                        <th className="px-2 py-2 text-right">tok/s</th>
                        <th className="px-2 py-2 text-right">TTFT</th>
                        <th className="px-2 py-2 text-right">Wins</th>
                        <th className="px-2 py-2 text-right">Spend</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-zinc-200/60 dark:divide-zinc-800/80">
                      {scoreboard.rows.map((r) => (
                        <tr key={`${r.role}:${r.model}`}>
                          <td className="px-2.5 py-2 uppercase text-blue-600 dark:text-blue-400">{r.role}</td>
                          <td className="px-2.5 py-2 max-w-44 truncate">{r.model}</td>
                          <td className="px-2 py-2 text-right">{r.runs}</td>
                          <td className="px-2 py-2 text-right">{r.runs > 0 ? `${Math.round(r.pass_rate)}%` : "-"}</td>
                          <td className="px-2 py-2 text-right">{r.runs > 0 ? r.avg_steps.toFixed(1) : "-"}</td>
                          <td className="px-2 py-2 text-right">{r.avg_tok_per_sec > 0 ? r.avg_tok_per_sec.toFixed(1) : "-"}</td>
                          <td className="px-2 py-2 text-right">{r.avg_ttft_ms > 0 ? `${Math.round(r.avg_ttft_ms)}ms` : "-"}</td>
                          <td className="px-2 py-2 text-right">{r.compare_wins}</td>
                          <td className="px-2 py-2 text-right">
                            {r.actual_spend_usd > 0 ? `$${r.actual_spend_usd.toFixed(4)}` : `$0`}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
