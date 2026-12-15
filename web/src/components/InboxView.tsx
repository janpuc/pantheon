import { useState } from "react";
import { Activity, CheckCircle2, Code2, Download, FileText, GitBranch, MoreHorizontal, Play, Plus, ShieldCheck, XCircle } from "lucide-react";
import { apiFetch, artifactDownloadUrl, formatApiError, RunItem, StatusResponse, TaskItem } from "../api";
import { Button, OculusBeam } from "../ui";
import { extractCardFiles, formatFileSize, formatHumanDuration, formatRelativeTime, formatRouteBadge, runWithToast, sanitizeHumanText } from "../utils";

interface InboxViewProps {
  inbox: TaskItem[];
  inboxCursor: number;
  setInboxCursor: (i: number) => void;
  status: StatusResponse | null;
  openCardMenuId: string;
  setOpenCardMenuId: (id: string) => void;
  onOpenSpark: () => void;
  onRefresh: () => Promise<void>;
  onOpenArtifact: (artifactId: string, tab?: string) => void;
  onOpenStepRail: (run: RunItem) => void;
  showToast: (msg: string) => void;
}

export function InboxView({
  inbox,
  inboxCursor,
  setInboxCursor,
  status,
  openCardMenuId,
  setOpenCardMenuId,
  onOpenSpark,
  onRefresh,
  onOpenArtifact,
  onOpenStepRail,
  showToast,
}: InboxViewProps) {
  const [busyId, setBusyId] = useState("");
  const [auditingId, setAuditingId] = useState("");
  const [shippingId, setShippingId] = useState("");
  const [shipBanner, setShipBanner] = useState<Record<string, string>>({});

  const decide = async (taskId: string, choice: string) => {
    setBusyId(taskId);
    await runWithToast(async () => { await apiFetch(`/api/v1/inbox/${taskId}/decide`, { method: "POST", json: { choice } }); await onRefresh(); }, "Action failed", showToast);
    setBusyId("");
  };

  const audit = async (taskId: string) => {
    setAuditingId(taskId);
    await runWithToast(async () => { await apiFetch(`/api/v1/inbox/${encodeURIComponent(taskId)}/audit`, { method: "POST", json: {} }); await onRefresh(); }, "Audit failed", showToast);
    setAuditingId("");
  };

  const ship = async (taskId: string) => {
    setShippingId(taskId);
    try {
      const res = await apiFetch<{ ship?: { pr_url?: string; pr_number?: number; message?: string } }>(`/api/v1/inbox/${encodeURIComponent(taskId)}/ship`, { method: "POST", json: {} });
      if (res.ship?.pr_url) setShipBanner((p) => ({ ...p, [taskId]: `Opened PR #${res.ship?.pr_number}: ${res.ship?.pr_url}` }));
      else if (res.ship?.message) setShipBanner((p) => ({ ...p, [taskId]: res.ship?.message || "Secret scan passed." }));
      await onRefresh();
    } catch (err) {
      const msg = formatApiError(err, "Ship failed").message;
      setShipBanner((p) => ({ ...p, [taskId]: msg }));
      showToast(msg);
    } finally {
      setShippingId("");
    }
  };

  return (
    <div className="cr-view-enter max-w-3xl mx-auto p-4 sm:p-6 space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="font-display text-lg font-semibold tracking-tight">Inbox</h1>
        <Button variant="primary" onClick={onOpenSpark} className="md:hidden"><Plus className="w-3.5 h-3.5" /> Spark</Button>
      </div>

      {inbox.length === 0 ? (
        <div className="border border-dashed border-[var(--hairline)] p-12 text-center">
          <CheckCircle2 className="w-8 h-8 mx-auto mb-3 text-[var(--oculus)]" />
          <p className="text-sm font-medium">Inbox zero</p>
          <p className="text-xs text-[var(--ink-secondary)] mt-1">No waiting decisions. Capture a Spark or open Stream.</p>
        </div>
      ) : (
        inbox.map((item, idx) => {
          const card = item.card;
          const files = extractCardFiles(card);
          const primaryOpt = card?.options?.find((o) => o.style === "primary") || card?.options?.[0];
          const secondaryOpt = card?.options?.find((o) => o.key !== primaryOpt?.key && ["iterate", "revise", "changes"].includes(o.key));
          const overflowOpts = (card?.options || []).filter((o) => o.key !== primaryOpt?.key && o.key !== secondaryOpt?.key);
          const menuOpen = openCardMenuId === item.id;
          const cleanDiff = card?.diff_summary && !card.diff_summary.includes("isolated ") ? card.diff_summary : "";
          const cleanBody = card?.body && !card.body.includes("Artifact:") && !card.body.startsWith("Files:") ? sanitizeHumanText(card.body) : "";
          const isRunning = Boolean(item.status === "running" || (card?.run_id && (status?.recent_runs || []).some((r) => r.id === card.run_id && (r.status === "running" || r.status === "queued"))));

          return (
            <article
              key={item.id}
              style={{ animationDelay: `${Math.min(idx * 35, 180)}ms` }}
              onClick={() => setInboxCursor(idx)}
              className={`relative overflow-hidden cr-card-enter basalt-rim rounded-none border bg-[var(--stone-1)] p-4 sm:p-5 space-y-3.5 transition-colors duration-120 ${idx === inboxCursor ? "border-[var(--oculus)]/60 border-l-2 border-l-[var(--oculus)]" : "border-[var(--hairline-strong)]"}`}
            >
              <OculusBeam variant="hairline" tone={isRunning ? "oculus" : "amber"} thickness={isRunning ? 2 : 1} className="absolute inset-x-0 top-0" />
              <div className="flex items-start justify-between gap-3">
                <div className="space-y-1">
                  <div className="flex items-center gap-2 flex-wrap">
                    <span className="text-[11px] font-mono px-2 py-0.5 rounded-[2px] bg-[var(--oculus-dim)] border border-[var(--oculus)]/30 text-[var(--oculus)]">{item.project_id}</span>
                    {(card?.role || card?.model) && (
                      <span className="text-[11px] font-mono px-2 py-0.5 rounded-[2px] bg-[var(--stone-0)] border border-[var(--hairline)] text-[var(--ink-secondary)]">
                        {formatRouteBadge(card.role, card.model, card.route_reason)}
                      </span>
                    )}
                  </div>
                  <h3 className="text-sm font-semibold">{item.title}</h3>
                </div>
                <span className="text-[11px] text-[var(--ink-muted)] font-mono shrink-0">{formatRelativeTime(item.created_at)}</span>
              </div>

              {card?.summary && <p className="text-sm text-[var(--ink-primary)]/85 leading-relaxed">{sanitizeHumanText(card.summary)}</p>}
              {cleanDiff && <div className="text-xs font-mono text-[var(--ink-secondary)] bg-[var(--stone-0)] rounded-none px-3 py-1.5 border border-[var(--hairline)]">{cleanDiff}</div>}
              {cleanBody && <pre className="text-xs font-mono whitespace-pre-wrap rounded-none bg-[var(--stone-0)] border border-[var(--hairline)] p-3 text-[var(--ink-primary)]/85 max-h-48 overflow-y-auto">{cleanBody}</pre>}

              {(files.length > 0 || (card?.sensors?.length || 0) > 0) && (
                <div className="flex flex-wrap items-center gap-1.5">
                  {(card?.sensors || []).map((s) => (
                    <span key={s.name} className={`inline-flex items-center gap-1.5 text-xs font-mono px-2 py-1 rounded-[2px] border ${s.passed ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300" : "border-red-500/30 bg-red-500/10 text-red-700 dark:text-red-300"}`}>
                      {s.passed ? <CheckCircle2 className="w-3.5 h-3.5" /> : <XCircle className="w-3.5 h-3.5" />}
                      {s.name} ({formatHumanDuration(s.duration_ms)})
                    </span>
                  ))}
                  {files.map((fname) =>
                    card?.artifact_id ? (
                      <button key={fname} type="button" onClick={(e) => { e.stopPropagation(); onOpenArtifact(card.artifact_id!, fname); }} className="cr-press inline-flex items-center gap-1 text-xs font-mono px-2 py-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] text-[var(--ink-primary)] hover:border-[var(--oculus)]/60 transition-colors cursor-pointer">
                        <FileText className="w-3 h-3 text-[var(--oculus)]" /> {fname}
                      </button>
                    ) : (
                      <span key={fname} className="inline-flex items-center gap-1 text-xs font-mono px-2 py-1 rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-secondary)]">
                        <FileText className="w-3 h-3" /> {fname}
                      </span>
                    )
                  )}
                </div>
              )}

              {card?.artifacts && card.artifacts.length > 0 && (
                <div className="flex flex-wrap gap-1.5">
                  {card.artifacts.map((art) => (
                    <a key={art.id} href={artifactDownloadUrl(art.download_url || art.id)} download={art.filename} className="inline-flex items-center gap-1.5 text-xs font-mono px-2 py-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] hover:border-[var(--oculus)]/60 transition-colors">
                      <Download className="w-3.5 h-3.5 text-[var(--oculus)]" /><span>{art.filename}</span><span className="text-[var(--ink-muted)]">({formatFileSize(art.size_bytes)})</span>
                    </a>
                  ))}
                </div>
              )}

              {card?.audit && (
                <div className={`rounded-none border p-3 text-xs space-y-1.5 ${card.audit.clean ? "border-emerald-500/30 bg-emerald-500/5" : "border-amber-500/35 bg-amber-500/8"}`}>
                  <div className="flex items-center justify-between gap-2 font-mono text-[10px]">
                    <span className={card.audit.clean ? "text-emerald-600 dark:text-emerald-400 font-semibold" : "text-amber-600 dark:text-amber-400 font-semibold"}>
                      {card.audit.clean ? "AUDIT CLEAN (0 blockers)" : `AUDIT BLOCKERS (${card.audit.blockers?.length || 0})`}
                    </span>
                    <span className="text-[var(--ink-secondary)]">{formatRouteBadge(card.audit.role, card.audit.model, card.audit.route_reason)}</span>
                  </div>
                  <p className="text-[var(--ink-primary)]/85">{card.audit.summary}</p>
                  {card.audit.blockers && card.audit.blockers.length > 0 && (
                    <ul className="list-disc pl-4 space-y-0.5 text-amber-700 dark:text-amber-300">{card.audit.blockers.map((b, bi) => <li key={bi}>{b}</li>)}</ul>
                  )}
                </div>
              )}

              {card?.pr_url && (
                <div className="rounded-none border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] px-3 py-2 text-xs flex items-center justify-between gap-2">
                  <span className="font-mono text-[var(--oculus)]">Shipped PR #{card.pr_number} ({card.ship_branch})</span>
                  <a href={card.pr_url} target="_blank" rel="noreferrer" className="font-mono underline text-[var(--oculus)]">Open PR</a>
                </div>
              )}
              {shipBanner[item.id] && !card?.pr_url && <div className="rounded-none border border-[var(--hairline)] bg-[var(--stone-0)] px-3 py-2 text-xs font-mono text-[var(--ink-secondary)]">{shipBanner[item.id]}</div>}

              {card?.options && card.options.length > 0 && (
                <div className="relative flex items-center gap-2 pt-1">
                  {primaryOpt && <Button variant="primary" disabled={busyId === item.id} onClick={(e) => { e.stopPropagation(); void decide(item.id, primaryOpt.key); }}>{primaryOpt.label}</Button>}
                  {secondaryOpt && <Button variant="secondary" disabled={busyId === item.id} onClick={(e) => { e.stopPropagation(); void decide(item.id, secondaryOpt.key); }}>{secondaryOpt.label}</Button>}
                  {card.artifact_id && <Button variant="secondary" onClick={(e) => { e.stopPropagation(); onOpenArtifact(card.artifact_id!); }}><Code2 className="w-3.5 h-3.5 text-[var(--oculus)]" /> Inspect</Button>}
                  <div className="relative ml-auto">
                    <button type="button" aria-label="More actions" onClick={(e) => { e.stopPropagation(); setOpenCardMenuId(menuOpen ? "" : item.id); }} className="cr-press min-w-[36px] min-h-[36px] inline-flex items-center justify-center rounded-[2px] border border-[var(--hairline-strong)] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors cursor-pointer">
                      <MoreHorizontal className="w-4 h-4" />
                    </button>
                    {menuOpen && (
                      <div onClick={(e) => e.stopPropagation()} className="basalt-popover basalt-rim absolute right-0 bottom-11 z-30 w-48 rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-2)] shadow-2xl py-1 text-xs">
                        {card.artifact_id && !card.pr_url && (
                          <button type="button" disabled={shippingId === item.id} onClick={() => { setOpenCardMenuId(""); void ship(item.id); }} className="w-full px-3 py-2 flex items-center gap-2 text-left hover:bg-[var(--stone-3)] cursor-pointer disabled:opacity-50">
                            <GitBranch className="w-3.5 h-3.5 text-[var(--ink-secondary)]" /> {shippingId === item.id ? "Shipping" : "Ship PR"}
                          </button>
                        )}
                        <button type="button" disabled={auditingId === item.id} onClick={() => { setOpenCardMenuId(""); void audit(item.id); }} className="w-full px-3 py-2 flex items-center gap-2 text-left hover:bg-[var(--stone-3)] cursor-pointer disabled:opacity-50">
                          <ShieldCheck className="w-3.5 h-3.5 text-[var(--ink-secondary)]" /> {auditingId === item.id ? "Auditing" : card.audit ? "Re-run Audit" : "Run Audit"}
                        </button>
                        {card.run_id && card.artifact_id && (
                          <a href={`/preview/${encodeURIComponent(card.run_id)}/`} target="_blank" rel="noreferrer" onClick={() => setOpenCardMenuId("")} className="w-full px-3 py-2 flex items-center gap-2 text-left hover:bg-[var(--stone-3)]">
                            <Play className="w-3.5 h-3.5 text-[var(--ink-secondary)]" /> Preview
                          </a>
                        )}
                        {card.run_id && (
                          <button
                            type="button"
                            onClick={() => {
                              setOpenCardMenuId("");
                              const found = (status?.recent_runs || []).find((r) => r.id === card.run_id);
                              onOpenStepRail(found || { id: card.run_id!, project_id: item.project_id, engine: "api", role: card.role, model: card.model || "", route_reason: card.route_reason, worker_driver: "k8s-job", status: "succeeded", steps: 0, started_at: item.created_at });
                            }}
                            className="w-full px-3 py-2 flex items-center gap-2 text-left hover:bg-[var(--stone-3)] cursor-pointer"
                          >
                            <Activity className="w-3.5 h-3.5 text-[var(--ink-secondary)]" /> Step Rail
                          </button>
                        )}
                        {overflowOpts.map((opt) => (
                          <button key={opt.key} type="button" disabled={busyId === item.id} onClick={() => { setOpenCardMenuId(""); void decide(item.id, opt.key); }} className="w-full px-3 py-2 flex items-center gap-2 text-left text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-3)] border-t border-[var(--hairline)] cursor-pointer">
                            {opt.label}
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                </div>
              )}
            </article>
          );
        })
      )}
    </div>
  );
}
