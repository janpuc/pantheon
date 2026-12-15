import React, { useEffect, useMemo, useRef, useState } from "react";
import { Award, ChevronDown, ChevronRight, SlidersHorizontal } from "lucide-react";
import { apiFetch, formatApiError, ModelPolicyView, Project, ScoreboardResponse, Tank } from "./api";
import {
  buildGroupedModelOptions,
  Button,
  formatTTFT,
  OculusBeam,
  SegmentedTabs,
  Select,
  shortModelName,
  SlideDrawer,
  Switch,
} from "./ui";

interface PolicyDrawerProps {
  open: boolean;
  onClose: () => void;
  projects: Project[];
  availableModels: string[];
  tanks?: Tank[];
  initialProject?: string;
  onChanged: () => void;
  closeOnEscape?: boolean;
}

export function PolicyDrawer({
  open,
  onClose,
  projects,
  availableModels,
  tanks,
  initialProject,
  onChanged,
  closeOnEscape = true,
}: PolicyDrawerProps) {
  const [tab, setTab] = useState<"policy" | "scoreboard">("policy");
  const [scopeProject, setScopeProject] = useState(initialProject || "");
  const [policies, setPolicies] = useState<ModelPolicyView[]>([]);
  const [scoreboard, setScoreboard] = useState<ScoreboardResponse | null>(null);
  const [harvestEnabled, setHarvestEnabled] = useState(false);
  const [harvestBusy, setHarvestBusy] = useState(false);
  const [savingRole, setSavingRole] = useState("");
  const [loading, setLoading] = useState(false);
  const [notice, setNotice] = useState("");
  const [noticeDetail, setNoticeDetail] = useState("");
  const [noticeTone, setNoticeTone] = useState<"info" | "error">("info");
  const [expandedFallbacks, setExpandedFallbacks] = useState<Record<string, boolean>>({});
  const prevOpenRef = useRef(false);

  const scopeOptions = useMemo(
    () => [
      { value: "", label: "global defaults", title: "Global defaults" },
      ...projects.map((p) => ({
        value: p.id,
        label: `project:${p.id}`,
        sublabel: p.name !== p.id ? p.name : undefined,
        title: `${p.id} (${p.name})`,
      })),
    ],
    [projects]
  );

  const modelOptions = useMemo(
    () => buildGroupedModelOptions(availableModels, tanks),
    [availableModels, tanks]
  );

  async function load(targetScope = scopeProject) {
    setLoading(true);
    try {
      const q = targetScope ? `?project_id=${encodeURIComponent(targetScope)}` : "";
      const [polRes, sbRes, harvestRes] = await Promise.all([
        apiFetch<{ policies: ModelPolicyView[] }>(`/api/v1/policy${q}`),
        apiFetch<ScoreboardResponse>("/api/v1/scoreboard"),
        apiFetch<{ policy?: { enabled?: boolean } }>("/api/v1/superpowers/harvest").catch(() => null),
      ]);
      setPolicies(polRes.policies || []);
      setScoreboard(sbRes);
      setHarvestEnabled(Boolean(harvestRes?.policy?.enabled));
      setNotice("");
      setNoticeDetail("");
      setNoticeTone("info");
    } catch (err) {
      const parsed = formatApiError(err, "Failed to load model policy");
      setNoticeTone("error");
      setNotice(`Failed to load model policy: ${parsed.message}`);
      setNoticeDetail(parsed.detail || "");
    } finally {
      setLoading(false);
    }
  }

  async function handleToggleHarvest(enabled: boolean) {
    setHarvestBusy(true);
    setNotice("");
    setNoticeTone("info");
    try {
      await apiFetch("/api/v1/superpowers/harvest", {
        method: "PUT",
        body: JSON.stringify({ enabled, min_remaining_pct: 40, window_before_reset_min: 45 }),
      });
      setHarvestEnabled(enabled);
      setNoticeTone("info");
      setNotice(enabled ? "Enabled opt-in spare-quota harvesting." : "Disabled spare-quota harvesting.");
    } catch (err) {
      const parsed = formatApiError(err, "Harvest update failed");
      setNoticeTone("error");
      setNotice(`Harvest update failed: ${parsed.message}`);
      setNoticeDetail(parsed.detail || "");
    } finally {
      setHarvestBusy(false);
    }
  }

  async function handleRunHarvestCheck() {
    setHarvestBusy(true);
    setNotice("");
    setNoticeTone("info");
    try {
      const res = await apiFetch<{ actions?: Array<{ summary?: string; action?: string }> }>(
        "/api/v1/superpowers/harvest/run",
        { method: "POST", body: JSON.stringify({}) }
      );
      const count = res.actions?.length || 0;
      setNoticeTone("info");
      setNotice(count > 0 ? `Harvest ran ${count} maintenance action(s).` : "Harvest check complete: no expiring pools.");
    } catch (err) {
      const parsed = formatApiError(err, "Harvest check failed");
      setNoticeTone("error");
      setNotice(`Harvest check failed: ${parsed.message}`);
      setNoticeDetail(parsed.detail || "");
    } finally {
      setHarvestBusy(false);
    }
  }

  useEffect(() => {
    const justOpened = open && !prevOpenRef.current;
    prevOpenRef.current = open;
    if (!open) return;
    if (justOpened) {
      const nextScope = initialProject || "";
      setNotice("");
      setNoticeTone("info");
      if (nextScope !== scopeProject) {
        setScopeProject(nextScope);
        return;
      }
      void load(nextScope);
      return;
    }
    void load(scopeProject);
  }, [open, scopeProject, initialProject]);

  async function handleUpdatePolicy(pol: ModelPolicyView, primary: string, enabled: boolean) {
    setSavingRole(pol.role);
    setNotice("");
    setNoticeTone("info");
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
      setNoticeTone("info");
      setNotice(`Saved ${pol.role} policy`);
    } catch (err) {
      const parsed = formatApiError(err, `Failed to save ${pol.role} policy`);
      setNoticeTone("error");
      setNotice(`Failed to save ${pol.role} policy: ${parsed.message}`);
      setNoticeDetail(parsed.detail || "");
    } finally {
      setSavingRole("");
    }
  }

  async function handleResetOverride(role: string) {
    if (!scopeProject) return;
    setSavingRole(role);
    setNotice("");
    setNoticeTone("info");
    try {
      await apiFetch(`/api/v1/policy?scope=${encodeURIComponent("project:" + scopeProject)}&role=${encodeURIComponent(role)}`, {
        method: "DELETE",
      });
      await load();
      onChanged();
      setNoticeTone("info");
      setNotice(`Reset ${role} override to global default`);
    } catch (err) {
      const parsed = formatApiError(err, `Failed to reset ${role} override`);
      setNoticeTone("error");
      setNotice(`Failed to reset ${role} override: ${parsed.message}`);
      setNoticeDetail(parsed.detail || "");
    } finally {
      setSavingRole("");
    }
  }

  return (
    <SlideDrawer
      open={open}
      onClose={onClose}
      closeOnEscape={closeOnEscape}
      loading={loading || harvestBusy || Boolean(savingRole)}
      loadingTone="oculus"
      headerLeft={
        <SegmentedTabs
          value={tab}
          onChange={setTab}
          options={[
            { value: "policy", label: "Model Policy", icon: <SlidersHorizontal className="w-3.5 h-3.5" /> },
            { value: "scoreboard", label: "Scoreboard", icon: <Award className="w-3.5 h-3.5" /> },
          ]}
        />
      }
    >
      {notice && (
        <div
          className={`border-l-2 bg-[var(--stone-0)] px-3 py-2 text-xs font-mono space-y-1.5 ${
            noticeTone === "error"
              ? "border-[var(--crimson)] text-[var(--crimson)]"
              : "border-[var(--oculus)] text-[var(--oculus)]"
          }`}
        >
          <div className="flex items-center justify-between gap-2">
            <span>{notice}</span>
            {noticeTone === "error" && (
              <button
                type="button"
                onClick={() => void load(scopeProject)}
                className="shrink-0 underline underline-offset-2 text-[11px] hover:opacity-80 cursor-pointer"
              >
                Retry
              </button>
            )}
          </div>
          {noticeTone === "error" && noticeDetail && (
            <details className="text-[11px] text-[var(--ink-secondary)]">
              <summary className="cursor-pointer select-none hover:text-[var(--ink-primary)]">
                Technical details
              </summary>
              <pre className="mt-1.5 max-h-36 overflow-auto bg-[var(--stone-1)] border border-[var(--hairline)] p-2 whitespace-pre-wrap break-all">
                {noticeDetail}
              </pre>
            </details>
          )}
        </div>
      )}

      {tab === "policy" ? (
        <>
          <div className="flex items-center justify-between gap-3">
            <span className="text-xs font-medium text-[var(--ink-secondary)]">Policy scope</span>
            <Select
              value={scopeProject}
              onChange={setScopeProject}
              options={scopeOptions}
              align="right"
              size="sm"
              className="w-52"
              ariaLabel="Policy scope"
            />
          </div>

          <div className="divide-y divide-[var(--hairline)] border border-[var(--hairline)] bg-[var(--stone-0)]">
            {loading && policies.length === 0 ? (
              <OculusBeam variant="shaft" tone="oculus" label="Loading model policy" />
            ) : policies.map((pol) => {
              const fbOpen = !!expandedFallbacks[pol.role];
              const fbCount = pol.fallbacks?.length || 0;
              return (
                <div key={pol.role} className="p-4 space-y-2.5 text-xs">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2.5">
                      <span className="font-mono font-semibold text-[var(--oculus)]">{pol.role}</span>
                      {pol.is_override && (
                        <span className="text-[10px] font-mono px-1.5 py-0.5 rounded-[2px] bg-[var(--amber)]/10 border border-[var(--amber)]/35 text-[var(--amber)]">
                          override
                        </span>
                      )}
                      {pol.role === "review" && (
                        <Switch
                          checked={pol.enabled}
                          disabled={savingRole === pol.role}
                          onChange={(checked) => void handleUpdatePolicy(pol, pol.primary_model, checked)}
                          label={pol.enabled ? "enabled" : "opt-in only"}
                        />
                      )}
                    </div>
                    {pol.is_override && scopeProject && (
                      <Button
                        variant="ghost"
                        size="sm"
                        onClick={() => void handleResetOverride(pol.role)}
                        className="h-7 px-2 text-[11px] font-mono hover:text-[var(--crimson)]"
                      >
                        Reset
                      </Button>
                    )}
                  </div>

                  <p className="text-[11px] text-[var(--ink-secondary)] leading-relaxed">{pol.description}</p>

                  <div className="flex items-center gap-2.5">
                    <span className="text-[11px] text-[var(--ink-secondary)] shrink-0">Primary</span>
                    <Select
                      value={pol.primary_model}
                      disabled={savingRole === pol.role}
                      onChange={(val) => void handleUpdatePolicy(pol, val, pol.enabled)}
                      options={modelOptions}
                      size="sm"
                      className="flex-1 min-w-0"
                      ariaLabel={`${pol.role} primary model`}
                    />
                  </div>

                  {fbCount > 0 && (
                    <div className="pt-0.5">
                      {fbCount <= 2 ? (
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-[10px] font-mono text-[var(--ink-muted)]">Fallbacks</span>
                          {pol.fallbacks.map((fb) => (
                            <span
                              key={fb}
                              title={fb}
                              className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--ink-secondary)]"
                            >
                              {shortModelName(fb)}
                            </span>
                          ))}
                        </div>
                      ) : (
                        <div>
                          <button
                            type="button"
                            onClick={() =>
                              setExpandedFallbacks((prev) => ({ ...prev, [pol.role]: !prev[pol.role] }))
                            }
                            className="inline-flex items-center gap-1 text-[11px] font-mono text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] transition-colors cursor-pointer"
                          >
                            {fbOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                            <span>Fallbacks ({fbCount})</span>
                          </button>
                          {fbOpen && (
                            <div className="mt-2 flex flex-wrap gap-1.5">
                              {pol.fallbacks.map((fb, idx) => (
                                <span
                                  key={fb}
                                  title={fb}
                                  className="inline-flex items-center gap-1 font-mono text-[10px] px-2 py-0.5 rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--ink-secondary)]"
                                >
                                  <span className="text-[var(--ink-muted)]">{idx + 1}.</span>
                                  <span>{shortModelName(fb)}</span>
                                </span>
                              ))}
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>

          <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-4 space-y-2.5 text-xs">
            <div className="flex items-center justify-between gap-2">
              <span className="font-medium text-[var(--ink-primary)]">Spare-Quota Harvesting</span>
              <Switch
                checked={harvestEnabled}
                disabled={harvestBusy}
                onChange={(checked) => void handleToggleHarvest(checked)}
                label={harvestEnabled ? "enabled" : "off"}
              />
            </div>
            <p className="text-[11px] text-[var(--ink-secondary)] leading-relaxed">
              Use expiring subscription quota near reset for background memory compaction without touching chat headroom.
            </p>
            <Button variant="secondary" size="sm" loading={harvestBusy} onClick={() => void handleRunHarvestCheck()}>
              Run Harvest Check
            </Button>
          </div>
        </>
      ) : (
        <div className="space-y-4">
          {scoreboard && (
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs">
              <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5">
                <div className="text-[11px] text-[var(--ink-secondary)]">Actual Spend</div>
                <div className="text-sm font-mono font-semibold tabular-nums mt-1 text-[var(--ink-primary)]">
                  ${scoreboard.totals.actual_spend_usd.toFixed(4)}
                </div>
              </div>
              <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5">
                <div className="text-[11px] text-[var(--ink-secondary)]">List Value</div>
                <div className="text-sm font-mono font-semibold tabular-nums mt-1 text-[var(--ink-primary)]">
                  ${scoreboard.totals.list_value_usd.toFixed(4)}
                </div>
              </div>
              <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5">
                <div className="text-[11px] text-[var(--ink-secondary)]">Sub Savings</div>
                <div className="text-sm font-mono font-semibold tabular-nums mt-1 text-[var(--ink-primary)]">
                  ${scoreboard.totals.savings_usd.toFixed(4)}
                </div>
              </div>
            </div>
          )}

          {!scoreboard || scoreboard.rows.length === 0 ? (
            <p className="text-xs text-[var(--ink-secondary)] font-mono">No runs or turns recorded yet.</p>
          ) : (
            <div className="overflow-x-auto border border-[var(--hairline)]">
              <table className="w-full text-left text-[11px] font-mono">
                <thead className="bg-[var(--stone-0)] text-[var(--ink-secondary)] border-b border-[var(--hairline)]">
                  <tr>
                    <th className="px-3 py-2.5 font-medium">Role</th>
                    <th className="px-3 py-2.5 font-medium">Model</th>
                    <th className="px-2.5 py-2.5 font-medium text-right">Runs</th>
                    <th className="px-2.5 py-2.5 font-medium text-right">Pass</th>
                    <th className="px-2.5 py-2.5 font-medium text-right">Steps</th>
                    <th className="px-2.5 py-2.5 font-medium text-right">tok/s</th>
                    <th className="px-2.5 py-2.5 font-medium text-right">TTFT</th>
                    <th className="px-2.5 py-2.5 font-medium text-right">Wins</th>
                    <th className="px-3 py-2.5 font-medium text-right">Spend</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--hairline)]">
                  {scoreboard.rows.map((r) => (
                    <tr key={`${r.role}:${r.model}`} className="hover:bg-[var(--stone-2)]/50 transition-colors">
                      <td className="px-3 py-2.5 text-[var(--oculus)]">{r.role}</td>
                      <td className="px-3 py-2.5 max-w-40 truncate text-[var(--ink-primary)]" title={r.model}>
                        {shortModelName(r.model)}
                      </td>
                      <td className="px-2.5 py-2.5 text-right">{r.runs}</td>
                      <td className="px-2.5 py-2.5 text-right">{r.runs > 0 ? `${Math.round(r.pass_rate)}%` : "-"}</td>
                      <td className="px-2.5 py-2.5 text-right">{r.runs > 0 ? r.avg_steps.toFixed(1) : "-"}</td>
                      <td className="px-2.5 py-2.5 text-right">{r.avg_tok_per_sec > 0 ? r.avg_tok_per_sec.toFixed(1) : "-"}</td>
                      <td className="px-2.5 py-2.5 text-right">{formatTTFT(r.avg_ttft_ms)}</td>
                      <td className="px-2.5 py-2.5 text-right">{r.compare_wins}</td>
                      <td className="px-3 py-2.5 text-right">
                        {r.actual_spend_usd > 0 ? `$${r.actual_spend_usd.toFixed(4)}` : "$0"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}
    </SlideDrawer>
  );
}
