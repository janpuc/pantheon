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
    detail: "SHA-256 synced on git change · lazy skill loading",
    payload: "sha256:9f4a8c12 · 2 skills indexed (release-checklist, k8s-triage)",
    y: "14px",
  },
  {
    id: "memory",
    title: "Hybrid Memory",
    meta: "pgvector + full-text rerank",
    detail: "Decisions, constraints, and cross-project recall",
    payload: "0.94 semantic + bm25 match · in-memory fallback when REDIS_URL unset",
    y: "28px",
  },
  {
    id: "journal",
    title: "Durable Journal",
    meta: "Restate step #4 · 0 MiB suspended",
    detail: "Deterministic replay across pod restarts and upgrades",
    payload: "step 4/5 checkpointed · 0 B RAM · awakeable gate armed",
    y: "42px",
  },
];

const STEP_RAIL_NODES = [
  { title: "Plan", detail: "Scope payments-api · 2 target files · AGENTS.md synced", time: "2.1s", at: 0.08 },
  { title: "Write in k8s-job", detail: "Non-root uid=1000 · mise toolchain cached", time: "18.4s", at: 0.28 },
  { title: "Run checks", detail: "5/5 passed · go vet · go test -race", time: "6.3s", at: 0.48 },
  { title: "Secret scan", detail: "0 findings · clean unified diff verified", time: "0.2s", at: 0.68 },
  { title: "Ready in Inbox", detail: "Human Gate suspended · 0 B worker RAM", time: "waiting", at: 0.84, gate: true },
];

function handleSheenMove(e: React.MouseEvent<HTMLElement>) {
  const rect = e.currentTarget.getBoundingClientRect();
  e.currentTarget.style.setProperty("--mx", `${e.clientX - rect.left}px`);
  e.currentTarget.style.setProperty("--my", `${e.clientY - rect.top}px`);
}

export const OculusDescent: React.FC = () => {
  const [reducedMotion, setReducedMotion] = useState<boolean>(() => {
    if (typeof window === "undefined") return false;
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  });
  const [activeChapter, setActiveChapter] = useState<number>(0);

  // Interactive chapter states (discrete thresholds only, zero per-pixel React churn)
  const [scrollFailover, setScrollFailover] = useState<boolean>(false);
  const [failoverOverride, setFailoverOverride] = useState<boolean | null>(null);
  const [openStratum, setOpenStratum] = useState<string>("rules");
  const [handsLitCount, setHandsLitCount] = useState<number>(() => (reducedMotion ? STEP_RAIL_NODES.length : 0));
  const [perimeterSealed, setPerimeterSealed] = useState<boolean>(() => reducedMotion);

  const rootRef = useRef<HTMLElement | null>(null);
  const stageRefs = useRef<Array<HTMLDivElement | null>>([]);
  const activeRef = useRef<number>(0);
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
    const root = rootRef.current;
    if (reducedMotion) {
      if (root) {
        root.style.setProperty("--descent-p", "1");
        for (let i = 0; i < CHAPTERS.length; i++) {
          root.style.setProperty(`--ch-${i}`, "1");
        }
      }
      setHandsLitCount(STEP_RAIL_NODES.length);
      setPerimeterSealed(true);
      setScrollFailover(true);
      return;
    }

    const update = () => {
      rafRef.current = null;
      const container = rootRef.current;
      if (!container) return;

      const vh = Math.max(1, window.innerHeight);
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

      for (let i = 0; i < CHAPTERS.length; i++) {
        const el = stageRefs.current[i];
        if (!el) continue;
        const r = el.getBoundingClientRect();
        const chP = Math.max(0, Math.min(1, (startY - r.top) / denom));
        container.style.setProperty(`--ch-${i}`, chP.toFixed(4));

        if (i === 0) {
          const nextFailover = chP >= 0.72;
          if (nextFailover !== scrollFailoverRef.current) {
            scrollFailoverRef.current = nextFailover;
            setScrollFailover(nextFailover);
          }
        } else if (i === 2) {
          let lit = 0;
          for (const node of STEP_RAIL_NODES) {
            if (chP >= node.at) lit++;
          }
          if (lit !== handsLitRef.current) {
            handsLitRef.current = lit;
            setHandsLitCount(lit);
          }
        } else if (i === 4) {
          const nextSealed = chP >= 0.85;
          if (nextSealed !== sealedRef.current) {
            sealedRef.current = nextSealed;
            setPerimeterSealed(nextSealed);
          }
        }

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

  const jumpToChapter = useCallback((idx: number) => {
    const el = stageRefs.current[idx];
    if (!el) return;
    const top = el.getBoundingClientRect().top + window.scrollY - 96;
    window.scrollTo({ top: Math.max(0, top), behavior: "smooth" });
  }, []);

  const current = CHAPTERS[activeChapter] || CHAPTERS[0];
  const failoverActive = failoverOverride !== null ? failoverOverride : scrollFailover;

  const councilConduits = [
    { role: "chat", policy: "strictly pinned", target: "claude-sonnet", tag: "protected", fillPct: 64, stagger: 0.0, amber: false, threshold: false },
    {
      role: "code",
      policy: failoverActive ? "92% used · rerouted" : "64% used · healthy",
      target: failoverActive ? "codex -> claude" : "codex",
      tag: failoverActive ? "failover" : "primary",
      fillPct: failoverActive ? 93 : 64,
      stagger: 0.12,
      amber: failoverActive,
      threshold: true,
    },
    { role: "fast", policy: "flash cloud", target: "parallel llm.map", tag: "low latency", fillPct: 48, stagger: 0.24, amber: false, threshold: false },
    { role: "deep", policy: "max effort", target: "strike-2 escalation", tag: "loop-breaker", fillPct: 76, stagger: 0.36, amber: false, threshold: false },
    { role: "microTask", policy: "local model", target: "ghost text · $0.00", tag: "zero burn", fillPct: 34, stagger: 0.48, amber: false, threshold: false },
  ];

  const stageClass = (idx: number) =>
    `oculus-stage-card ${activeChapter === idx ? "oculus-stage-spot" : "oculus-stage-dim"}`;

  return (
    <section
      ref={rootRef}
      aria-label="Pantheon architecture descent"
      className="relative w-full border-t border-[var(--hairline)] bg-[var(--stone-0)]"
    >
      {/* Mobile Sticky Narrative Bar */}
      <div className="lg:hidden sticky top-16 z-20 bg-[#07080b]/92 backdrop-blur-md border-b border-[var(--hairline)]">
        <div className="mx-auto max-w-6xl px-4 py-2.5 flex items-baseline justify-between gap-3">
          <div className="min-w-0 truncate font-display text-sm font-semibold tracking-[-0.015em]">
            <span className="text-[var(--ink-secondary)] mr-1.5">Pantheon is</span>
            <span className="text-[var(--ink-primary)]">{current.predicate}</span>
          </div>
          <span className="font-mono text-[11px] text-[var(--oculus)] shrink-0">{current.layer}</span>
        </div>
        <div className="h-px w-full bg-white/[0.06] overflow-hidden">
          <div className="oculus-descent-bar h-full w-full bg-[var(--oculus)]" />
        </div>
      </div>

      <div className="mx-auto max-w-6xl px-4 sm:px-6 py-12 lg:py-20">
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-12 lg:gap-14 items-start">
          {/* Desktop Sticky Architectural Spine */}
          <div className="hidden lg:block lg:col-span-5 sticky top-28">
            <div className="relative pl-7">
              {/* Vertical 1px Oculus Light Thread */}
              <div
                aria-hidden="true"
                className="absolute left-0 top-1 bottom-1 w-px bg-white/[0.09] overflow-hidden"
              >
                <div className="oculus-descent-thread absolute inset-0 bg-[var(--oculus)]" />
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

              <p className="mt-5 text-sm leading-relaxed text-[var(--ink-secondary)] min-h-[5.5rem]">
                {current.description}
              </p>

              {/* Quiet Single-Line Architectural Chapter Ticks */}
              <nav aria-label="Architecture chapters" className="mt-10 pt-6 border-t border-[var(--hairline)] space-y-1">
                {CHAPTERS.map((ch, idx) => {
                  const active = idx === activeChapter;
                  return (
                    <button
                      key={ch.id}
                      type="button"
                      onClick={() => jumpToChapter(idx)}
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
            </div>
          </div>

          {/* Right Column: 5 Scroll-Reactive Interactive Stages */}
          <div className="lg:col-span-7 space-y-16 lg:space-y-28">
            {/* CHAPTER 1: THE COUNCIL */}
            <div
              id="chapter-council"
              ref={(el) => {
                stageRefs.current[0] = el;
              }}
              className={`lg:min-h-[76vh] flex flex-col justify-center ${stageClass(0)}`}
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[0].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[0].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[0].description}</p>
              </div>

              <div
                onMouseMove={handleSheenMove}
                className="basalt-sheen w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim overflow-hidden"
              >
                {activeChapter === 0 && (
                  <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />
                )}
                <div className="relative z-10 px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex flex-wrap items-center justify-between gap-2">
                  <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
                    <Cpu className="w-3.5 h-3.5 text-[var(--oculus)]" />
                    <span>5-Role Routing Matrix</span>
                  </div>
                  <button
                    type="button"
                    onClick={() => setFailoverOverride((prev) => !(prev !== null ? prev : scrollFailover))}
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
                  {councilConduits.map((c) => (
                    <div key={c.role} className="space-y-1.5">
                      <div className="flex flex-wrap items-center justify-between gap-2 text-xs font-mono">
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
                    {failoverActive ? "Failover active · chat pinned" : "All pools within headroom"}
                  </span>
                </div>
              </div>
            </div>

            {/* CHAPTER 2: THE BRAIN */}
            <div
              id="chapter-brain"
              ref={(el) => {
                stageRefs.current[1] = el;
              }}
              className={`lg:min-h-[76vh] flex flex-col justify-center ${stageClass(1)}`}
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[1].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[1].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[1].description}</p>
              </div>

              <div
                onMouseMove={handleSheenMove}
                className="basalt-sheen w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim overflow-hidden"
              >
                {activeChapter === 1 && (
                  <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />
                )}
                <div className="relative z-10 px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex items-center justify-between gap-2">
                  <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
                    <Database className="w-3.5 h-3.5 text-[var(--oculus)]" />
                    <span>Basalt Memory Strata</span>
                  </div>
                  <span className="font-mono text-[11px] text-[var(--ink-muted)]">Click stratum to inspect</span>
                </div>

                <div className="relative z-10 p-4 sm:p-6 space-y-2.5">
                  {BRAIN_STRATA.map((st) => {
                    const selected = openStratum === st.id;
                    return (
                      <button
                        key={st.id}
                        type="button"
                        onClick={() => setOpenStratum((cur) => (cur === st.id ? "" : st.id))}
                        className={`oculus-stratum w-full text-left rounded-none border p-3.5 sm:p-4 transition-colors duration-120 cursor-pointer ${
                          selected
                            ? "border-[var(--oculus)]/55 bg-[var(--stone-0)]"
                            : "border-[var(--hairline-strong)] bg-[var(--stone-0)] hover:border-[var(--oculus)]/35"
                        }`}
                        style={{ "--stratum-y": st.y } as React.CSSProperties}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <span className="font-display text-sm font-semibold text-[var(--ink-primary)]">
                            {st.title}
                          </span>
                          <span className="font-mono text-[11px] text-[var(--oculus)]">{st.meta}</span>
                        </div>
                        <p className="mt-1 text-xs text-[var(--ink-secondary)]">{st.detail}</p>
                        {selected && (
                          <div className="mt-2.5 pt-2 border-t border-[var(--hairline)] font-mono text-[11px] text-[var(--ink-primary)]/90">
                            {st.payload}
                          </div>
                        )}
                      </button>
                    );
                  })}

                  {/* Vertical Cyan Hairline Connectors */}
                  <div aria-hidden="true" className="grid grid-cols-3 px-10">
                    {[0, 1, 2].map((col) => (
                      <div key={col} className="flex justify-center">
                        <div className="w-px h-6 bg-white/[0.08] overflow-hidden relative">
                          <div className="oculus-stratum-connector absolute inset-0 bg-[var(--oculus)]" />
                        </div>
                      </div>
                    ))}
                  </div>

                  {/* Compiled Context Monolith */}
                  <div className="rounded-none border border-[var(--oculus)]/55 bg-[var(--oculus-dim)] p-4 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2">
                    <div>
                      <div className="font-display text-sm font-semibold text-[var(--ink-primary)]">
                        Compiled Project Context
                      </div>
                      <div className="text-xs text-[var(--ink-secondary)] mt-0.5">
                        One cache-stable packet injected into every foreground turn and worker build
                      </div>
                    </div>
                    <span className="font-mono text-[11px] text-[var(--oculus)] shrink-0">
                      1,840 tokens
                    </span>
                  </div>
                </div>
              </div>
            </div>

            {/* CHAPTER 3: THE HANDS */}
            <div
              id="chapter-hands"
              ref={(el) => {
                stageRefs.current[2] = el;
              }}
              className={`lg:min-h-[76vh] flex flex-col justify-center ${stageClass(2)}`}
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[2].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[2].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[2].description}</p>
              </div>

              <div
                onMouseMove={handleSheenMove}
                className="basalt-sheen w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim overflow-hidden"
              >
                {activeChapter === 2 && (
                  <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />
                )}
                <div className="relative z-10 px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex items-center justify-between gap-2">
                  <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
                    <Wrench className="w-3.5 h-3.5 text-[var(--oculus)]" />
                    <span>Durable Step Rail</span>
                  </div>
                  <span className="font-mono text-[11px] text-[var(--ink-muted)]">k8s-job · non-root</span>
                </div>

                <div className="relative z-10 p-5 sm:p-6">
                  <div className="relative pl-7 space-y-5">
                    {/* Vertical Self-Drawing Oculus Spine */}
                    <div
                      aria-hidden="true"
                      className="absolute left-[7px] top-2 bottom-2 w-px bg-white/[0.1] overflow-hidden"
                    >
                      <div className="oculus-step-spine absolute inset-0 bg-[var(--oculus)]" />
                    </div>

                    {STEP_RAIL_NODES.map((node, idx) => {
                      const ignited = idx < handsLitCount;
                      const isGate = Boolean(node.gate);
                      const boxStyle = ignited
                        ? isGate
                          ? "border-[var(--amber)] bg-[var(--amber)]/15"
                          : "border-[var(--oculus)] bg-[var(--oculus-dim)]"
                        : "border-white/15 bg-[var(--stone-0)]";
                      const iconColor = ignited
                        ? isGate
                          ? "text-[var(--amber)]"
                          : "text-[var(--oculus)]"
                        : "text-white/25";
                      return (
                        <div
                          key={node.title}
                          className="oculus-step-node relative flex items-start justify-between gap-3 border-b border-[var(--hairline)] last:border-b-0 pb-4 last:pb-0"
                          style={{ "--step-at": String(node.at) } as React.CSSProperties}
                        >
                          <span
                            aria-hidden="true"
                            className={`absolute -left-[25px] top-1 w-3 h-3 border flex items-center justify-center transition-colors duration-200 ${boxStyle}`}
                          >
                            <Check className={`w-2 h-2 transition-colors duration-200 ${iconColor}`} />
                          </span>
                          <div className="min-w-0">
                            <div
                              className={`font-display text-sm font-semibold transition-colors duration-200 ${
                                ignited && isGate ? "text-[var(--amber)]" : "text-[var(--ink-primary)]"
                              }`}
                            >
                              {node.title}
                            </div>
                            <div className="font-mono text-xs text-[var(--ink-secondary)] mt-0.5">
                              {node.detail}
                            </div>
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
            </div>

            {/* CHAPTER 4: THE MOUTH */}
            <div
              id="chapter-mouth"
              ref={(el) => {
                stageRefs.current[3] = el;
              }}
              className={`lg:min-h-[76vh] flex flex-col justify-center ${stageClass(3)}`}
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[3].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[3].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[3].description}</p>
              </div>

              <ProductStage embedded />
            </div>

            {/* CHAPTER 5: SOVEREIGNTY */}
            <div
              id="chapter-sovereignty"
              ref={(el) => {
                stageRefs.current[4] = el;
              }}
              className={`lg:min-h-[76vh] flex flex-col justify-center ${stageClass(4)}`}
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[4].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[4].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[4].description}</p>
              </div>

              <div
                onMouseMove={handleSheenMove}
                className="basalt-sheen relative w-full bg-[var(--stone-1)] basalt-rim p-5 sm:p-7"
              >
                {activeChapter === 4 && (
                  <div aria-hidden="true" className="oculus-stage-wash pointer-events-none absolute inset-0" />
                )}
                {/* Scroll-Drawn SVG Cluster Perimeter */}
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

                  {/* Four Factual Pillars Hairline Footer */}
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
            </div>
          </div>
        </div>
      </div>
    </section>
  );
};
