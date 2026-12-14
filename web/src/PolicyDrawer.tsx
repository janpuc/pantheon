import React, { useEffect, useMemo, useState } from "react";
import { Award, Bell, ChevronDown, ChevronRight, SlidersHorizontal } from "lucide-react";
import { apiFetch, ModelPolicyView, Project, ScoreboardResponse, Tank, VAPIDInfo } from "./api";
import {
  buildGroupedModelOptions,
  Button,
  formatTTFT,
  SegmentedTabs,
  Select,
  shortModelName,
  SlideDrawer,
  Switch,
} from "./ui";

function urlBase64ToUint8Array(base64String: string): Uint8Array<ArrayBuffer> {
  const padding = "=".repeat((4 - (base64String.length % 4)) % 4);
  const base64 = (base64String + padding).replace(/-/g, "+").replace(/_/g, "/");
  const rawData = window.atob(base64);
  const buf = new ArrayBuffer(rawData.length);
  const outputArray = new Uint8Array(buf);
  for (let i = 0; i < rawData.length; ++i) {
    outputArray[i] = rawData.charCodeAt(i);
  }
  return outputArray;
}

interface PolicyDrawerProps {
  open: boolean;
  onClose: () => void;
  projects: Project[];
  availableModels: string[];
  tanks?: Tank[];
  initialProject?: string;
  onChanged: () => void;
}

export function PolicyDrawer({
  open,
  onClose,
  projects,
  availableModels,
  tanks,
  initialProject,
  onChanged,
}: PolicyDrawerProps) {
  const [tab, setTab] = useState<"policy" | "scoreboard">("policy");
  const [scopeProject, setScopeProject] = useState(initialProject || "");
  const [policies, setPolicies] = useState<ModelPolicyView[]>([]);
  const [scoreboard, setScoreboard] = useState<ScoreboardResponse | null>(null);
  const [vapid, setVapid] = useState<VAPIDInfo | null>(null);
  const [pushSubscribed, setPushSubscribed] = useState(false);
  const [pushBusy, setPushBusy] = useState(false);
  const [harvestEnabled, setHarvestEnabled] = useState(false);
  const [harvestBusy, setHarvestBusy] = useState(false);
  const [savingRole, setSavingRole] = useState("");
  const [notice, setNotice] = useState("");
  const [expandedFallbacks, setExpandedFallbacks] = useState<Record<string, boolean>>({});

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

  async function load() {
    const q = scopeProject ? `?project_id=${encodeURIComponent(scopeProject)}` : "";
    const [polRes, sbRes, vapidRes, harvestRes] = await Promise.all([
      apiFetch<{ policies: ModelPolicyView[] }>(`/api/v1/policy${q}`),
      apiFetch<ScoreboardResponse>("/api/v1/scoreboard"),
      apiFetch<VAPIDInfo>("/api/v1/push/vapid-public-key").catch(() => null),
      apiFetch<{ policy?: { enabled?: boolean } }>("/api/v1/superpowers/harvest").catch(() => null),
    ]);
    setPolicies(polRes.policies || []);
    setScoreboard(sbRes);
    setVapid(vapidRes);
    setHarvestEnabled(Boolean(harvestRes?.policy?.enabled));
    if ("serviceWorker" in navigator && "PushManager" in window) {
      try {
        const reg = await navigator.serviceWorker.ready;
        const sub = await reg.pushManager.getSubscription();
        setPushSubscribed(!!sub);
      } catch {
        setPushSubscribed(false);
      }
    }
  }

  async function handleTogglePush() {
    if (!("serviceWorker" in navigator) || !("PushManager" in window)) {
      setNotice("Web Push requires HTTPS and Add to Home Screen on iOS.");
      return;
    }
    setPushBusy(true);
    setNotice("");
    try {
      const reg = await navigator.serviceWorker.ready;
      const existing = await reg.pushManager.getSubscription();
      if (existing) {
        await apiFetch(`/api/v1/push/subscribe?endpoint=${encodeURIComponent(existing.endpoint)}`, { method: "DELETE" });
        await existing.unsubscribe();
        setPushSubscribed(false);
        setNotice("Disabled Web Push on this device.");
      } else {
        if (!vapid?.public_key) {
          setNotice("Push notifications are not enabled on this server.");
          return;
        }
        const perm = await Notification.requestPermission();
        if (perm !== "granted") {
          setNotice("Notification permission was not granted.");
          return;
        }
        const sub = await reg.pushManager.subscribe({
          userVisibleOnly: true,
          applicationServerKey: urlBase64ToUint8Array(vapid.public_key),
        });
        await apiFetch("/api/v1/push/subscribe", {
          method: "POST",
          body: JSON.stringify(sub.toJSON()),
        });
        setPushSubscribed(true);
        setNotice("Enabled Web Push for this device.");
      }
      await load();
    } catch (err) {
      setNotice(`Web Push error: ${String(err)}`);
    } finally {
      setPushBusy(false);
    }
  }

  async function handleTestPush() {
    setPushBusy(true);
    setNotice("");
    try {
      await apiFetch("/api/v1/push/test", { method: "POST", body: JSON.stringify({}) });
      setNotice("Sent test notification.");
    } catch (err) {
      setNotice(`Test notification failed: ${String(err)}`);
    } finally {
      setPushBusy(false);
    }
  }

  async function handleToggleHarvest(enabled: boolean) {
    setHarvestBusy(true);
    setNotice("");
    try {
      await apiFetch("/api/v1/superpowers/harvest", {
        method: "PUT",
        body: JSON.stringify({ enabled, min_remaining_pct: 40, window_before_reset_min: 45 }),
      });
      setHarvestEnabled(enabled);
      setNotice(enabled ? "Enabled opt-in spare-quota harvesting." : "Disabled spare-quota harvesting.");
    } catch (err) {
      setNotice(`Harvest update failed: ${String(err)}`);
    } finally {
      setHarvestBusy(false);
    }
  }

  async function handleRunHarvestCheck() {
    setHarvestBusy(true);
    setNotice("");
    try {
      const res = await apiFetch<{ actions?: Array<{ summary?: string; action?: string }> }>(
        "/api/v1/superpowers/harvest/run",
        { method: "POST", body: JSON.stringify({}) }
      );
      const count = res.actions?.length || 0;
      setNotice(count > 0 ? `Harvest ran ${count} maintenance action(s).` : "Harvest check complete: no expiring pools.");
    } catch (err) {
      setNotice(`Harvest check failed: ${String(err)}`);
    } finally {
      setHarvestBusy(false);
    }
  }

  useEffect(() => {
    if (!open) return;
    void load();
  }, [open, scopeProject]);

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
    <SlideDrawer
      open={open}
      onClose={onClose}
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
      {notice && <div className="text-xs font-mono text-[#0891b2] dark:text-[#22d3ee]">{notice}</div>}

      {tab === "policy" ? (
        <>
          <div className="flex items-center justify-between gap-3">
            <span className="text-xs font-medium text-[var(--cr-muted)]">Policy scope</span>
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

          <div className="divide-y divide-[var(--cr-border)] rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)]">
            {policies.map((pol) => {
              const fbOpen = !!expandedFallbacks[pol.role];
              const fbCount = pol.fallbacks?.length || 0;
              return (
                <div key={pol.role} className="p-4 space-y-2.5 text-xs">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2.5">
                      <span className="font-mono font-semibold text-[#0891b2] dark:text-[#22d3ee]">{pol.role}</span>
                      {pol.is_override && (
                        <span className="text-[10px] font-mono px-1.5 py-0.5 rounded bg-amber-500/10 border border-amber-500/30 text-[#d97706] dark:text-[#f59e0b]">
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
                        className="h-7 px-2 text-[11px] font-mono hover:text-[#dc2626] dark:hover:text-[#ef4444]"
                      >
                        Reset
                      </Button>
                    )}
                  </div>

                  <p className="text-[11px] text-[var(--cr-muted)] leading-relaxed">{pol.description}</p>

                  <div className="flex items-center gap-2.5">
                    <span className="text-[11px] text-[var(--cr-muted)] shrink-0">Primary</span>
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
                          <span className="text-[10px] font-mono text-[var(--cr-muted)]">Fallbacks</span>
                          {pol.fallbacks.map((fb) => (
                            <span
                              key={fb}
                              title={fb}
                              className="font-mono text-[10px] px-1.5 py-0.5 rounded border border-[var(--cr-border)] bg-[var(--cr-surface)] text-[var(--cr-muted)]"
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
                            className="inline-flex items-center gap-1 text-[11px] font-mono text-[var(--cr-muted)] hover:text-[var(--cr-text)] transition cursor-pointer"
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
                                  className="inline-flex items-center gap-1 font-mono text-[10px] px-2 py-0.5 rounded border border-[var(--cr-border)] bg-[var(--cr-surface)] text-[var(--cr-muted)]"
                                >
                                  <span className="text-[var(--cr-muted)]/60">{idx + 1}.</span>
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

          {vapid && (
            <div className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-4 space-y-2.5 text-xs">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 font-medium">
                  <Bell className="w-3.5 h-3.5 text-[#0891b2] dark:text-[#22d3ee]" />
                  <span>Push Notifications</span>
                </div>
                {vapid.subscriptions > 0 && (
                  <span className="font-mono text-[10px] text-[var(--cr-muted)]">
                    {vapid.subscriptions} device{vapid.subscriptions === 1 ? "" : "s"}
                  </span>
                )}
              </div>
              <p className="text-[11px] text-[var(--cr-muted)]">
                Get notified on this device when a build needs your decision.
              </p>
              <div className="flex items-center gap-2 pt-0.5">
                <Button
                  variant={pushSubscribed ? "secondary" : "primary"}
                  disabled={pushBusy}
                  onClick={() => void handleTogglePush()}
                >
                  {pushSubscribed ? "Disable Push" : "Enable Push"}
                </Button>
                {vapid.subscriptions > 0 && (
                  <Button variant="secondary" disabled={pushBusy} onClick={() => void handleTestPush()}>
                    Test Push
                  </Button>
                )}
              </div>
            </div>
          )}

          <div className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] p-4 space-y-2.5 text-xs">
            <div className="flex items-center justify-between gap-2">
              <span className="font-medium">Spare-Quota Harvesting</span>
              <Switch
                checked={harvestEnabled}
                disabled={harvestBusy}
                onChange={(checked) => void handleToggleHarvest(checked)}
                label={harvestEnabled ? "enabled" : "off"}
              />
            </div>
            <p className="text-[11px] text-[var(--cr-muted)] leading-relaxed">
              Use expiring subscription quota near reset for background memory compaction without touching chat headroom.
            </p>
            <Button variant="secondary" size="sm" disabled={harvestBusy} onClick={() => void handleRunHarvestCheck()}>
              Run Harvest Check
            </Button>
          </div>
        </>
      ) : (
        <div className="space-y-4">
          {scoreboard && (
            <div className="grid grid-cols-3 gap-3 text-xs">
              <div className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] dark:bg-[#11141c] p-3.5">
                <div className="text-[11px] text-[var(--cr-muted)]">Actual Spend</div>
                <div className="text-sm font-mono font-semibold mt-1 text-[var(--cr-text)]">
                  ${scoreboard.totals.actual_spend_usd.toFixed(4)}
                </div>
              </div>
              <div className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] dark:bg-[#11141c] p-3.5">
                <div className="text-[11px] text-[var(--cr-muted)]">List Value</div>
                <div className="text-sm font-mono font-semibold mt-1 text-[var(--cr-text)]">
                  ${scoreboard.totals.list_value_usd.toFixed(4)}
                </div>
              </div>
              <div className="rounded-lg border border-[var(--cr-border)] bg-[var(--cr-bg)] dark:bg-[#11141c] p-3.5">
                <div className="text-[11px] text-[var(--cr-muted)]">Sub Savings</div>
                <div className="text-sm font-mono font-semibold mt-1 text-[var(--cr-text)]">
                  ${scoreboard.totals.savings_usd.toFixed(4)}
                </div>
              </div>
            </div>
          )}

          {!scoreboard || scoreboard.rows.length === 0 ? (
            <p className="text-xs text-[var(--cr-muted)] font-mono">No runs or turns recorded yet.</p>
          ) : (
            <div className="overflow-x-auto rounded-lg border border-[var(--cr-border)]">
              <table className="w-full text-left text-[11px] font-mono">
                <thead className="bg-[var(--cr-bg)] text-[var(--cr-muted)] border-b border-[var(--cr-border)]">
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
                <tbody className="divide-y divide-[var(--cr-border)]">
                  {scoreboard.rows.map((r) => (
                    <tr key={`${r.role}:${r.model}`} className="hover:bg-[var(--cr-elevated)]/50 transition-colors">
                      <td className="px-3 py-2.5 text-[#0891b2] dark:text-[#22d3ee]">{r.role}</td>
                      <td className="px-3 py-2.5 max-w-40 truncate text-[var(--cr-text)]" title={r.model}>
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
