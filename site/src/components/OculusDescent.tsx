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

const COUNCIL_CONDUITS = [
  { role: "chat", policy: "strictly pinned", target: "claude-sonnet", tag: "protected", fillPct: 64, stagger: 0.0 },
  { role: "code", policy: "failover at 90%", target: "codex -> claude", tag: "auto-route", fillPct: 92, stagger: 0.12, threshold: true },
  { role: "fast", policy: "flash cloud", target: "parallel llm.map", tag: "low latency", fillPct: 48, stagger: 0.24 },
  { role: "deep", policy: "max effort", target: "strike-2 escalation", tag: "loop-breaker", fillPct: 76, stagger: 0.36 },
  { role: "microTask", policy: "local model", target: "ghost text · $0.00", tag: "zero burn", fillPct: 34, stagger: 0.48 },
];

const STEP_RAIL_NODES = [
  { title: "Plan", detail: "Scope payments-api · 2 target files · AGENTS.md synced", time: "2.1s", at: 0.05 },
  { title: "Write in k8s-job", detail: "Non-root uid=1000 · mise toolchain cached", time: "18.4s", at: 0.24 },
  { title: "Run checks", detail: "5/5 passed · go vet · go test -race", time: "6.3s", at: 0.44 },
  { title: "Secret scan", detail: "0 findings · clean unified diff verified", time: "0.2s", at: 0.64 },
  { title: "Ready in Inbox", detail: "Human Gate suspended · 0 B worker RAM", time: "waiting", at: 0.82 },
];

export const OculusDescent: React.FC = () => {
  const [reducedMotion, setReducedMotion] = useState<boolean>(() => {
    if (typeof window === "undefined") return false;
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  });
  const [activeChapter, setActiveChapter] = useState<number>(0);

  const rootRef = useRef<HTMLElement | null>(null);
  const stageRefs = useRef<Array<HTMLDivElement | null>>([]);
  const activeRef = useRef<number>(0);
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

      for (let i = 0; i < CHAPTERS.length; i++) {
        const el = stageRefs.current[i];
        if (!el) continue;
        const r = el.getBoundingClientRect();
        // Progress reaches 1.0 as the stage centers in the viewport.
        const startY = vh * 0.88;
        const endY = vh * 0.22;
        const chP = Math.max(0, Math.min(1, (startY - r.top) / Math.max(1, startY - endY)));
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

              <h2 className="font-display font-semibold text-4xl xl:text-[2.85rem] tracking-[-0.03em] leading-[1.08]">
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

              {/* Quiet Vertical Chapter Index */}
              <nav aria-label="Architecture chapters" className="mt-8 pt-6 border-t border-[var(--hairline)] space-y-1.5">
                {CHAPTERS.map((ch, idx) => {
                  const active = idx === activeChapter;
                  return (
                    <button
                      key={ch.id}
                      type="button"
                      onClick={() => jumpToChapter(idx)}
                      className={`w-full flex items-center justify-between gap-3 py-1.5 px-2.5 text-left rounded-[2px] border-l-2 transition-colors duration-120 cursor-pointer ${
                        active
                          ? "border-l-[var(--oculus)] bg-[var(--stone-1)] text-[var(--ink-primary)]"
                          : "border-l-transparent text-[var(--ink-muted)] hover:text-[var(--ink-secondary)] hover:bg-[var(--stone-1)]/60"
                      }`}
                    >
                      <span className="font-mono text-xs">{ch.layer}</span>
                      <span className="text-xs truncate">{ch.predicate}</span>
                    </button>
                  );
                })}
              </nav>
            </div>
          </div>

          {/* Right Column: 5 Scroll-Reactive Architectural Stages */}
          <div className="lg:col-span-7 space-y-16 lg:space-y-24">
            {/* CHAPTER 1: THE COUNCIL */}
            <div
              id="chapter-council"
              ref={(el) => {
                stageRefs.current[0] = el;
              }}
              className="lg:min-h-[72vh] flex flex-col justify-center"
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[0].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[0].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[0].description}</p>
              </div>

              <div className="w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim overflow-hidden">
                <div className="px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex items-center justify-between gap-2">
                  <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
                    <Cpu className="w-3.5 h-3.5 text-[var(--oculus)]" />
                    <span>5-Role Routing Matrix</span>
                  </div>
                  <span className="font-mono text-[11px] text-[var(--ink-muted)]">Declarative policy</span>
                </div>

                <div className="p-4 sm:p-6 space-y-4">
                  {COUNCIL_CONDUITS.map((c) => (
                    <div key={c.role} className="space-y-1.5">
                      <div className="flex flex-wrap items-center justify-between gap-2 text-xs font-mono">
                        <div className="flex items-center gap-2.5 min-w-0">
                          <span className="w-20 text-[var(--ink-primary)] font-semibold shrink-0">{c.role}</span>
                          <span className="text-[var(--ink-secondary)] truncate">{c.target}</span>
                        </div>
                        <div className="flex items-center gap-2 shrink-0">
                          <span className="text-[11px] text-[var(--ink-muted)]">{c.policy}</span>
                          <span className="rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-0)] px-1.5 py-0.5 text-[10px] text-[var(--oculus)]">
                            {c.tag}
                          </span>
                        </div>
                      </div>
                      <div className="relative h-2 bg-[var(--stone-0)] border border-[var(--hairline)] overflow-hidden">
                        <div
                          className="oculus-conduit-fill h-full bg-[var(--oculus)]/85"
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

                <div className="px-4 sm:px-5 py-2.5 border-t border-[var(--hairline)] bg-[var(--stone-0)] flex flex-wrap items-center justify-between gap-2 font-mono text-[11px] text-[var(--ink-muted)]">
                  <span>chat stays pinned at all times</span>
                  <span className="text-[var(--amber)]">90% hairline triggers code failover</span>
                </div>
              </div>
            </div>

            {/* CHAPTER 2: THE BRAIN */}
            <div
              id="chapter-brain"
              ref={(el) => {
                stageRefs.current[1] = el;
              }}
              className="lg:min-h-[72vh] flex flex-col justify-center"
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[1].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[1].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[1].description}</p>
              </div>

              <div className="w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim overflow-hidden">
                <div className="px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex items-center justify-between gap-2">
                  <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
                    <Database className="w-3.5 h-3.5 text-[var(--oculus)]" />
                    <span>Basalt Memory Strata</span>
                  </div>
                  <span className="font-mono text-[11px] text-[var(--ink-muted)]">project:payments-api</span>
                </div>

                <div className="p-4 sm:p-6 space-y-3">
                  {[
                    {
                      title: "Hashed Repo Rules",
                      meta: "AGENTS.md & SKILL.md",
                      detail: "SHA-256 synced on git change · lazy skill loading",
                      y: "14px",
                    },
                    {
                      title: "Hybrid Memory",
                      meta: "pgvector + full-text rerank",
                      detail: "Decisions, constraints, and cross-project recall",
                      y: "26px",
                    },
                    {
                      title: "Durable Journal",
                      meta: "Restate step #4 · 0 MiB suspended",
                      detail: "Deterministic replay across pod restarts and upgrades",
                      y: "38px",
                    },
                  ].map((st) => (
                    <div
                      key={st.title}
                      className="oculus-stratum rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-3.5 sm:p-4"
                      style={{ "--stratum-y": st.y } as React.CSSProperties}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="font-display text-sm font-semibold text-[var(--ink-primary)]">
                          {st.title}
                        </span>
                        <span className="font-mono text-[11px] text-[var(--oculus)]">{st.meta}</span>
                      </div>
                      <p className="mt-1 text-xs text-[var(--ink-secondary)]">{st.detail}</p>
                    </div>
                  ))}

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
              className="lg:min-h-[72vh] flex flex-col justify-center"
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[2].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[2].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[2].description}</p>
              </div>

              <div className="w-full rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim overflow-hidden">
                <div className="px-4 sm:px-5 py-3 border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 flex items-center justify-between gap-2">
                  <div className="inline-flex items-center gap-2 font-mono text-xs text-[var(--ink-primary)]">
                    <Wrench className="w-3.5 h-3.5 text-[var(--oculus)]" />
                    <span>Durable Step Rail</span>
                  </div>
                  <span className="font-mono text-[11px] text-[var(--ink-muted)]">k8s-job · non-root</span>
                </div>

                <div className="p-5 sm:p-6">
                  <div className="relative pl-7 space-y-5">
                    {/* Vertical Self-Drawing Oculus Spine */}
                    <div
                      aria-hidden="true"
                      className="absolute left-[7px] top-2 bottom-2 w-px bg-white/[0.1] overflow-hidden"
                    >
                      <div className="oculus-step-spine absolute inset-0 bg-[var(--oculus)]" />
                    </div>

                    {STEP_RAIL_NODES.map((node) => (
                      <div
                        key={node.title}
                        className="oculus-step-node relative flex items-start justify-between gap-3 border-b border-[var(--hairline)] last:border-b-0 pb-4 last:pb-0"
                        style={{ "--step-at": String(node.at) } as React.CSSProperties}
                      >
                        <span
                          aria-hidden="true"
                          className="absolute -left-[25px] top-1 w-3 h-3 border border-[var(--oculus)] bg-[var(--stone-0)] flex items-center justify-center"
                        >
                          <Check className="w-2 h-2 text-[var(--oculus)]" />
                        </span>
                        <div className="min-w-0">
                          <div className="font-display text-sm font-semibold text-[var(--ink-primary)]">
                            {node.title}
                          </div>
                          <div className="font-mono text-xs text-[var(--ink-secondary)] mt-0.5">
                            {node.detail}
                          </div>
                        </div>
                        <span className="font-mono text-[11px] text-[var(--ink-muted)] shrink-0">
                          {node.time}
                        </span>
                      </div>
                    ))}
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
              className="lg:min-h-[72vh] flex flex-col justify-center"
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
              className="lg:min-h-[72vh] flex flex-col justify-center"
            >
              <div className="lg:hidden mb-5 space-y-2">
                <div className="font-mono text-xs text-[var(--oculus)]">{CHAPTERS[4].layer}</div>
                <h3 className="font-display text-2xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
                  Pantheon is {CHAPTERS[4].predicate}
                </h3>
                <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{CHAPTERS[4].description}</p>
              </div>

              <div className="relative w-full bg-[var(--stone-1)] basalt-rim p-5 sm:p-7">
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
                    <span className="font-mono text-[11px] text-[var(--ink-muted)]">Private boundary</span>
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
