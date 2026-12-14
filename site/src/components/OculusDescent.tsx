import React, { useCallback, useEffect, useRef, useState } from "react";
import { Check, Cpu, Database, Lock, ShieldCheck, Terminal, Wrench } from "lucide-react";
import { ProductStage } from "./ProductStage";

interface DescentChapter {
  id: string;
  layer: string;
  predicate: string;
  description: string;
}

const CHAPTERS: DescentChapter[] = [
  {
    id: "council",
    layer: "The Council",
    predicate: "every mind, one roof.",
    description:
      "Route across flat-rate subscription CLIs and OpenAI-compatible gateways under one declarative policy. Pin your chat voice strictly and fail over background coders automatically when a pool hits 90%.",
  },
  {
    id: "brain",
    layer: "The Brain",
    predicate: "a brain that endures.",
    description:
      "Keep repository rules hashed and synced, retrieve project history with pgvector and full-text cross-encoder reranking, and journal every workflow step in Restate so restarts lose nothing.",
  },
  {
    id: "hands",
    layer: "The Hands",
    predicate: "hands that outlast the night.",
    description:
      "Dispatch isolated non-root Kubernetes Jobs with mise toolchains, run multi-language checks automatically, break stuck loops, scan diffs for secrets, and hold verified bundles at zero RAM until morning.",
  },
  {
    id: "mouth",
    layer: "The Mouth",
    predicate: "one voice, nothing hidden.",
    description:
      "Move across Stream, Inbox, and Projects from phone, browser, or terminal. Expand live QuickJS-WASM tool traces, review diffs with one tap, and get Web Push alerts only when a decision waits on you.",
  },
  {
    id: "sovereignty",
    layer: "Sovereignty",
    predicate: "yours, on your metal.",
    description:
      "Run one Apache-2.0 Go binary inside your own Kubernetes cluster with zero external telemetry. Every CLI archive and container digest ships with verifiable SLSA v1 build provenance.",
  },
];

const BRAIN_STRATA = [
  {
    id: "rules",
    title: "Hashed Repo Rules",
    meta: "AGENTS.md & SKILL.md",
    detail: "SHA-256 synced on git change, lazy skill loading",
    payload: "sha256:9f4a8c12, 2 skills indexed (release-checklist, k8s-triage)",
    y: "-20px",
  },
  {
    id: "memory",
    title: "Hybrid Memory",
    meta: "pgvector + full-text rerank",
    detail: "Decisions, constraints, and cross-project recall",
    payload: "0.94 semantic + bm25 match, in-memory fallback when REDIS_URL unset",
    y: "-10px",
  },
  {
    id: "journal",
    title: "Durable Journal",
    meta: "Restate step #4, 0 MiB suspended",
    detail: "Deterministic replay across pod restarts and upgrades",
    payload: "step 4/5 checkpointed, 0 B RAM, awakeable gate armed",
    y: "0px",
  },
];

const STEP_RAIL_NODES = [
  { title: "Plan", detail: "Scope payments-api, 2 target files, AGENTS.md synced", time: "2.1s", at: 0.08 },
  { title: "Write in k8s-job", detail: "Non-root uid=1000, mise toolchain cached", time: "18.4s", at: 0.28 },
  { title: "Run checks", detail: "5/5 passed, go vet, go test -race", time: "6.3s", at: 0.48 },
  { title: "Secret scan", detail: "0 findings, clean unified diff verified", time: "0.2s", at: 0.68 },
  { title: "Ready in Inbox", detail: "Human Gate suspended, 0 B worker RAM", time: "waiting", at: 0.84, gate: true },
];

const DETENT_POSITIONS = [0, 25, 50, 75, 100];
const NEXT_DESTINATIONS = ["The Brain", "The Hands", "The Mouth", "Sovereignty", "For you"];

function handleSheenMove(e: React.MouseEvent<HTMLElement>) {
  const rect = e.currentTarget.getBoundingClientRect();
  e.currentTarget.style.setProperty("--mx", `${e.clientX - rect.left}px`);
  e.currentTarget.style.setProperty("--my", `${e.clientY - rect.top}px`);
}

interface CouncilVisualProps {
  active: boolean;
  failoverActive: boolean;
  onToggleFailover: () => void;
}

const CouncilVisual: React.FC<CouncilVisualProps> = ({ active, failoverActive, onToggleFailover }) => {
  const conduits = [
    { role: "chat", policy: "strictly pinned", target: "claude-sonnet", tag: "protected", fillPct: 64, stagger: 0.0, amber: false, threshold: false },
    {
      role: "code",
      policy: failoverActive ? "92% used, rerouted" : "64% used, healthy",
      target: failoverActive ? "codex -> claude" : "codex",
      tag: failoverActive ? "failover" : "primary",
      fillPct: failoverActive ? 93 : 64,
      stagger: 0.12,
      amber: failoverActive,
      threshold: true,
    },
    { role: "fast", policy: "flash cloud", target: "parallel llm.map", tag: "low latency", fillPct: 48, stagger: 0.24, amber: false, threshold: false },
    { role: "deep", policy: "max effort", target: "strike-2 escalation", tag: "loop-breaker", fillPct: 76, stagger: 0.36, amber: false, threshold: false },
    { role: "microTask", policy: "local model", target: "ghost text ($0.00)", tag: "zero burn", fillPct: 34, stagger: 0.48, amber: false, threshold: false },
  ];

  return (
    <div
      onMouseMove={handleSheenMove}
      className="basalt-sheen w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim overflow-hidden"
    >
      {active && <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />}
      <div className="relative z-10 px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex flex-wrap items-center justify-between gap-2">
        <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
          <Cpu className="w-3.5 h-3.5 text-[var(--oculus)]" />
          <span>5-Role Routing Matrix</span>
        </div>
        <button
          type="button"
          onClick={onToggleFailover}
          className={`rounded-[2px] border px-2.5 py-1 font-mono text-[11px] transition-colors duration-120 cursor-pointer ${
            failoverActive
              ? "border-[var(--amber)]/55 bg-[var(--amber)]/12 text-[var(--amber)]"
              : "border-[var(--hairline-strong)] bg-[var(--stone-0)] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:border-[var(--oculus)]/60"
          }`}
        >
          {failoverActive ? "Reset pool load (64%)" : "Simulate 90% failover"}
        </button>
      </div>

      <div className="relative z-10 p-4 sm:p-6 space-y-4">
        {conduits.map((c) => (
          <div key={c.role} className="space-y-1.5">
            {/* Mobile (< sm): 2 intentional rows so role/tag and target/policy never collide */}
            <div className="sm:hidden space-y-0.5 font-mono text-xs">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[var(--ink-primary)] font-semibold">{c.role}</span>
                <span
                  className={`rounded-[2px] border px-1.5 py-0.5 text-[10px] shrink-0 ${
                    c.amber
                      ? "border-[var(--amber)]/45 bg-[var(--amber)]/12 text-[var(--amber)]"
                      : "border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--oculus)]"
                  }`}
                >
                  {c.tag}
                </span>
              </div>
              <div className="text-[11px] truncate flex items-center gap-2">
                <span className={c.amber ? "text-[var(--amber)]" : "text-[var(--ink-secondary)]"}>{c.target}</span>
                <span className="text-[var(--ink-muted)]">{c.policy}</span>
              </div>
            </div>

            {/* Desktop (>= sm): single architectural row */}
            <div className="hidden sm:flex items-center justify-between gap-2 text-xs font-mono">
              <div className="flex items-center gap-2.5 min-w-0">
                <span className="w-20 text-[var(--ink-primary)] font-semibold shrink-0">{c.role}</span>
                <span className={c.amber ? "text-[var(--amber)] truncate" : "text-[var(--ink-secondary)] truncate"}>
                  {c.target}
                </span>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                <span className="text-[11px] text-[var(--ink-muted)]">{c.policy}</span>
                <span
                  className={`rounded-[2px] border px-1.5 py-0.5 text-[10px] ${
                    c.amber
                      ? "border-[var(--amber)]/45 bg-[var(--amber)]/12 text-[var(--amber)]"
                      : "border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--oculus)]"
                  }`}
                >
                  {c.tag}
                </span>
              </div>
            </div>
            <div className="relative h-2 bg-[var(--stone-0)] border border-[var(--hairline)] overflow-hidden">
              <div
                className={`oculus-conduit-fill h-full transition-all duration-300 ${
                  c.amber ? "bg-[var(--amber)]" : "bg-[var(--oculus)]/85"
                }`}
                style={
                  {
                    width: `${c.fillPct}%`,
                    "--stagger": String(c.stagger),
                  } as React.CSSProperties
                }
              />
              {c.threshold && (
                <div
                  aria-hidden="true"
                  title="90% failover threshold"
                  className="absolute top-0 bottom-0 left-[90%] w-px bg-[var(--amber)]"
                />
              )}
            </div>
          </div>
        ))}
      </div>

      <div className="relative z-10 px-4 sm:px-5 py-2.5 border-t border-[var(--hairline)] bg-[var(--stone-0)] flex flex-wrap items-center justify-between gap-2 font-mono text-[11px]">
        <span className="text-[var(--ink-muted)]">chat stays pinned at all times</span>
        <span className={failoverActive ? "text-[var(--amber)]" : "text-[var(--oculus)]"}>
          {failoverActive ? "Failover active, chat pinned" : "All pools within headroom"}
        </span>
      </div>
    </div>
  );
};

interface BrainVisualProps {
  active: boolean;
  openStratum: string;
  onToggleStratum: (id: string) => void;
}

const BrainVisual: React.FC<BrainVisualProps> = ({ active, openStratum, onToggleStratum }) => (
  <div
    onMouseMove={handleSheenMove}
    className="basalt-sheen w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim overflow-hidden"
  >
    {active && <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />}
    <div className="relative z-10 px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex items-center justify-between gap-2">
      <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
        <Database className="w-3.5 h-3.5 text-[var(--oculus)]" />
        <span>Basalt Memory Strata</span>
      </div>
      <span className="font-mono text-[11px] text-[var(--ink-muted)]">Click stratum to inspect</span>
    </div>

    <div className="relative z-10 p-4 sm:p-5">
      <div className="relative z-10 space-y-2.5">
        {BRAIN_STRATA.map((st) => {
          const selected = openStratum === st.id;
          return (
            <button
              key={st.id}
              type="button"
              onClick={() => onToggleStratum(st.id)}
              className={`oculus-stratum w-full text-left rounded-none border p-3.5 transition-colors duration-120 cursor-pointer ${
                selected
                  ? "border-[var(--oculus)]/55 bg-[var(--stone-0)]"
                  : "border-[var(--hairline-strong)] bg-[var(--stone-0)] hover:border-[var(--oculus)]/35"
              }`}
              style={{ "--stratum-y": st.y } as React.CSSProperties}
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-display text-sm font-semibold text-[var(--ink-primary)]">{st.title}</span>
                <span className="font-mono text-[11px] text-[var(--oculus)]">{st.meta}</span>
              </div>
              <p className="mt-1 text-xs text-[var(--ink-secondary)]">{st.detail}</p>
              {selected && (
                <div className="mt-2 pt-2 border-t border-[var(--hairline)] font-mono text-[11px] text-[var(--ink-primary)]/90">
                  {st.payload}
                </div>
              )}
            </button>
          );
        })}
      </div>

      <div aria-hidden="true" className="relative z-0 grid grid-cols-3 px-10 py-1">
        {[0, 1, 2].map((col) => (
          <div key={col} className="flex justify-center">
            <div className="w-px h-5 bg-white/[0.08] overflow-hidden relative">
              <div className="oculus-stratum-connector absolute inset-0 bg-[var(--oculus)]" />
            </div>
          </div>
        ))}
      </div>

      <div className="relative z-10 rounded-none border border-[var(--oculus)]/55 bg-[var(--oculus-dim)] p-3.5 sm:p-4 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2">
        <div>
          <div className="font-display text-sm font-semibold text-[var(--ink-primary)]">
            Compiled Project Context
          </div>
          <div className="text-xs text-[var(--ink-secondary)] mt-0.5">
            One cache-stable packet injected into every foreground turn and worker build
          </div>
        </div>
        <span className="font-mono text-[11px] text-[var(--oculus)] shrink-0">1,840 tokens</span>
      </div>
    </div>
  </div>
);

interface HandsVisualProps {
  active: boolean;
  handsLitCount: number;
}

const HandsVisual: React.FC<HandsVisualProps> = ({ active, handsLitCount }) => (
  <div
    onMouseMove={handleSheenMove}
    className="basalt-sheen w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim overflow-hidden"
  >
    {active && <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />}
    <div className="relative z-10 px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex items-center justify-between gap-2">
      <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
        <Wrench className="w-3.5 h-3.5 text-[var(--oculus)]" />
        <span>Durable Step Rail</span>
      </div>
      <span className="font-mono text-[11px] text-[var(--ink-muted)]">k8s-job / non-root</span>
    </div>

    <div className="relative z-10 p-5 sm:p-6">
      <div className="relative pl-8 space-y-4 sm:space-y-5">
        <div
          aria-hidden="true"
          className="absolute left-[7.5px] top-3 bottom-3 w-px z-0 bg-white/[0.1] overflow-hidden"
        >
          <div className="oculus-step-spine absolute inset-0 bg-[var(--oculus)]" />
        </div>

        {STEP_RAIL_NODES.map((node, idx) => {
          const ignited = idx < handsLitCount;
          const isGate = Boolean(node.gate);
          const boxStyle = ignited
            ? isGate
              ? "border-[var(--amber)] bg-[#22190c]"
              : "border-[var(--oculus)] bg-[#0c1e26]"
            : "border-white/20 bg-[#0d0f15]";
          const iconColor = ignited
            ? isGate
              ? "text-[var(--amber)]"
              : "text-[var(--oculus)]"
            : "text-white/25";
          return (
            <div
              key={node.title}
              className="oculus-step-node relative z-10 flex items-start justify-between gap-3 border-b border-[var(--hairline)] last:border-b-0 pb-3.5 sm:pb-4 last:pb-0"
              style={{ "--step-at": String(node.at) } as React.CSSProperties}
            >
              <span
                aria-hidden="true"
                className={`absolute -left-8 top-0.5 z-10 w-4 h-4 border flex items-center justify-center transition-colors duration-200 ${boxStyle}`}
              >
                <Check className={`w-2.5 h-2.5 transition-colors duration-200 ${iconColor}`} />
              </span>
              <div className="oculus-step-content min-w-0">
                <div
                  className={`font-display text-sm font-semibold transition-colors duration-200 ${
                    ignited && isGate ? "text-[var(--amber)]" : "text-[var(--ink-primary)]"
                  }`}
                >
                  {node.title}
                </div>
                <div className="font-mono text-xs text-[var(--ink-secondary)] mt-0.5">{node.detail}</div>
              </div>
              <span
                className={`font-mono text-[11px] shrink-0 transition-colors duration-200 ${
                  ignited && isGate ? "text-[var(--amber)]" : "text-[var(--ink-muted)]"
                }`}
              >
                {node.time}
              </span>
            </div>
          );
        })}
      </div>
    </div>
  </div>
);

interface SovereigntyVisualProps {
  active: boolean;
  perimeterSealed: boolean;
}

const SovereigntyVisual: React.FC<SovereigntyVisualProps> = ({ active, perimeterSealed }) => (
  <div
    onMouseMove={handleSheenMove}
    className="basalt-sheen relative w-full bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim p-5 sm:p-7"
  >
    {active && <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />}
    <svg
      aria-hidden="true"
      className="pointer-events-none absolute inset-0 w-full h-full"
      viewBox="0 0 1000 560"
      preserveAspectRatio="none"
    >
      <rect
        x="1"
        y="1"
        width="998"
        height="558"
        fill="none"
        stroke="rgba(244,244,246,0.12)"
        strokeWidth="1.5"
        vectorEffect="non-scaling-stroke"
      />
      <rect
        x="1"
        y="1"
        width="998"
        height="558"
        fill="none"
        stroke="#22d3ee"
        strokeWidth="2"
        pathLength={1000}
        vectorEffect="non-scaling-stroke"
        className="oculus-perimeter-stroke"
      />
    </svg>

    <div className="relative z-10 space-y-6">
      <div className="flex items-center justify-between gap-3 border-b border-[var(--hairline)] pb-4">
        <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
          <Lock className="w-3.5 h-3.5 text-[var(--oculus)]" />
          <span>Your Kubernetes Cluster</span>
        </div>
        <span
          className={`font-mono text-[11px] transition-colors duration-200 ${
            perimeterSealed ? "text-[var(--oculus)]" : "text-[var(--ink-muted)]"
          }`}
        >
          {perimeterSealed ? "Boundary sealed" : "Private boundary"}
        </span>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-3 border border-[var(--hairline)] divide-y sm:divide-y-0 sm:divide-x divide-[var(--hairline)] bg-[var(--stone-0)]">
        <div className="p-4 space-y-1.5">
          <div className="inline-flex items-center gap-2 text-xs font-mono text-[var(--oculus)]">
            <Database className="w-3.5 h-3.5" />
            <span>Brain</span>
          </div>
          <div className="text-xs text-[var(--ink-secondary)] leading-relaxed">
            pantheond, Postgres or SQLite, Restate state on your volumes
          </div>
        </div>
        <div className="p-4 space-y-1.5">
          <div className="inline-flex items-center gap-2 text-xs font-mono text-[var(--oculus)]">
            <Terminal className="w-3.5 h-3.5" />
            <span>Mouth</span>
          </div>
          <div className="text-xs text-[var(--ink-secondary)] leading-relaxed">
            Token or OIDC auth, embedded PWA, native CLI, RFC 8291 push
          </div>
        </div>
        <div className="p-4 space-y-1.5">
          <div className="inline-flex items-center gap-2 text-xs font-mono text-[var(--oculus)]">
            <ShieldCheck className="w-3.5 h-3.5" />
            <span>Hands</span>
          </div>
          <div className="text-xs text-[var(--ink-secondary)] leading-relaxed">
            64 MiB QuickJS-WASM sandbox, non-root Jobs, pre-PR secret scan
          </div>
        </div>
      </div>

      <div className="grid grid-cols-2 sm:grid-cols-4 border-t border-[var(--hairline)] pt-4 gap-3 font-mono text-xs">
        <div>
          <div className="text-[var(--ink-primary)]">Apache-2.0</div>
          <div className="text-[11px] text-[var(--ink-muted)]">Open source</div>
        </div>
        <div>
          <div className="text-[var(--ink-primary)]">SLSA v1</div>
          <div className="text-[11px] text-[var(--ink-muted)]">Signed provenance</div>
        </div>
        <div>
          <div className="text-[var(--ink-primary)]">0 Telemetry</div>
          <div className="text-[11px] text-[var(--ink-muted)]">No phone home</div>
        </div>
        <div>
          <div className="text-[var(--ink-primary)]">SQLite or PG</div>
          <div className="text-[11px] text-[var(--ink-muted)]">Your storage</div>
        </div>
      </div>
    </div>
  </div>
);

export const OculusDescent: React.FC = () => {
  const [reducedMotion, setReducedMotion] = useState<boolean>(() => {
    if (typeof window === "undefined") return false;
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  });
  const [activeChapter, setActiveChapter] = useState<number>(0);
  const [inTensionZone, setInTensionZone] = useState<boolean>(false);

  // Interactive chapter states (discrete thresholds only, zero per-pixel React re-renders)
  const [scrollFailover, setScrollFailover] = useState<boolean>(false);
  const [failoverOverride, setFailoverOverride] = useState<boolean | null>(null);
  const [openStratum, setOpenStratum] = useState<string>("rules");
  const [handsLitCount, setHandsLitCount] = useState<number>(() => (reducedMotion ? STEP_RAIL_NODES.length : 0));
  const [perimeterSealed, setPerimeterSealed] = useState<boolean>(() => reducedMotion);

  const desktopTrackRef = useRef<HTMLDivElement | null>(null);
  const desktopChamberRef = useRef<HTMLDivElement | null>(null);
  const mobileRootRef = useRef<HTMLDivElement | null>(null);
  const mobileStageRefs = useRef<Array<HTMLDivElement | null>>([]);

  const activeRef = useRef<number>(0);
  const tensionZoneRef = useRef<boolean>(false);
  const scrollFailoverRef = useRef<boolean>(false);
  const handsLitRef = useRef<number>(handsLitCount);
  const sealedRef = useRef<boolean>(perimeterSealed);
  const rafRef = useRef<number | null>(null);

  useEffect(() => {
    activeRef.current = activeChapter;
  }, [activeChapter]);

  useEffect(() => {
    const mq = window.matchMedia("(prefers-reduced-motion: reduce)");
    const onChange = (e: MediaQueryListEvent) => setReducedMotion(e.matches);
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, []);

  useEffect(() => {
    if (reducedMotion) {
      for (const el of [desktopChamberRef.current, mobileRootRef.current]) {
        if (!el) continue;
        el.style.setProperty("--descent-p", "1");
        el.style.setProperty("--ch-local", "1");
        el.style.setProperty("--ch-tension", "0");
        el.style.setProperty("--mobile-seg-p", "1");
        for (let i = 0; i < CHAPTERS.length; i++) {
          el.style.setProperty(`--ch-${i}`, "1");
        }
      }
      setInTensionZone(false);
      setHandsLitCount(STEP_RAIL_NODES.length);
      setPerimeterSealed(true);
      setScrollFailover(true);
      return;
    }

    const syncDiscreteThresholds = (ch0: number, ch2: number, ch4: number) => {
      const nextFailover = ch0 >= 0.7;
      if (nextFailover !== scrollFailoverRef.current) {
        scrollFailoverRef.current = nextFailover;
        setScrollFailover(nextFailover);
      }
      let lit = 0;
      for (const node of STEP_RAIL_NODES) {
        if (ch2 >= node.at) lit++;
      }
      if (lit !== handsLitRef.current) {
        handsLitRef.current = lit;
        setHandsLitCount(lit);
      }
      const nextSealed = ch4 >= 0.85;
      if (nextSealed !== sealedRef.current) {
        sealedRef.current = nextSealed;
        setPerimeterSealed(nextSealed);
      }
    };

    const update = () => {
      rafRef.current = null;
      const vh = Math.max(1, window.innerHeight);
      const isDesktop = window.matchMedia("(min-width: 1024px)").matches;

      if (isDesktop && desktopTrackRef.current && desktopChamberRef.current) {
        const track = desktopTrackRef.current;
        const chamber = desktopChamberRef.current;
        const rect = track.getBoundingClientRect();
        const scrollable = Math.max(1, track.offsetHeight - vh);
        const descentP = Math.max(0, Math.min(1, -rect.top / scrollable));

        chamber.style.setProperty("--descent-p", descentP.toFixed(4));

        const nextIdx = Math.min(CHAPTERS.length - 1, Math.floor(descentP * CHAPTERS.length));
        if (nextIdx !== activeRef.current) {
          activeRef.current = nextIdx;
          setActiveChapter(nextIdx);
        }

        const activeLocalU = Math.max(0, Math.min(1, (descentP - nextIdx * 0.2) / 0.2));
        const tension = activeLocalU > 0.78 ? Math.max(0, Math.min(1, (activeLocalU - 0.78) / 0.22)) : 0;
        chamber.style.setProperty("--ch-local", activeLocalU.toFixed(4));
        chamber.style.setProperty("--ch-tension", tension.toFixed(4));

        const nextInTension = activeLocalU >= 0.78;
        if (nextInTension !== tensionZoneRef.current) {
          tensionZoneRef.current = nextInTension;
          setInTensionZone(nextInTension);
        }

        const chValues: number[] = [];
        for (let i = 0; i < CHAPTERS.length; i++) {
          const segStart = i * 0.2;
          const localU = Math.max(0, Math.min(1, (descentP - segStart) / 0.2));
          const chP = Math.min(1, localU / 0.42);
          chValues.push(chP);
          chamber.style.setProperty(`--ch-${i}`, chP.toFixed(4));
        }

        syncDiscreteThresholds(chValues[0], chValues[2], chValues[4]);
        return;
      }

      // Mobile (< lg) vertical flow scrub
      const container = mobileRootRef.current;
      if (!container) return;
      const rect = container.getBoundingClientRect();
      const totalSpan = Math.max(1, container.offsetHeight - vh * 0.65);
      const descentP = Math.max(0, Math.min(1, (-rect.top + vh * 0.25) / totalSpan));
      container.style.setProperty("--descent-p", descentP.toFixed(4));

      let closestIdx = activeRef.current;
      let closestDist = Number.POSITIVE_INFINITY;
      const focusY = vh * 0.44;
      const startY = vh * 0.94;
      const endY = vh * 0.12;
      const denom = Math.max(1, startY - endY);
      const chValues = [0, 0, 0, 0, 0];

      for (let i = 0; i < CHAPTERS.length; i++) {
        const el = mobileStageRefs.current[i];
        if (!el) continue;
        const r = el.getBoundingClientRect();
        const chP = Math.max(0, Math.min(1, (startY - r.top) / denom));
        chValues[i] = chP;
        container.style.setProperty(`--ch-${i}`, chP.toFixed(4));

        const mid = r.top + r.height * 0.42;
        const dist = Math.abs(mid - focusY);
        if (dist < closestDist) {
          closestDist = dist;
          closestIdx = i;
        }
      }

      if (closestIdx !== activeRef.current) {
        activeRef.current = closestIdx;
        setActiveChapter(closestIdx);
      }
      container.style.setProperty("--mobile-seg-p", (chValues[closestIdx] ?? 0).toFixed(4));
      syncDiscreteThresholds(chValues[0], chValues[2], chValues[4]);
    };

    const schedule = () => {
      if (rafRef.current !== null) return;
      rafRef.current = window.requestAnimationFrame(update);
    };

    update();
    window.addEventListener("scroll", schedule, { passive: true });
    window.addEventListener("resize", schedule, { passive: true });
    return () => {
      window.removeEventListener("scroll", schedule);
      window.removeEventListener("resize", schedule);
      if (rafRef.current !== null) {
        window.cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }
    };
  }, [reducedMotion]);

  const jumpToDesktopChapter = useCallback((idx: number) => {
    const track = desktopTrackRef.current;
    if (!track) return;
    const vh = Math.max(1, window.innerHeight);
    const trackTop = track.getBoundingClientRect().top + window.scrollY;
    const scrollable = Math.max(1, track.offsetHeight - vh);
    const targetY = trackTop + (idx * 0.2 + 0.154) * scrollable;
    window.scrollTo({ top: Math.max(0, targetY), behavior: "smooth" });
  }, []);

  const advanceFromBreakpoint = useCallback(() => {
    if (activeRef.current < CHAPTERS.length - 1) {
      jumpToDesktopChapter(activeRef.current + 1);
      return;
    }
    const track = desktopTrackRef.current;
    if (!track) return;
    const trackTop = track.getBoundingClientRect().top + window.scrollY;
    window.scrollTo({ top: Math.max(0, trackTop + track.offsetHeight), behavior: "smooth" });
  }, [jumpToDesktopChapter]);

  const jumpToMobileNext = useCallback((idx: number) => {
    if (idx < CHAPTERS.length - 1) {
      const nextEl = mobileStageRefs.current[idx + 1];
      if (nextEl) {
        nextEl.scrollIntoView({ behavior: "smooth", block: "start" });
      }
      return;
    }
    const act3 = document.getElementById("act-for-you");
    if (act3) {
      act3.scrollIntoView({ behavior: "smooth", block: "start" });
    }
  }, []);

  const current = CHAPTERS[activeChapter] || CHAPTERS[0];
  const nextDest = NEXT_DESTINATIONS[activeChapter] || "For you";
  const isFinalChapter = activeChapter === CHAPTERS.length - 1;
  const failoverActive = failoverOverride !== null ? failoverOverride : scrollFailover;

  const toggleFailover = useCallback(() => {
    setFailoverOverride((prev) => !(prev !== null ? prev : scrollFailoverRef.current));
  }, []);

  const toggleStratum = useCallback((id: string) => {
    setOpenStratum((cur) => (cur === id ? "" : id));
  }, []);

  const renderChapterVisual = (idx: number, isActive: boolean) => {
    switch (idx) {
      case 0:
        return (
          <CouncilVisual
            active={isActive}
            failoverActive={failoverActive}
            onToggleFailover={toggleFailover}
          />
        );
      case 1:
        return (
          <BrainVisual
            active={isActive}
            openStratum={openStratum}
            onToggleStratum={toggleStratum}
          />
        );
      case 2:
        return <HandsVisual active={isActive} handsLitCount={handsLitCount} />;
      case 3:
        return <ProductStage embedded />;
      default:
        return <SovereigntyVisual active={isActive} perimeterSealed={perimeterSealed} />;
    }
  };

  return (
    <section
      aria-label="Pantheon architecture descent"
      className="relative w-full border-t border-[var(--hairline)] bg-transparent"
    >
      {/* DESKTOP ARCHITECTURAL DIAL: ONE PINNED 100svh IN-PLACE TRANSFORMING CHAMBER */}
      {!reducedMotion && (
        <div ref={desktopTrackRef} className="relative hidden lg:block h-[560vh]">
          <div
            ref={desktopChamberRef}
            className="sticky top-0 h-[100svh] w-full flex items-center overflow-hidden bg-[#07080b]/42"
          >
            {/* Atmospheric Top-Down Oculus Spotlight Behind Right Monolith */}
            <div aria-hidden="true" className="oculus-dial-spotlight pointer-events-none absolute inset-0" />

            <div className="relative z-10 mx-auto w-full max-w-6xl px-6 pt-12">
              <div className="grid grid-cols-12 gap-12 xl:gap-14 items-center">
                {/* Left Column: Pinned Dial Spine + Predicate + Detents */}
                <div className="col-span-5">
                  <div className="relative pl-8">
                    {/* Vertical 1px Oculus Light Thread + 5 Horizontal Stone Detents */}
                    <div
                      aria-hidden="true"
                      className="absolute left-0 top-1 bottom-1 w-px bg-white/[0.1]"
                    >
                      <div className="oculus-descent-thread absolute inset-0 bg-[var(--oculus)]" />
                      {DETENT_POSITIONS.map((pct, idx) => {
                        const passed = idx <= activeChapter;
                        const isNext = idx === activeChapter + 1;
                        return (
                          <span
                            key={pct}
                            style={{ top: `${pct}%` }}
                            className={`absolute left-0 -translate-y-1/2 h-px transition-all duration-150 ${
                              passed
                                ? "w-[5px] bg-[var(--oculus)]"
                                : isNext
                                ? `oculus-detent-next ${
                                    inTensionZone ? "w-[7px] bg-[var(--oculus)]" : "w-[5px] bg-white"
                                  }`
                                : "w-[5px] bg-white/25"
                            }`}
                          />
                        );
                      })}
                    </div>

                    <div className="font-mono text-xs text-[var(--oculus)] mb-3">
                      {current.layer}
                    </div>

                    <h2 className="font-display font-semibold text-4xl xl:text-[2.95rem] tracking-[-0.03em] leading-[1.08]">
                      <span className="block text-[var(--ink-secondary)]">Pantheon is</span>
                      <span className="oculus-phrase-stage-left mt-1.5 min-h-[2.3em] w-full">
                        {CHAPTERS.map((ch, idx) => {
                          const stateClass =
                            idx === activeChapter
                              ? "oculus-phrase-active"
                              : idx < activeChapter
                              ? "oculus-phrase-past"
                              : "oculus-phrase-upcoming";
                          return (
                            <span
                              key={ch.id}
                              aria-hidden={idx !== activeChapter}
                              className={`oculus-phrase-item text-[var(--ink-primary)] ${stateClass}`}
                            >
                              {ch.predicate}
                            </span>
                          );
                        })}
                      </span>
                    </h2>

                    <div className="oculus-phrase-stage-left mt-5 min-h-[5.5rem] w-full">
                      {CHAPTERS.map((ch, idx) => {
                        const stateClass =
                          idx === activeChapter
                            ? "oculus-phrase-active"
                            : idx < activeChapter
                            ? "oculus-phrase-past"
                            : "oculus-phrase-upcoming";
                        return (
                          <p
                            key={ch.id}
                            aria-hidden={idx !== activeChapter}
                            className={`oculus-phrase-item text-sm leading-relaxed text-[var(--ink-secondary)] ${stateClass}`}
                          >
                            {ch.description}
                          </p>
                        );
                      })}
                    </div>

                    {/* Quiet Single-Line Clickable Chapter Links */}
                    <nav aria-label="Architecture chapters" className="mt-7 pt-5 border-t border-[var(--hairline)] space-y-1">
                      {CHAPTERS.map((ch, idx) => {
                        const active = idx === activeChapter;
                        return (
                          <button
                            key={ch.id}
                            type="button"
                            onClick={() => jumpToDesktopChapter(idx)}
                            className={`w-full flex items-center py-1.5 pl-3 pr-2 text-left rounded-[2px] border-l-2 transition-colors duration-120 cursor-pointer ${
                              active
                                ? "border-l-[var(--oculus)] text-[var(--ink-primary)] font-medium"
                                : "border-l-transparent text-[var(--ink-muted)] hover:text-[var(--ink-secondary)]"
                            }`}
                          >
                            <span className="font-mono text-xs">{ch.layer}</span>
                          </button>
                        );
                      })}
                    </nav>

                    {/* Micro Breakpoint Tension Gauge */}
                    <div className="mt-5 pt-4 border-t border-[var(--hairline)]">
                      <button
                        type="button"
                        onClick={advanceFromBreakpoint}
                        aria-label={`Advance to next section: ${nextDest}`}
                        className="group w-full pl-3 pr-2 py-1 text-left cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)]"
                      >
                        <div className="flex items-center justify-between gap-3 font-mono text-[11px]">
                          <span
                            className={`transition-colors duration-150 ${
                              inTensionZone
                                ? "text-[#f2f4f6]"
                                : isFinalChapter
                                ? "text-[var(--oculus)]"
                                : "text-[var(--ink-muted)] group-hover:text-[var(--ink-secondary)]"
                            }`}
                          >
                            Next: {nextDest}
                          </span>
                          <span
                            aria-hidden="true"
                            className={`transition-all duration-150 ${
                              inTensionZone
                                ? "text-[var(--oculus)] translate-y-[1px]"
                                : isFinalChapter
                                ? "text-[var(--oculus)]/85"
                                : "text-[var(--ink-muted)] group-hover:text-[var(--ink-primary)]"
                            }`}
                          >
                            ↓
                          </span>
                        </div>
                        <div className="mt-2 w-28 h-[2px] bg-white/[0.1] overflow-hidden">
                          <div
                            className={`oculus-gauge-fill h-full w-full transition-colors duration-150 ${
                              inTensionZone ? "bg-[var(--oculus)]" : "bg-[rgba(242,244,248,0.45)]"
                            }`}
                          />
                        </div>
                      </button>
                    </div>
                  </div>
                </div>

                {/* Right Column: ONE Stationary In-Place Morphing Monolith */}
                <div className="col-span-7">
                  <div className="oculus-dial-stage relative w-full">
                    {CHAPTERS.map((ch, idx) => {
                      const isActive = idx === activeChapter;
                      const panelState = isActive
                        ? "oculus-dial-active"
                        : idx < activeChapter
                        ? "oculus-dial-past"
                        : "oculus-dial-upcoming";
                      return (
                        <div
                          key={ch.id}
                          aria-hidden={!isActive}
                          className={`oculus-dial-panel w-full ${panelState}`}
                        >
                          <div className={isActive ? "oculus-tension-lift" : undefined}>
                            {renderChapterVisual(idx, isActive)}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      )}

      {/* MOBILE (< lg) & REDUCED-MOTION NATIVE VERTICAL FLOW */}
      <div ref={mobileRootRef} className={reducedMotion ? "block bg-[#07080b]/42" : "lg:hidden bg-[#07080b]/42"}>
        {!reducedMotion && (
          <div className="sticky top-16 z-20 bg-[#07080b]/92 backdrop-blur-md border-b border-[var(--hairline)]">
            <div className="mx-auto max-w-6xl px-4 py-2.5 flex items-center justify-between gap-3">
              <div className="min-w-0">
                <div className="font-mono text-[10px] leading-none text-[var(--ink-muted)]">Pantheon is</div>
                <div className="mt-1 truncate font-display text-sm font-semibold tracking-[-0.015em] text-[var(--ink-primary)]">
                  {current.predicate}
                </div>
              </div>
              <span className="font-mono text-[11px] text-[var(--oculus)] shrink-0">{current.layer}</span>
            </div>
            <div aria-hidden="true" className="grid grid-cols-5 gap-[2px] h-[2px] w-full bg-[#07080b]">
              {CHAPTERS.map((ch, idx) => {
                const completed = idx < activeChapter;
                const currentSeg = idx === activeChapter;
                return (
                  <div key={ch.id} className="h-full w-full bg-white/[0.08] overflow-hidden">
                    {completed && <div className="h-full w-full bg-[var(--oculus)]" />}
                    {currentSeg && <div className="oculus-mobile-seg-fill h-full w-full bg-[var(--oculus)]" />}
                  </div>
                );
              })}
            </div>
          </div>
        )}

        <div className="mx-auto max-w-4xl px-4 sm:px-6 py-10 space-y-14">
          {CHAPTERS.map((ch, idx) => {
            const isMobileActive = reducedMotion || idx === activeChapter;
            const isLast = idx === CHAPTERS.length - 1;
            return (
              <div
                key={ch.id}
                id={`chapter-${ch.id}`}
                ref={(el) => {
                  mobileStageRefs.current[idx] = el;
                }}
                style={{ "--m-ch": `var(--ch-${idx}, 1)` } as React.CSSProperties}
                className="oculus-mobile-chapter scroll-mt-32 space-y-4"
              >
                {!reducedMotion && (
                  <div
                    aria-hidden="true"
                    className={`h-px w-full transition-opacity duration-300 ${
                      isMobileActive ? "opacity-100" : "opacity-20"
                    }`}
                    style={{
                      background:
                        "linear-gradient(90deg, rgba(34,211,238,0.65) 0%, rgba(34,211,238,0.12) 48%, transparent 100%)",
                    }}
                  />
                )}

                {reducedMotion ? (
                  <div className="space-y-2">
                    <div className="font-mono text-xs text-[var(--oculus)]">{ch.layer}</div>
                    <h3 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                      Pantheon is {ch.predicate}
                    </h3>
                    <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{ch.description}</p>
                  </div>
                ) : (
                  <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{ch.description}</p>
                )}

                {renderChapterVisual(idx, isMobileActive)}

                {!reducedMotion && (
                  <button
                    type="button"
                    onClick={() => jumpToMobileNext(idx)}
                    aria-label={`Scroll to next section: ${NEXT_DESTINATIONS[idx]}`}
                    className="w-full min-h-[44px] flex items-center justify-between border-t border-[var(--hairline)] pt-2 font-mono text-xs cursor-pointer transition-colors duration-150 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)]"
                  >
                    <span className={isLast ? "text-[var(--oculus)]" : "text-[var(--ink-muted)]"}>
                      Next: {NEXT_DESTINATIONS[idx]}
                    </span>
                    <span
                      aria-hidden="true"
                      className={isLast ? "text-[var(--oculus)]" : "text-[var(--ink-secondary)]"}
                    >
                      ↓
                    </span>
                  </button>
                )}
              </div>
            );
          })}
        </div>
      </div>
    </section>
  );
};
