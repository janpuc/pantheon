import React, { useEffect, useState } from "react";
import { Award, Bell, SlidersHorizontal, X } from "lucide-react";
import { apiFetch, ModelPolicyView, Project, ScoreboardResponse, VAPIDInfo } from "./api";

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
  initialProject?: string;
  onChanged: () => void;
}

export function PolicyDrawer({ open, onClose, projects, availableModels, initialProject, onChanged }: PolicyDrawerProps) {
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
        setNotice("Disabled native Web Push on this device.");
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
        setNotice("Enabled native Web Push for this device.");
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
    <div onClick={onClose} className="cr-backdrop fixed inset-0 z-50 bg-black/55 flex items-end md:items-stretch md:justify-end">
      <div
        onClick={(e) => e.stopPropagation()}
        className="cr-sheet cr-safe-bottom w-full max-h-[88dvh] md:max-h-none md:max-w-2xl md:h-full bg-[var(--cr-surface)] border-t md:border-t-0 md:border-l border-[var(--cr-border)] flex flex-col overflow-hidden"
      >
        <div className="md:hidden flex justify-center pt-2 pb-1">
          <div className="w-10 h-1 bg-[var(--cr-border)]" />
        </div>
        <div className="px-5 py-3.5 border-b border-[var(--cr-border)] flex items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <button
              onClick={() => setTab("policy")}
              className={`inline-flex items-center gap-1.5 text-xs font-medium px-3 py-1.5 cursor-pointer ${
                tab === "policy"
                  ? "bg-[#0891b2] dark:bg-[#22d3ee] text-white dark:text-[#061318] cr-chamfer font-semibold"
                  : "text-[var(--cr-muted)] hover:bg-[var(--cr-elevated)]"
              }`}
            >
              <SlidersHorizontal className="w-3.5 h-3.5" /> Model Policy
            </button>
            <button
              onClick={() => setTab("scoreboard")}
              className={`inline-flex items-center gap-1.5 text-xs font-medium px-3 py-1.5 cursor-pointer ${
                tab === "scoreboard"
                  ? "bg-[#0891b2] dark:bg-[#22d3ee] text-white dark:text-[#061318] cr-chamfer font-semibold"
                  : "text-[var(--cr-muted)] hover:bg-[var(--cr-elevated)]"
              }`}
            >
              <Award className="w-3.5 h-3.5" /> Scoreboard
            </button>
          </div>
          <button onClick={onClose} className="p-1 text-[var(--cr-muted)] hover:text-[var(--cr-text)] cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="flex-1 overflow-y-auto p-5 space-y-4">
          {notice && <div className="text-xs font-mono text-[#0891b2] dark:text-[#22d3ee]">{notice}</div>}

          {tab === "policy" ? (
            <>
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs text-[var(--cr-muted)]">Scope:</span>
                <select
                  value={scopeProject}
                  onChange={(e) => setScopeProject(e.target.value)}
                  className="text-xs font-mono border border-[var(--cr-border)] bg-[var(--cr-bg)] px-2.5 py-1.5"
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
                    className="border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3.5 space-y-2 text-xs"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-2">
                        <span className="font-mono font-semibold text-[#0891b2] dark:text-[#22d3ee]">{pol.role}</span>
                        {pol.is_override && (
                          <span className="text-[10px] font-mono px-1.5 py-0.5 border border-amber-500/35 bg-amber-500/10 text-[#d97706] dark:text-[#f59e0b]">
                            override
                          </span>
                        )}
                        {pol.role === "review" && (
                          <label className="inline-flex items-center gap-1.5 text-[11px] font-mono text-[var(--cr-muted)] cursor-pointer">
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
                          className="text-[11px] font-mono text-[var(--cr-muted)] hover:text-[#dc2626] dark:hover:text-[#ef4444] cursor-pointer"
                        >
                          Reset to global
                        </button>
                      )}
                    </div>
                    <p className="text-[11px] text-[var(--cr-muted)]">{pol.description}</p>
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-[10px] text-[var(--cr-muted)] shrink-0">Primary:</span>
                      <select
                        value={pol.primary_model}
                        disabled={savingRole === pol.role}
                        onChange={(e) => void handleUpdatePolicy(pol, e.target.value, pol.enabled)}
                        className="flex-1 text-xs font-mono border border-[var(--cr-border)] bg-[var(--cr-surface)] px-2.5 py-1.5"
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
                      <div className="font-mono text-[10px] text-[var(--cr-muted)] truncate">
                        Fallbacks: {pol.fallbacks.join(" -> ")}
                      </div>
                    )}
                  </div>
                ))}
              </div>

              {vapid && (
                <div className="border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3.5 space-y-2 text-xs">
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
                    <button
                      disabled={pushBusy}
                      onClick={() => void handleTogglePush()}
                      className={`min-h-[40px] px-3.5 py-2 text-xs font-medium cursor-pointer disabled:opacity-50 ${
                        pushSubscribed
                          ? "border border-[var(--cr-border)] hover:bg-[var(--cr-elevated)]"
                          : "bg-[#0891b2] dark:bg-[#22d3ee] text-white dark:text-[#061318] cr-chamfer font-semibold"
                      }`}
                    >
                      {pushSubscribed ? "Disable Push" : "Enable Push"}
                    </button>
                    {vapid.subscriptions > 0 && (
                      <button
                        disabled={pushBusy}
                        onClick={() => void handleTestPush()}
                        className="min-h-[40px] px-3 py-2 text-xs font-mono border border-[var(--cr-border)] hover:bg-[var(--cr-elevated)] cursor-pointer disabled:opacity-50"
                      >
                        Test Push
                      </button>
                    )}
                  </div>
                </div>
              )}

              <div className="border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3.5 space-y-2 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-medium">Spare-Quota Harvesting</span>
                  <label className="inline-flex items-center gap-2 font-mono text-[11px] text-[var(--cr-muted)] cursor-pointer">
                    <input
                      type="checkbox"
                      checked={harvestEnabled}
                      disabled={harvestBusy}
                      onChange={(e) => void handleToggleHarvest(e.target.checked)}
                    />
                    {harvestEnabled ? "enabled" : "off (opt-in)"}
                  </label>
                </div>
                <p className="text-[11px] text-[var(--cr-muted)]">
                  Use expiring subscription quota near reset for background memory compaction without touching chat headroom.
                </p>
                <button
                  type="button"
                  disabled={harvestBusy}
                  onClick={() => void handleRunHarvestCheck()}
                  className="min-h-[36px] px-3 py-1.5 text-xs font-mono border border-[var(--cr-border)] hover:bg-[var(--cr-elevated)] cursor-pointer disabled:opacity-50"
                >
                  Run Harvest Check
                </button>
              </div>
            </>
          ) : (
            <div className="space-y-4">
              {scoreboard && (
                <div className="grid grid-cols-3 gap-2.5 text-xs">
                  <div className="border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3">
                    <div className="text-[11px] text-[var(--cr-muted)]">Actual Spend</div>
                    <div className="text-sm font-mono font-semibold mt-0.5">
                      ${scoreboard.totals.actual_spend_usd.toFixed(4)}
                    </div>
                  </div>
                  <div className="border border-[var(--cr-border)] bg-[var(--cr-bg)] p-3">
                    <div className="text-[11px] text-[var(--cr-muted)]">List Value</div>
                    <div className="text-sm font-mono font-semibold mt-0.5">
                      ${scoreboard.totals.list_value_usd.toFixed(4)}
                    </div>
                  </div>
                  <div className="border border-[var(--cr-border-accent)] bg-[var(--cr-accent-dim)] p-3">
                    <div className="text-[11px] text-[#0891b2] dark:text-[#22d3ee]">Sub Savings</div>
                    <div className="text-sm font-mono font-semibold text-[#0891b2] dark:text-[#22d3ee] mt-0.5">
                      ${scoreboard.totals.savings_usd.toFixed(4)}
                    </div>
                  </div>
                </div>
              )}

              {!scoreboard || scoreboard.rows.length === 0 ? (
                <p className="text-xs text-[var(--cr-muted)] font-mono">No runs or turns recorded yet.</p>
              ) : (
                <div className="overflow-x-auto border border-[var(--cr-border)]">
                  <table className="w-full text-left text-[11px] font-mono">
                    <thead className="bg-[var(--cr-bg)] text-[var(--cr-muted)] border-b border-[var(--cr-border)]">
                      <tr>
                        <th className="px-2.5 py-2">Role</th>
                        <th className="px-2.5 py-2">Model</th>
                        <th className="px-2.5 py-2 text-right">Runs</th>
                        <th className="px-2.5 py-2 text-right">Pass</th>
                        <th className="px-2.5 py-2 text-right">Steps</th>
                        <th className="px-2.5 py-2 text-right">tok/s</th>
                        <th className="px-2.5 py-2 text-right">TTFT</th>
                        <th className="px-2.5 py-2 text-right">Wins</th>
                        <th className="px-2.5 py-2 text-right">Spend</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[var(--cr-border)]">
                      {scoreboard.rows.map((r) => (
                        <tr key={`${r.role}:${r.model}`}>
                          <td className="px-2.5 py-2 text-[#0891b2] dark:text-[#22d3ee]">{r.role}</td>
                          <td className="px-2.5 py-2 max-w-44 truncate">{r.model}</td>
                          <td className="px-2.5 py-2 text-right">{r.runs}</td>
                          <td className="px-2.5 py-2 text-right">{r.runs > 0 ? `${Math.round(r.pass_rate)}%` : "-"}</td>
                          <td className="px-2.5 py-2 text-right">{r.runs > 0 ? r.avg_steps.toFixed(1) : "-"}</td>
                          <td className="px-2.5 py-2 text-right">{r.avg_tok_per_sec > 0 ? r.avg_tok_per_sec.toFixed(1) : "-"}</td>
                          <td className="px-2.5 py-2 text-right">{r.avg_ttft_ms > 0 ? `${Math.round(r.avg_ttft_ms)}ms` : "-"}</td>
                          <td className="px-2.5 py-2 text-right">{r.compare_wins}</td>
                          <td className="px-2.5 py-2 text-right">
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
