import { useEffect, useState } from "react";
import { ArrowLeft, ChevronRight } from "lucide-react";
import { formatApiError, getAgentV2, landForgeChange, undoForgeChange, type AgentDetailV2, type AgentV2, type ForgeChange, type PreviewV2, type V2Event } from "../api";
import { agentDisplayName, agentOutcome, eventAgentID, previewsForAgent } from "../agents";
import { runStepWords } from "../runCards";
import { shortModelName } from "../ui";
import { LivingPreviewCard } from "./LivingPreviewCard";

export default function AgentDiveView({ agentRef, agentSeed, agents, previews, events, spaceId, liveURL, change, onBack, onOpenAgent, onRefresh, showToast }: {
  agentRef: string; agentSeed?: AgentV2; agents: AgentV2[]; previews: PreviewV2[]; events: V2Event[];
  spaceId?: string; liveURL?: string; change?: ForgeChange; onBack: () => void; onOpenAgent: (id: string) => void; onRefresh: () => Promise<void>; showToast: (message: string) => void;
}) {
  const [detail, setDetail] = useState<AgentDetailV2 | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const lastChange = events.reduce((max, ev) => eventAgentID(ev) === agentRef ? Math.max(max, ev.seq) : max, 0);
  useEffect(() => {
    let cancelled = false;
    const timer = window.setTimeout(() => {
      void getAgentV2(agentRef, spaceId)
        .then((result) => { if (!cancelled) { setDetail(result); setError(""); } })
        .catch((err) => { if (!cancelled) setError(formatApiError(err, "Could not load Agent").message); });
    }, lastChange ? 160 : 0);
    return () => { cancelled = true; window.clearTimeout(timer); };
  }, [agentRef, spaceId, lastChange]);
  const agent = agentSeed || detail?.agent;
  const title = agentDisplayName(agent);
  const helpers = agents.filter((item) => item.parent_id === agentRef);
  const agentPreviews = previewsForAgent(previews, agent, detail?.previews || []);
  const act = async (action: "land" | "undo") => {
    if (!change || busy) return;
    setBusy(true);
    try {
      if (action === "land") await landForgeChange(change.id);
      else await undoForgeChange(change.id);
      await onRefresh();
    } catch (err) {
      showToast(formatApiError(err, action === "land" ? "Could not land" : "Could not undo").message);
    } finally { setBusy(false); }
  };
  return <section className="max-w-3xl w-full mx-auto flex-1 min-h-0 overflow-y-auto p-3 sm:p-6 space-y-4" aria-label="Agent view" data-agent-view>
    <div className="flex items-center gap-2">
      <button type="button" autoFocus aria-label="Back to chat" onClick={onBack} className="min-h-10 min-w-10 grid place-items-center cursor-pointer"><ArrowLeft size={17} /></button>
      <h2 className="min-w-0 flex-1 truncate font-semibold">{change?.title || title}</h2>
      <span className="text-xs text-[var(--ink-secondary)]">{agentOutcome(agent?.status)}</span>
    </div>
    {error && <p role="alert" className="text-sm text-[var(--crimson)]">{error}</p>}
    <div className="space-y-2 px-2">
      {detail?.result?.verdict?.summary && <p className="text-sm">{detail.result.verdict.summary}</p>}
      {agent?.model && <p className="text-xs text-[var(--ink-secondary)]">{shortModelName(agent.model)}</p>}
      {liveURL && <a className="block truncate text-sm text-[var(--oculus)]" href={liveURL} target="_blank" rel="noreferrer">{liveURL}</a>}
      {agentPreviews.map((preview) => <LivingPreviewCard key={preview.id} title={title} url={preview.url} agentID={preview.agent_id} artifactID={preview.artifact_id} status={preview.status} />)}
      {change?.status === "ready" && <button type="button" onClick={() => void act("land")} disabled={busy} className="min-h-10 px-3 border border-[var(--hairline)] cursor-pointer">Land</button>}
      {change?.status === "landed" && <button type="button" onClick={() => void act("undo")} disabled={busy} className="min-h-10 px-3 border border-[var(--hairline)] cursor-pointer">Undo</button>}
    </div>
    {detail?.steps.length ? <ol aria-label="Steps" className="divide-y divide-[var(--hairline)]">
      {detail.steps.map((step) => <li key={step.id} className="px-2 py-2 flex items-start gap-2 text-sm"><span aria-hidden="true">{step.status === "done" ? "✓" : step.status === "failed" ? "×" : "○"}</span><span className="min-w-0 break-words">{runStepWords(step)}</span></li>)}
    </ol> : null}
    {helpers.map((helper) => <button key={helper.id} type="button" className="flex w-full min-h-10 items-center justify-between px-2 text-sm border-b border-[var(--hairline)] cursor-pointer" onClick={() => onOpenAgent(helper.id)}>{agentDisplayName(helper)}<ChevronRight size={15} /></button>)}
  </section>;
}
