import { useCallback, useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { Check, Cpu, Database, Lock, ShieldCheck, Terminal, Wrench } from "lucide-react";
import { ProductStage } from "./ProductStage";
import { clamp01, handleSheenMove, useRafScroll } from "../utils";

const CHAPTERS = [
  { id: "council", layer: "The Council", predicate: "every mind, one roof.", description: "Route across flat-rate subscription CLIs and OpenAI-compatible gateways under one declarative policy. Pin your chat voice strictly and fail over background coders automatically when a pool hits 90%." },
  { id: "brain", layer: "The Brain", predicate: "a brain that endures.", description: "Keep repository rules hashed and synced, retrieve Space history with pgvector and full-text cross-encoder reranking, and journal every workflow step in Restate so restarts lose nothing." },
  { id: "hands", layer: "The Hands", predicate: "hands that outlast the night.", description: "Dispatch isolated non-root Kubernetes Jobs with mise toolchains, run multi-language checks automatically, break stuck loops, scan diffs for secrets, and hold verified bundles at zero RAM until morning." },
  { id: "mouth", layer: "The Mouth", predicate: "one voice, nothing hidden.", description: "Move between Stream and the Forge from phone, browser, or terminal. Expand live QuickJS-WASM tool traces, review diffs with one tap, and get Web Push alerts only when a decision waits on you." },
  { id: "sovereignty", layer: "Sovereignty", predicate: "yours, on your metal.", description: "Run one Apache-2.0 Go binary inside your own Kubernetes cluster with zero external telemetry. Every CLI archive and container digest ships with verifiable SLSA v1 build provenance." },
];

const BRAIN_STRATA = [
  { id: "rules", title: "Hashed Repo Rules", meta: "AGENTS.md & SKILL.md", detail: "SHA-256 synced on git change, lazy skill loading", payload: "sha256:9f4a8c12, 2 skills indexed (release-checklist, k8s-triage)", y: "-20px" },
  { id: "memory", title: "Hybrid Memory", meta: "pgvector + full-text rerank", detail: "Decisions, constraints, and cross-project recall", payload: "0.94 semantic + bm25 match, in-memory fallback when REDIS_URL unset", y: "-10px" },
  { id: "journal", title: "Durable Journal", meta: "Restate step #4, 0 MiB suspended", detail: "Deterministic replay across pod restarts and upgrades", payload: "step 4/5 checkpointed, 0 B RAM, awakeable gate armed", y: "0px" },
];

const STEP_RAIL_NODES = [
  { title: "Plan", detail: "Scope payments-api, 2 target files, AGENTS.md synced", time: "2.1s", at: 0.08 },
  { title: "Write in k8s-job", detail: "Non-root uid=1000, mise toolchain cached", time: "18.4s", at: 0.28 },
  { title: "Run checks", detail: "5/5 passed, go vet, go test -race", time: "6.3s", at: 0.48 },
  { title: "Secret scan", detail: "0 findings, clean unified diff verified", time: "0.2s", at: 0.68 },
  { title: "Ready in the Forge", detail: "Decision suspended, 0 B worker RAM", time: "waiting", at: 0.84, gate: true },
];

const SOVEREIGNTY_PILLARS = [
  { name: "Brain", icon: <Database className="w-3.5 h-3.5" />, detail: "pantheond, Postgres or SQLite, Restate state on your volumes" },
  { name: "Mouth", icon: <Terminal className="w-3.5 h-3.5" />, detail: "Token or OIDC auth, embedded PWA, native CLI, RFC 8291 push" },
  { name: "Hands", icon: <ShieldCheck className="w-3.5 h-3.5" />, detail: "64 MiB QuickJS-WASM sandbox, non-root Jobs, secret scan before a push" },
];

const SOVEREIGNTY_SPECS = [
  ["Apache-2.0", "Open source"],
  ["SLSA v1", "Signed provenance"],
  ["0 Telemetry", "No phone home"],
  ["SQLite or PG", "Your storage"],
];

const DETENT_POSITIONS = [0, 25, 50, 75, 100];
const NEXT_DESTINATIONS = ["The Brain", "The Hands", "The Mouth", "Sovereignty", "For you"];

function MonolithCard({ active, icon, title, right, children }: { active: boolean; icon: ReactNode; title: string; right: ReactNode; children: ReactNode }) {
  return (
    <div onMouseMove={handleSheenMove} className="basalt-sheen w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim overflow-hidden">
      {active && <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />}
      <div className="relative z-10 px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex flex-wrap items-center justify-between gap-2">
        <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">{icon}<span>{title}</span></div>
        {right}
      </div>
      {children}
    </div>
  );
}

function CouncilVisual({ active, failoverActive, onToggleFailover }: { active: boolean; failoverActive: boolean; onToggleFailover: () => void }) {
  const conduits = [
    { role: "chat", policy: "strictly pinned", target: "claude-sonnet", tag: "protected", fillPct: 64, stagger: 0.0, amber: false, threshold: false },
    { role: "code", policy: failoverActive ? "92% used, rerouted" : "64% used, healthy", target: failoverActive ? "codex -> claude" : "codex", tag: failoverActive ? "failover" : "primary", fillPct: failoverActive ? 93 : 64, stagger: 0.12, amber: failoverActive, threshold: true },
    { role: "fast", policy: "flash cloud", target: "parallel llm.map", tag: "low latency", fillPct: 48, stagger: 0.24, amber: false, threshold: false },
    { role: "deep", policy: "max effort", target: "strike-2 escalation", tag: "loop-breaker", fillPct: 76, stagger: 0.36, amber: false, threshold: false },
    { role: "microTask", policy: "local model", target: "ghost text ($0.00)", tag: "zero burn", fillPct: 34, stagger: 0.48, amber: false, threshold: false },
  ];

  return (
    <MonolithCard
      active={active}
      icon={<Cpu className="w-3.5 h-3.5 text-[var(--oculus)]" />}
      title="5-Role Routing Matrix"
      right={
        <button
          type="button"
          onClick={onToggleFailover}
          className={`rounded-[2px] border px-2.5 py-1 font-mono text-[11px] transition-colors duration-120 cursor-pointer ${
            failoverActive ? "border-[var(--amber)]/55 bg-[var(--amber)]/12 text-[var(--amber)]" : "border-[var(--hairline-strong)] bg-[var(--stone-0)] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:border-[var(--oculus)]/60"
          }`}
        >
          {failoverActive ? "Reset pool load (64%)" : "Simulate 90% failover"}
        </button>
      }
    >
      <div className="relative z-10 p-4 sm:p-6 space-y-4">
        {conduits.map((c) => (
          <div key={c.role} className="space-y-1.5">
            <div className="grid grid-cols-[1fr_auto] sm:flex sm:items-center sm:justify-between gap-x-2 gap-y-0.5 font-mono text-xs">
              <div className="contents sm:flex sm:items-center sm:gap-2.5 sm:min-w-0">
                <span className="sm:w-20 text-[var(--ink-primary)] font-semibold shrink-0">{c.role}</span>
                <span className={`row-start-2 col-span-2 sm:row-auto sm:col-auto text-[11px] sm:text-xs truncate flex items-center gap-2 ${c.amber ? "text-[var(--amber)]" : "text-[var(--ink-secondary)]"}`}>
                  <span className="truncate">{c.target}</span>
                  <span className="sm:hidden text-[var(--ink-muted)] truncate">{c.policy}</span>
                </span>
              </div>
              <div className="col-start-2 row-start-1 sm:col-auto sm:row-auto flex items-center gap-2 shrink-0">
                <span className="hidden sm:inline text-[11px] text-[var(--ink-muted)]">{c.policy}</span>
                <span className={`rounded-[2px] border px-1.5 py-0.5 text-[10px] shrink-0 ${c.amber ? "border-[var(--amber)]/45 bg-[var(--amber)]/12 text-[var(--amber)]" : "border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--oculus)]"}`}>{c.tag}</span>
              </div>
            </div>
            <div className="relative h-2 bg-[var(--stone-0)] border border-[var(--hairline)] overflow-hidden">
              <div className={`oculus-conduit-fill h-full transition-all duration-300 ${c.amber ? "bg-[var(--amber)]" : "bg-[var(--oculus)]/85"}`} style={{ width: `${c.fillPct}%`, "--stagger": String(c.stagger) } as CSSProperties} />
              {c.threshold && <div aria-hidden="true" title="90% failover threshold" className="absolute top-0 bottom-0 left-[90%] w-px bg-[var(--amber)]" />}
            </div>
          </div>
        ))}
      </div>
      <div className="relative z-10 px-4 sm:px-5 py-2.5 border-t border-[var(--hairline)] bg-[var(--stone-0)] flex flex-wrap items-center justify-between gap-2 font-mono text-[11px]">
        <span className="text-[var(--ink-muted)]">chat stays pinned at all times</span>
        <span className={failoverActive ? "text-[var(--amber)]" : "text-[var(--oculus)]"}>{failoverActive ? "Failover active, chat pinned" : "All pools within headroom"}</span>
      </div>
    </MonolithCard>
  );
}

function BrainVisual({ active, openStratum, onToggleStratum }: { active: boolean; openStratum: string; onToggleStratum: (id: string) => void }) {
  return (
    <MonolithCard active={active} icon={<Database className="w-3.5 h-3.5 text-[var(--oculus)]" />} title="Basalt Memory Strata" right={<span className="font-mono text-[11px] text-[var(--ink-muted)]">Click stratum to inspect</span>}>
      <div className="relative z-10 p-4 sm:p-5">
        <div className="relative z-10 space-y-2.5">
          {BRAIN_STRATA.map((st) => (
            <button
              key={st.id}
              type="button"
              onClick={() => onToggleStratum(st.id)}
              className={`oculus-stratum w-full text-left rounded-none border p-3.5 transition-colors duration-120 cursor-pointer bg-[var(--stone-0)] ${openStratum === st.id ? "border-[var(--oculus)]/55" : "border-[var(--hairline-strong)] hover:border-[var(--oculus)]/35"}`}
              style={{ "--stratum-y": st.y } as CSSProperties}
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-display text-sm font-semibold text-[var(--ink-primary)]">{st.title}</span>
                <span className="font-mono text-[11px] text-[var(--oculus)]">{st.meta}</span>
              </div>
              <p className="mt-1 text-xs text-[var(--ink-secondary)]">{st.detail}</p>
              {openStratum === st.id && <div className="mt-2 pt-2 border-t border-[var(--hairline)] font-mono text-[11px] text-[var(--ink-primary)]/90">{st.payload}</div>}
            </button>
          ))}
        </div>
        <div aria-hidden="true" className="relative z-0 grid grid-cols-3 px-10 py-1">
          {[0, 1, 2].map((col) => (
            <div key={col} className="flex justify-center">
              <div className="w-px h-5 bg-white/[0.08] overflow-hidden relative"><div className="oculus-stratum-connector absolute inset-0 bg-[var(--oculus)]" /></div>
            </div>
          ))}
        </div>
        <div className="relative z-10 rounded-none border border-[var(--oculus)]/55 bg-[var(--oculus-dim)] p-3.5 sm:p-4 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2">
          <div>
            <div className="font-display text-sm font-semibold text-[var(--ink-primary)]">Compiled Project Context</div>
            <div className="text-xs text-[var(--ink-secondary)] mt-0.5">One cache-stable packet injected into every foreground turn and worker build</div>
          </div>
          <span className="font-mono text-[11px] text-[var(--oculus)] shrink-0">1,840 tokens</span>
        </div>
      </div>
    </MonolithCard>
  );
}

function HandsVisual({ active, handsLitCount }: { active: boolean; handsLitCount: number }) {
  return (
    <MonolithCard active={active} icon={<Wrench className="w-3.5 h-3.5 text-[var(--oculus)]" />} title="Durable Step Rail" right={<span className="font-mono text-[11px] text-[var(--ink-muted)]">k8s-job / non-root</span>}>
      <div className="relative z-10 p-5 sm:p-6">
        <div className="relative pl-8 space-y-4 sm:space-y-5">
          <div aria-hidden="true" className="absolute left-[7.5px] top-3 bottom-3 w-px z-0 bg-white/[0.1] overflow-hidden">
            <div className="oculus-step-spine absolute inset-0 bg-[var(--oculus)]" />
          </div>
          {STEP_RAIL_NODES.map((node, idx) => {
            const ignited = idx < handsLitCount;
            const isGate = Boolean(node.gate);
            const boxStyle = ignited ? (isGate ? "border-[var(--amber)] bg-[#22190c]" : "border-[var(--oculus)] bg-[#0c1e26]") : "border-white/20 bg-[#0d0f15]";
            const iconColor = ignited ? (isGate ? "text-[var(--amber)]" : "text-[var(--oculus)]") : "text-white/25";
            return (
              <div key={node.title} className="oculus-step-node relative z-10 flex items-start justify-between gap-3 border-b border-[var(--hairline)] last:border-b-0 pb-3.5 sm:pb-4 last:pb-0" style={{ "--step-at": String(node.at) } as CSSProperties}>
                <span aria-hidden="true" className={`absolute -left-8 top-0.5 z-10 w-4 h-4 border flex items-center justify-center transition-colors duration-200 ${boxStyle}`}>
                  <Check className={`w-2.5 h-2.5 transition-colors duration-200 ${iconColor}`} />
                </span>
                <div className="oculus-step-content min-w-0">
                  <div className={`font-display text-sm font-semibold transition-colors duration-200 ${ignited && isGate ? "text-[var(--amber)]" : "text-[var(--ink-primary)]"}`}>{node.title}</div>
                  <div className="font-mono text-xs text-[var(--ink-secondary)] mt-0.5">{node.detail}</div>
                </div>
                <span className={`font-mono text-[11px] shrink-0 transition-colors duration-200 ${ignited && isGate ? "text-[var(--amber)]" : "text-[var(--ink-muted)]"}`}>{node.time}</span>
              </div>
            );
          })}
        </div>
      </div>
    </MonolithCard>
  );
}

function SovereigntyVisual({ active, perimeterSealed }: { active: boolean; perimeterSealed: boolean }) {
  return (
    <div onMouseMove={handleSheenMove} className="basalt-sheen relative w-full bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim p-5 sm:p-7">
      {active && <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />}
      <svg aria-hidden="true" className="pointer-events-none absolute inset-0 w-full h-full" viewBox="0 0 1000 560" preserveAspectRatio="none">
        <rect x="1" y="1" width="998" height="558" fill="none" stroke="rgba(244,244,246,0.12)" strokeWidth="1.5" vectorEffect="non-scaling-stroke" />
        <rect x="1" y="1" width="998" height="558" fill="none" stroke="#22d3ee" strokeWidth="2" pathLength={1000} vectorEffect="non-scaling-stroke" className="oculus-perimeter-stroke" />
      </svg>
      <div className="relative z-10 space-y-6">
        <div className="flex items-center justify-between gap-3 border-b border-[var(--hairline)] pb-4">
          <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]"><Lock className="w-3.5 h-3.5 text-[var(--oculus)]" /><span>Your Kubernetes Cluster</span></div>
          <span className={`font-mono text-[11px] transition-colors duration-200 ${perimeterSealed ? "text-[var(--oculus)]" : "text-[var(--ink-muted)]"}`}>{perimeterSealed ? "Boundary sealed" : "Private boundary"}</span>
        </div>
        <div className="grid grid-cols-1 sm:grid-cols-3 border border-[var(--hairline)] divide-y sm:divide-y-0 sm:divide-x divide-[var(--hairline)] bg-[var(--stone-0)]">
          {SOVEREIGNTY_PILLARS.map((p) => (
            <div key={p.name} className="p-4 space-y-1.5">
              <div className="inline-flex items-center gap-2 text-xs font-mono text-[var(--oculus)]">{p.icon}<span>{p.name}</span></div>
              <div className="text-xs text-[var(--ink-secondary)] leading-relaxed">{p.detail}</div>
            </div>
          ))}
        </div>
        <div className="grid grid-cols-2 sm:grid-cols-4 border-t border-[var(--hairline)] pt-4 gap-3 font-mono text-xs">
          {SOVEREIGNTY_SPECS.map(([title, sub]) => (
            <div key={title}><div className="text-[var(--ink-primary)]">{title}</div><div className="text-[11px] text-[var(--ink-muted)]">{sub}</div></div>
          ))}
        </div>
      </div>
    </div>
  );
}

function PhraseStack({ activeChapter, field, className, as = "span" }: { activeChapter: number; field: "predicate" | "description"; className: string; as?: "span" | "p" }) {
  const Tag = as;
  return (
    <>
      {CHAPTERS.map((ch, idx) => (
        <Tag
          key={ch.id}
          aria-hidden={idx !== activeChapter}
          className={`oculus-phrase-item ${className} ${idx === activeChapter ? "oculus-phrase-active" : idx < activeChapter ? "oculus-phrase-past" : "oculus-phrase-upcoming"}`}
        >
          {ch[field]}
        </Tag>
      ))}
    </>
  );
}

export function OculusDescent() {
  const [reducedMotion, setReducedMotion] = useState(() => typeof window !== "undefined" && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
  const [activeChapter, setActiveChapter] = useState(0);
  const [inTensionZone, setInTensionZone] = useState(false);
  const [scrollFailover, setScrollFailover] = useState(false);
  const [failoverOverride, setFailoverOverride] = useState<boolean | null>(null);
  const [openStratum, setOpenStratum] = useState("rules");
  const [handsLitCount, setHandsLitCount] = useState(() => (reducedMotion ? STEP_RAIL_NODES.length : 0));
  const [perimeterSealed, setPerimeterSealed] = useState(() => reducedMotion);

  const desktopTrackRef = useRef<HTMLDivElement | null>(null);
  const desktopChamberRef = useRef<HTMLDivElement | null>(null);
  const mobileRootRef = useRef<HTMLDivElement | null>(null);
  const mobileStageRefs = useRef<Array<HTMLDivElement | null>>([]);
  const activeRef = useRef(0);
  const tensionRef = useRef(false);
  const failoverRef = useRef(false);
  const handsRef = useRef(handsLitCount);
  const sealedRef = useRef(perimeterSealed);

  useEffect(() => { activeRef.current = activeChapter; }, [activeChapter]);

  useEffect(() => {
    const mq = window.matchMedia("(prefers-reduced-motion: reduce)");
    const onChange = (e: MediaQueryListEvent) => setReducedMotion(e.matches);
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, []);

  useEffect(() => {
    if (!reducedMotion) return;
    for (const el of [desktopChamberRef.current, mobileRootRef.current]) {
      if (!el) continue;
      Object.entries({ "--descent-p": "1", "--ch-local": "1", "--ch-tension": "0", "--mobile-seg-p": "1" }).forEach(([k, v]) => el.style.setProperty(k, v));
      for (let i = 0; i < CHAPTERS.length; i++) el.style.setProperty(`--ch-${i}`, "1");
    }
    setInTensionZone(false);
    setHandsLitCount(STEP_RAIL_NODES.length);
    setPerimeterSealed(true);
    setScrollFailover(true);
  }, [reducedMotion]);

  const syncThresholds = (ch0: number, ch2: number, ch4: number) => {
    const nextFailover = ch0 >= 0.7;
    if (nextFailover !== failoverRef.current) { failoverRef.current = nextFailover; setScrollFailover(nextFailover); }
    const lit = STEP_RAIL_NODES.filter((n) => ch2 >= n.at).length;
    if (lit !== handsRef.current) { handsRef.current = lit; setHandsLitCount(lit); }
    const nextSealed = ch4 >= 0.85;
    if (nextSealed !== sealedRef.current) { sealedRef.current = nextSealed; setPerimeterSealed(nextSealed); }
  };

  useRafScroll(() => {
    const vh = Math.max(1, window.innerHeight);
    if (window.matchMedia("(min-width: 1024px)").matches && desktopTrackRef.current && desktopChamberRef.current) {
      const track = desktopTrackRef.current;
      const chamber = desktopChamberRef.current;
      const descentP = clamp01(-track.getBoundingClientRect().top / Math.max(1, track.offsetHeight - vh));
      chamber.style.setProperty("--descent-p", descentP.toFixed(4));

      const nextIdx = Math.min(CHAPTERS.length - 1, Math.floor(descentP * CHAPTERS.length));
      if (nextIdx !== activeRef.current) { activeRef.current = nextIdx; setActiveChapter(nextIdx); }

      const activeLocalU = clamp01((descentP - nextIdx * 0.2) / 0.2);
      const tension = activeLocalU > 0.78 ? clamp01((activeLocalU - 0.78) / 0.22) : 0;
      chamber.style.setProperty("--ch-local", activeLocalU.toFixed(4));
      chamber.style.setProperty("--ch-tension", tension.toFixed(4));

      const nextTension = activeLocalU >= 0.78;
      if (nextTension !== tensionRef.current) { tensionRef.current = nextTension; setInTensionZone(nextTension); }

      const chValues = CHAPTERS.map((_, i) => {
        const chP = Math.min(1, clamp01((descentP - i * 0.2) / 0.2) / 0.42);
        chamber.style.setProperty(`--ch-${i}`, chP.toFixed(4));
        return chP;
      });
      syncThresholds(chValues[0], chValues[2], chValues[4]);
      return;
    }

    const container = mobileRootRef.current;
    if (!container) return;
    const descentP = clamp01((-container.getBoundingClientRect().top + vh * 0.25) / Math.max(1, container.offsetHeight - vh * 0.65));
    container.style.setProperty("--descent-p", descentP.toFixed(4));

    let closestIdx = activeRef.current;
    let closestDist = Infinity;
    const chValues = [0, 0, 0, 0, 0];
    for (let i = 0; i < CHAPTERS.length; i++) {
      const el = mobileStageRefs.current[i];
      if (!el) continue;
      const r = el.getBoundingClientRect();
      chValues[i] = clamp01((vh * 0.94 - r.top) / Math.max(1, vh * 0.82));
      container.style.setProperty(`--ch-${i}`, chValues[i].toFixed(4));
      const dist = Math.abs(r.top + r.height * 0.42 - vh * 0.44);
      if (dist < closestDist) { closestDist = dist; closestIdx = i; }
    }
    if (closestIdx !== activeRef.current) { activeRef.current = closestIdx; setActiveChapter(closestIdx); }
    container.style.setProperty("--mobile-seg-p", (chValues[closestIdx] ?? 0).toFixed(4));
    syncThresholds(chValues[0], chValues[2], chValues[4]);
  }, !reducedMotion);

  const jumpToDesktopChapter = useCallback((idx: number) => {
    const track = desktopTrackRef.current;
    if (!track) return;
    const trackTop = track.getBoundingClientRect().top + window.scrollY;
    const scrollable = Math.max(1, track.offsetHeight - Math.max(1, window.innerHeight));
    window.scrollTo({ top: Math.max(0, trackTop + (idx * 0.2 + 0.154) * scrollable), behavior: "smooth" });
  }, []);

  const advanceFromBreakpoint = useCallback(() => {
    if (activeRef.current < CHAPTERS.length - 1) { jumpToDesktopChapter(activeRef.current + 1); return; }
    const track = desktopTrackRef.current;
    if (track) window.scrollTo({ top: Math.max(0, track.getBoundingClientRect().top + window.scrollY + track.offsetHeight), behavior: "smooth" });
  }, [jumpToDesktopChapter]);

  const jumpToMobileNext = useCallback((idx: number) => {
    const target = idx < CHAPTERS.length - 1 ? mobileStageRefs.current[idx + 1] : document.getElementById("act-for-you");
    target?.scrollIntoView({ behavior: "smooth", block: "start" });
  }, []);

  const current = CHAPTERS[activeChapter] || CHAPTERS[0];
  const nextDest = NEXT_DESTINATIONS[activeChapter] || "For you";
  const isFinal = activeChapter === CHAPTERS.length - 1;
  const failoverActive = failoverOverride !== null ? failoverOverride : scrollFailover;
  const toggleFailover = useCallback(() => setFailoverOverride((prev) => !(prev !== null ? prev : failoverRef.current)), []);
  const toggleStratum = useCallback((id: string) => setOpenStratum((cur) => (cur === id ? "" : id)), []);

  const renderVisual = (idx: number, isActive: boolean) =>
    idx === 0 ? <CouncilVisual active={isActive} failoverActive={failoverActive} onToggleFailover={toggleFailover} />
    : idx === 1 ? <BrainVisual active={isActive} openStratum={openStratum} onToggleStratum={toggleStratum} />
    : idx === 2 ? <HandsVisual active={isActive} handsLitCount={handsLitCount} />
    : idx === 3 ? <ProductStage embedded />
    : <SovereigntyVisual active={isActive} perimeterSealed={perimeterSealed} />;

  return (
    <section aria-label="Pantheon architecture descent" className="relative w-full border-t border-[var(--hairline)] bg-transparent">
      {!reducedMotion && (
        <div ref={desktopTrackRef} className="relative hidden lg:block h-[560vh]">
          <div ref={desktopChamberRef} className="sticky top-0 h-[100svh] w-full flex items-center overflow-hidden bg-[#07080b]/42">
            <div aria-hidden="true" className="oculus-dial-spotlight pointer-events-none absolute inset-0" />
            <div className="relative z-10 mx-auto w-full max-w-6xl px-6 pt-12">
              <div className="grid grid-cols-12 gap-12 xl:gap-14 items-center">
                <div className="col-span-5">
                  <div className="relative pl-8">
                    <div aria-hidden="true" className="absolute left-0 top-1 bottom-1 w-px bg-white/[0.1]">
                      <div className="oculus-descent-thread absolute inset-0 bg-[var(--oculus)]" />
                      {DETENT_POSITIONS.map((pct, idx) => (
                        <span
                          key={pct}
                          style={{ top: `${pct}%` }}
                          className={`absolute left-0 -translate-y-1/2 h-px transition-all duration-150 ${
                            idx <= activeChapter ? "w-[5px] bg-[var(--oculus)]" : idx === activeChapter + 1 ? `oculus-detent-next ${inTensionZone ? "w-[7px] bg-[var(--oculus)]" : "w-[5px] bg-white"}` : "w-[5px] bg-white/25"
                          }`}
                        />
                      ))}
                    </div>

                    <div className="font-mono text-xs text-[var(--oculus)] mb-3">{current.layer}</div>
                    <h2 className="font-display font-semibold text-4xl xl:text-[2.95rem] tracking-[-0.03em] leading-[1.08]">
                      <span className="block text-[var(--ink-secondary)]">Pantheon is</span>
                      <span className="oculus-phrase-stage-left mt-1.5 min-h-[2.3em] w-full">
                        <PhraseStack activeChapter={activeChapter} field="predicate" className="text-[var(--ink-primary)]" />
                      </span>
                    </h2>
                    <div className="oculus-phrase-stage-left mt-5 min-h-[5.5rem] w-full">
                      <PhraseStack activeChapter={activeChapter} field="description" as="p" className="text-sm leading-relaxed text-[var(--ink-secondary)]" />
                    </div>

                    <nav aria-label="Architecture chapters" className="mt-7 pt-5 border-t border-[var(--hairline)] space-y-1">
                      {CHAPTERS.map((ch, idx) => (
                        <button
                          key={ch.id}
                          type="button"
                          onClick={() => jumpToDesktopChapter(idx)}
                          className={`w-full flex items-center py-1.5 pl-3 pr-2 text-left rounded-[2px] border-l-2 transition-colors duration-120 cursor-pointer ${
                            idx === activeChapter ? "border-l-[var(--oculus)] text-[var(--ink-primary)] font-medium" : "border-l-transparent text-[var(--ink-muted)] hover:text-[var(--ink-secondary)]"
                          }`}
                        >
                          <span className="font-mono text-xs">{ch.layer}</span>
                        </button>
                      ))}
                    </nav>

                    <div className="mt-5 pt-4 border-t border-[var(--hairline)]">
                      <button type="button" onClick={advanceFromBreakpoint} aria-label={`Advance to next section: ${nextDest}`} className="group w-full pl-3 pr-2 py-1 text-left cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)]">
                        <div className="flex items-center justify-between gap-3 font-mono text-[11px]">
                          <span className={`transition-colors duration-150 ${inTensionZone ? "text-[#f2f4f6]" : isFinal ? "text-[var(--oculus)]" : "text-[var(--ink-muted)] group-hover:text-[var(--ink-secondary)]"}`}>Next: {nextDest}</span>
                          <span aria-hidden="true" className={`transition-all duration-150 ${inTensionZone ? "text-[var(--oculus)] translate-y-[1px]" : isFinal ? "text-[var(--oculus)]/85" : "text-[var(--ink-muted)] group-hover:text-[var(--ink-primary)]"}`}>↓</span>
                        </div>
                        <div className="mt-2 w-28 h-[2px] bg-white/[0.1] overflow-hidden">
                          <div className={`oculus-gauge-fill h-full w-full transition-colors duration-150 ${inTensionZone ? "bg-[var(--oculus)]" : "bg-[rgba(242,244,248,0.45)]"}`} />
                        </div>
                      </button>
                    </div>
                  </div>
                </div>

                <div className="col-span-7">
                  <div className="oculus-dial-stage relative w-full">
                    {CHAPTERS.map((ch, idx) => {
                      const isActive = idx === activeChapter;
                      return (
                        <div key={ch.id} aria-hidden={!isActive} className={`oculus-dial-panel w-full ${isActive ? "oculus-dial-active" : idx < activeChapter ? "oculus-dial-past" : "oculus-dial-upcoming"}`}>
                          <div className={isActive ? "oculus-tension-lift" : undefined}>{renderVisual(idx, isActive)}</div>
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

      <div ref={mobileRootRef} className={reducedMotion ? "block bg-[#07080b]/42" : "lg:hidden bg-[#07080b]/42"}>
        {!reducedMotion && (
          <div className="sticky top-16 z-20 bg-[#07080b]/92 backdrop-blur-md border-b border-[var(--hairline)]">
            <div className="mx-auto max-w-6xl px-4 py-2.5 flex items-center justify-between gap-3">
              <div className="min-w-0">
                <div className="font-mono text-[10px] leading-none text-[var(--ink-muted)]">Pantheon is</div>
                <div className="mt-1 truncate font-display text-sm font-semibold tracking-[-0.015em] text-[var(--ink-primary)]">{current.predicate}</div>
              </div>
              <span className="font-mono text-[11px] text-[var(--oculus)] shrink-0">{current.layer}</span>
            </div>
            <div aria-hidden="true" className="grid grid-cols-5 gap-[2px] h-[2px] w-full bg-[#07080b]">
              {CHAPTERS.map((ch, idx) => (
                <div key={ch.id} className="h-full w-full bg-white/[0.08] overflow-hidden">
                  {idx < activeChapter && <div className="h-full w-full bg-[var(--oculus)]" />}
                  {idx === activeChapter && <div className="oculus-mobile-seg-fill h-full w-full bg-[var(--oculus)]" />}
                </div>
              ))}
            </div>
          </div>
        )}

        <div className="mx-auto max-w-4xl px-4 sm:px-6 py-10 space-y-14">
          {CHAPTERS.map((ch, idx) => {
            const isMobileActive = reducedMotion || idx === activeChapter;
            const isLast = idx === CHAPTERS.length - 1;
            return (
              <div key={ch.id} id={`chapter-${ch.id}`} ref={(el) => { mobileStageRefs.current[idx] = el; }} style={{ "--m-ch": `var(--ch-${idx}, 1)` } as CSSProperties} className="oculus-mobile-chapter scroll-mt-32 space-y-4">
                {!reducedMotion && (
                  <div aria-hidden="true" className={`h-px w-full transition-opacity duration-300 ${isMobileActive ? "opacity-100" : "opacity-20"}`} style={{ background: "linear-gradient(90deg, rgba(34,211,238,0.65) 0%, rgba(34,211,238,0.12) 48%, transparent 100%)" }} />
                )}
                {reducedMotion ? (
                  <div className="space-y-2">
                    <div className="font-mono text-xs text-[var(--oculus)]">{ch.layer}</div>
                    <h3 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">Pantheon is {ch.predicate}</h3>
                    <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{ch.description}</p>
                  </div>
                ) : (
                  <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{ch.description}</p>
                )}
                {renderVisual(idx, isMobileActive)}
                {!reducedMotion && (
                  <button type="button" onClick={() => jumpToMobileNext(idx)} aria-label={`Scroll to next section: ${NEXT_DESTINATIONS[idx]}`} className="w-full min-h-[44px] flex items-center justify-between border-t border-[var(--hairline)] pt-2 font-mono text-xs cursor-pointer transition-colors duration-150 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)]">
                    <span className={isLast ? "text-[var(--oculus)]" : "text-[var(--ink-muted)]"}>Next: {NEXT_DESTINATIONS[idx]}</span>
                    <span aria-hidden="true" className={isLast ? "text-[var(--oculus)]" : "text-[var(--ink-secondary)]"}>↓</span>
                  </button>
                )}
              </div>
            );
          })}
        </div>
      </div>
    </section>
  );
}
