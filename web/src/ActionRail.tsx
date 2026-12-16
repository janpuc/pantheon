import { memo, useEffect, useRef, useState } from "react";
import { CheckCircle2, ChevronDown, ChevronRight, Code2, Globe, Layers } from "lucide-react";
import { ToolTrace } from "./api";
import { ChevronPulse, OculusBeam, OculusBeamText } from "./ui";
import { computeOutputTokensPerSec, extractTraceCode } from "./utils";

const ACTION_RULES: Array<[RegExp | string, string | ((c: string) => string)]> = [
  ["local.readFile", (c) => { const m = c.match(/local\.readFile\(["']([^"']+)["']\)/); return m ? `Reading local ${m[1]}` : "Reading local file"; }],
  ["local.listDir", (c) => { const m = c.match(/local\.listDir\(["']([^"']*)["']\)/); return m?.[1] ? `Listing local ${m[1]}` : "Listing local workspace"; }],
  ["local.writeFile", (c) => { const m = c.match(/local\.writeFile\(["']([^"']+)["']/); return m ? `Updating local ${m[1]}` : "Updating local file"; }],
  ["local.exec", (c) => { const m = c.match(/local\.exec\(["']([^"']+)["']/); return m ? `Running local: ${m[1]}` : "Running local command"; }],
  [/pantheon\.webSearch|web\.search/, "Searching the web"],
  [/pantheon\.webFetch|web\.fetch/, (c) => { const m = c.match(/https?:\/\/([^/"'\s)]+)/); return m ? `Fetching ${m[1]}` : "Fetching web page"; }],
  ["pantheon.readArtifact", "Reading attached file"],
  ["pantheon.saveArtifact", "Saving output artifact"],
  ["pantheon.readSkill", (c) => { const m = c.match(/readSkill\(["']([^"']+)["']\)/); return m ? `Loading skill ${m[1]}` : "Loading workspace skill"; }],
  ["pantheon.recallAcrossProjects", "Recalling across projects"],
  ["pantheon.readProjectResume", "Reading project resume"],
  ["pantheon.proposeClaim", "Retaining durable claim"],
  ["pantheon.emitCard", "Creating Inbox decision card"],
  [/mcp\.flux|"flux"/, "Querying Flux status"],
  [/mcp\.kubectl|"kubectl"/, "Inspecting Kubernetes state"],
  [/mcp\.prometheus|"prometheus"/, "Querying Prometheus metrics"],
  [/mcp\.logs|[-_]logs/, "Searching logs"],
  ["llm.map", "Running parallel analysis"],
  ["llm.query", "Running sub-query"],
];

export function humanizeAction(tr: ToolTrace, code: string): string {
  const name = (tr.name || "").toLowerCase();
  const c = code || "";
  if (name === "discover_apis" || name.endsWith("__discover_apis")) {
    try {
      const parsed = typeof tr.arguments === "string" ? JSON.parse(tr.arguments) : tr.arguments;
      const q = parsed?.query ? String(parsed.query).trim() : "";
      return q ? `Discovering tools for "${q}"` : "Discovering available tools";
    } catch {
      return "Discovering available tools";
    }
  }
  for (const [matcher, label] of ACTION_RULES) {
    if (typeof matcher === "string" ? c.includes(matcher) : matcher.test(c)) {
      return typeof label === "function" ? label(c) : label;
    }
  }
  if (name === "execute_code" || name.endsWith("__execute_code")) return "Running script";
  return tr.name || "Running action";
}

function useLiveNow(active?: boolean): number {
  const [nowMs, setNowMs] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    const id = window.setInterval(() => setNowMs(Date.now()), 100);
    return () => window.clearInterval(id);
  }, [active]);
  return nowMs;
}

export const ThinkingDisclosure = memo(function ThinkingDisclosure({
  thinking,
  streaming,
  startedAt,
  thinkDurationMs,
}: {
  thinking?: string;
  streaming?: boolean;
  startedAt?: number;
  thinkDurationMs?: number;
}) {
  const [expanded, setExpanded] = useState(false);
  const nowMs = useLiveNow(streaming);
  const trimmed = (thinking || "").trim();
  if (!streaming && !trimmed) return null;

  const elapsedSec = streaming && startedAt ? Math.max(0.1, (nowMs - startedAt) / 1000) : thinkDurationMs && thinkDurationMs > 0 ? thinkDurationMs / 1000 : 0;
  const preview = !expanded && streaming && trimmed ? trimmed.replace(/\r/g, "").split("\n").map((l) => l.trim()).filter(Boolean).pop() || "" : "";

  return (
    <div className="mb-2">
      <button
        type="button"
        onClick={() => trimmed && setExpanded((prev) => !prev)}
        className={`w-full flex items-center justify-between gap-2 text-left text-[11px] font-mono py-1 ${trimmed ? "cursor-pointer hover:text-[var(--oculus)]" : "cursor-default"} text-[var(--ink-secondary)]`}
      >
        <span className="inline-flex items-center gap-1.5 min-w-0">
          {streaming ? <ChevronPulse tone="oculus" /> : expanded ? <ChevronDown className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" /> : <ChevronRight className="w-3.5 h-3.5 shrink-0" />}
          {streaming ? <OculusBeamText tone="oculus">Thinking</OculusBeamText> : <span className="text-[var(--ink-secondary)]">Thought</span>}
          {preview && <span className="truncate text-[var(--ink-muted)] font-normal">{preview}</span>}
        </span>
        <span className="inline-flex items-center gap-1.5 text-[10px] text-[var(--ink-muted)] tabular-nums shrink-0">
          {elapsedSec > 0 && <span>{elapsedSec.toFixed(1)}s</span>}
          {streaming && trimmed && <span>{expanded ? "hide" : "inspect"}</span>}
        </span>
      </button>
      {expanded && trimmed && (
        <pre className="mt-1.5 text-[11px] leading-relaxed font-mono text-[var(--ink-secondary)] bg-[var(--stone-0)] border border-[var(--hairline)] border-l-2 border-l-[var(--oculus)]/50 p-2.5 whitespace-pre-wrap break-words max-h-56 overflow-y-auto">
          {trimmed}
        </pre>
      )}
    </div>
  );
});

export const LiveActionRail = memo(function LiveActionRail({
  traces,
  streaming,
  startedAt,
  tokensPerSec,
  durationMs,
  hideThinkingPlaceholder,
}: {
  traces: ToolTrace[];
  streaming?: boolean;
  startedAt?: number;
  tokensPerSec?: number;
  durationMs?: number;
  hideThinkingPlaceholder?: boolean;
}) {
  const [expanded, setExpanded] = useState(false);
  const [openStep, setOpenStep] = useState<Record<number, boolean>>({});
  const nowMs = useLiveNow(streaming);
  const stepStartsRef = useRef<Record<number, number>>({});

  useEffect(() => {
    const now = Date.now();
    for (let i = 0; i < (traces?.length || 0); i++) {
      if (stepStartsRef.current[i] === undefined) stepStartsRef.current[i] = now;
    }
  }, [traces?.length]);

  const safeTokPerSec = computeOutputTokensPerSec({ reportedTokPerSec: tokensPerSec });
  const hasTraces = traces && traces.length > 0;
  if (!streaming && !hasTraces) return null;
  if (streaming && hideThinkingPlaceholder && !hasTraces && !safeTokPerSec) return null;

  const elapsedSec = streaming && startedAt ? Math.max(0.1, (nowMs - startedAt) / 1000) : durationMs ? durationMs / 1000 : 0;

  if (!streaming && hasTraces && !expanded) {
    const parts = [
      `${traces.length} action${traces.length === 1 ? "" : "s"}`,
      elapsedSec > 0 ? `${elapsedSec.toFixed(1)}s` : "",
      safeTokPerSec ? `${safeTokPerSec.toFixed(1)} tok/s` : "",
    ].filter(Boolean);
    return (
      <div className="mt-2.5 pt-2 border-t border-[var(--hairline)]">
        <button type="button" onClick={() => setExpanded(true)} className="cr-press inline-flex items-center gap-1.5 text-[11px] font-mono text-[var(--ink-secondary)] hover:text-[var(--oculus)] py-1 cursor-pointer">
          <ChevronRight className="w-3.5 h-3.5 shrink-0" />
          <span>{parts.join("  ")}</span>
        </button>
      </div>
    );
  }

  return (
    <div className="mt-2.5 pt-2.5 border-t border-[var(--hairline)] space-y-2">
      <div className="flex items-center justify-between gap-2 text-[11px] font-mono">
        <button type="button" onClick={() => !streaming && setExpanded(false)} className="inline-flex items-center gap-1.5 text-[var(--oculus)] cursor-pointer">
          {streaming ? <ChevronPulse tone="oculus" /> : <ChevronDown className="w-3.5 h-3.5 shrink-0" />}
          {streaming ? (
            <OculusBeamText tone="oculus">
              {hasTraces ? humanizeAction(traces[traces.length - 1], extractTraceCode(traces[traces.length - 1])) : "Thinking"}
            </OculusBeamText>
          ) : (
            <span>{`${traces.length} action${traces.length === 1 ? "" : "s"}`}</span>
          )}
        </button>
        <div className="flex items-center gap-2 text-[10px] text-[var(--ink-secondary)] tabular-nums">
          {safeTokPerSec ? <span className="text-[var(--oculus)]">{safeTokPerSec.toFixed(1)} tok/s</span> : null}
          {elapsedSec > 0 && <span>{elapsedSec.toFixed(1)}s</span>}
        </div>
      </div>

      {hasTraces && (
        <ol className="space-y-1.5 pl-2 border-l border-[var(--hairline)]">
          {traces.map((tr, i) => {
            const code = extractTraceCode(tr);
            const isActive = Boolean(streaming && i === traces.length - 1 && !tr.output);
            const stepOpen = Boolean(openStep[i]);
            const isWeb = /webFetch|webSearch|web\./.test(code);
            const isRLM = /llm\.(map|query)/.test(code);
            const activeElapsed = isActive ? Math.max(0.1, (nowMs - (stepStartsRef.current[i] ?? startedAt ?? nowMs)) / 1000) : 0;
            return (
              <li key={i} className={`relative cr-step-enter pl-3 py-1 transition ${isActive ? "bg-[var(--oculus-dim)]" : ""}`}>
                {isActive && <OculusBeam variant="vertical" tone="oculus" thickness={2} className="absolute -left-[2px] inset-y-0" />}
                <button
                  type="button"
                  onClick={() => setOpenStep((prev) => ({ ...prev, [i]: !prev[i] }))}
                  className="w-full flex items-center justify-between gap-2 text-left text-[11px] font-mono cursor-pointer py-0.5"
                >
                  <span className="inline-flex items-center gap-1.5 min-w-0">
                    {isActive ? <ChevronPulse tone="oculus" /> : isWeb ? <Globe className="w-3 h-3 text-[var(--oculus)] shrink-0" /> : isRLM ? <Layers className="w-3 h-3 text-[var(--oculus)] shrink-0" /> : tr.output ? <CheckCircle2 className="w-3 h-3 text-[var(--oculus)] shrink-0" /> : <Code2 className="w-3 h-3 text-[var(--ink-secondary)] shrink-0" />}
                    <span className="truncate text-[var(--ink-primary)]">{humanizeAction(tr, code)}</span>
                  </span>
                  <span className="text-[10px] text-[var(--ink-secondary)] tabular-nums shrink-0">
                    {isActive ? `${activeElapsed.toFixed(1)}s` : tr.duration_ms ? `${(tr.duration_ms / 1000).toFixed(1)}s` : stepOpen ? "hide" : "inspect"}
                  </span>
                </button>
                {stepOpen && (
                  <div className="mt-1.5 space-y-1.5">
                    {code && <pre className="text-[10px] font-mono text-[var(--oculus)] bg-[var(--stone-0)] border border-[var(--hairline)] p-2 whitespace-pre-wrap overflow-x-auto max-h-40">{code}</pre>}
                    {tr.output && (
                      <pre className="text-[10px] font-mono text-[var(--ink-secondary)] bg-[var(--stone-0)] border border-[var(--hairline)] p-2 whitespace-pre-wrap overflow-x-auto max-h-36">
                        {tr.output.slice(0, 900)}
                        {tr.output.length > 900 && <span className="block mt-1 text-[var(--ink-muted)]">(truncated)</span>}
                      </pre>
                    )}
                  </div>
                )}
              </li>
            );
          })}
        </ol>
      )}
    </div>
  );
});
