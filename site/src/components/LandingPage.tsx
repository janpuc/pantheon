import React, { useCallback, useEffect, useRef, useState } from "react";
import { ArrowRight, Brain, Check, Copy, ExternalLink, MessageSquare, Wrench } from "lucide-react";
import { Button, SegmentedTabs } from "@pantheon/ui";
import { ProductStage } from "./ProductStage";

const HERO_PHRASES = [
  "every frontier mind, united.",
  "memory that never forgets.",
  "work that outlasts the night.",
  "glass, never a black box.",
  "sovereign, on your metal.",
  "for you.",
];

const PHRASE_STOPS = [0.06, 0.24, 0.41, 0.58, 0.75, 0.92];

function progressToPhraseIndex(p: number): number {
  if (p < 0.16) return 0;
  if (p < 0.33) return 1;
  if (p < 0.5) return 2;
  if (p < 0.67) return 3;
  if (p < 0.83) return 4;
  return 5;
}

type InstallId = "curl" | "mise" | "brew" | "helm";

const INSTALL_TABS: Array<{ id: InstallId; label: string; command: string }> = [
  {
    id: "curl",
    label: "curl",
    command: "curl -fsSL https://pantheon.is/install.sh | sh",
  },
  {
    id: "mise",
    label: "mise",
    command: "mise use -g github:janpuc/pantheon",
  },
  {
    id: "brew",
    label: "Homebrew",
    command: "brew tap janpuc/pantheon https://github.com/janpuc/pantheon && brew install pantheon",
  },
  {
    id: "helm",
    label: "Helm",
    command: "helm install pantheon oci://ghcr.io/janpuc/charts/pantheon --namespace ai --create-namespace",
  },
];

const CAPABILITIES = [
  {
    title: "Role-based model routing",
    body: "Route across flat-rate subscription CLIs and OpenAI-compatible gateways under one declarative policy. Pin your foreground chat model and fail over background coding runs automatically when a pool runs low.",
    detail: "chat · code · fast · deep · review · microTask",
  },
  {
    title: "Persistent project memory",
    body: "Combine PostgreSQL pgvector embeddings with full-text recall and compiled project context packets. Repository rules in AGENTS.md and SKILL.md stay hashed and synced automatically as code changes.",
    detail: "SQLite default or Postgres with pgvector",
  },
  {
    title: "Durable worker builds",
    body: "Every worker build, check loop, and human review gate runs as a step-journaled Restate workflow. Suspended review cards hold zero RAM overnight until you approve or iterate.",
    detail: "Restate workflows with 3-strike Loop-Breaker",
  },
  {
    title: "Inspectable execution",
    body: "Inspect live vertical Step Rails, steer active runs mid-flight, and expand QuickJS-WASM tool traces on any turn. Track waiting cards with native iOS Web Push and OSC 7501 terminal indicators.",
    detail: "Live SSE streaming · Web Push · OSC 7501",
  },
  {
    title: "One CLI and mobile PWA",
    body: "Move across Stream, Inbox, and Projects from your phone, browser, or terminal. Inline autocomplete runs locally with zero cloud burn, and pantheon api discovers every server endpoint directly from OpenAPI 3.1.",
    detail: "Single static binary + embedded PWA",
  },
  {
    title: "Self-hosted on your metal",
    body: "Deploy one Apache-2.0 Go binary inside your own Kubernetes cluster with zero telemetry. Inline scripts execute inside a 64 MiB QuickJS-WASM sandbox, and workers run in hardened non-root Kubernetes Jobs.",
    detail: "Apache-2.0 · QuickJS-WASM · SLSA provenance",
  },
];

interface LandingPageProps {
  onNavigate: (path: string) => void;
}

export const LandingPage: React.FC<LandingPageProps> = ({ onNavigate }) => {
  const [reducedMotion, setReducedMotion] = useState<boolean>(() => {
    if (typeof window === "undefined") return false;
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  });
  const [phraseIdx, setPhraseIdx] = useState<number>(() => (reducedMotion ? HERO_PHRASES.length - 1 : 0));
  const [installTab, setInstallTab] = useState<InstallId>("curl");
  const [copied, setCopied] = useState(false);

  const trackRef = useRef<HTMLElement | null>(null);
  const stageRef = useRef<HTMLDivElement | null>(null);
  const phraseIdxRef = useRef<number>(phraseIdx);
  const rafRef = useRef<number | null>(null);

  useEffect(() => {
    phraseIdxRef.current = phraseIdx;
  }, [phraseIdx]);

  useEffect(() => {
    const mq = window.matchMedia("(prefers-reduced-motion: reduce)");
    const onChange = (e: MediaQueryListEvent) => {
      setReducedMotion(e.matches);
      if (e.matches) {
        setPhraseIdx(HERO_PHRASES.length - 1);
      }
    };
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, []);

  useEffect(() => {
    const stage = stageRef.current;
    if (reducedMotion) {
      if (stage) {
        stage.style.setProperty("--hero-p", "1");
        stage.style.setProperty("--dome-scale", "1");
        stage.style.setProperty("--dome-shift", "0%");
        stage.style.setProperty("--beam-opacity", "1");
      }
      setPhraseIdx(HERO_PHRASES.length - 1);
      return;
    }

    const updateProgress = () => {
      rafRef.current = null;
      const track = trackRef.current;
      const st = stageRef.current;
      if (!track || !st) return;

      const rect = track.getBoundingClientRect();
      const scrollable = Math.max(1, track.offsetHeight - window.innerHeight);
      const raw = -rect.top / scrollable;
      const p = Math.max(0, Math.min(1, raw));

      st.style.setProperty("--hero-p", p.toFixed(4));
      st.style.setProperty("--dome-scale", (1 + p * 0.14).toFixed(4));
      st.style.setProperty("--dome-shift", `${(p * -2.5).toFixed(3)}%`);
      st.style.setProperty("--beam-opacity", (0.22 + p * 0.78).toFixed(4));

      const nextIdx = progressToPhraseIndex(p);
      if (nextIdx !== phraseIdxRef.current) {
        phraseIdxRef.current = nextIdx;
        setPhraseIdx(nextIdx);
      }
    };

    const scheduleUpdate = () => {
      if (rafRef.current !== null) return;
      rafRef.current = window.requestAnimationFrame(updateProgress);
    };

    updateProgress();
    window.addEventListener("scroll", scheduleUpdate, { passive: true });
    window.addEventListener("resize", scheduleUpdate, { passive: true });
    return () => {
      window.removeEventListener("scroll", scheduleUpdate);
      window.removeEventListener("resize", scheduleUpdate);
      if (rafRef.current !== null) {
        window.cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }
    };
  }, [reducedMotion]);

  const advancePhraseOnClick = useCallback(() => {
    if (reducedMotion) return;
    const track = trackRef.current;
    if (!track) return;

    const trackTop = track.getBoundingClientRect().top + window.scrollY;
    const scrollable = Math.max(1, track.offsetHeight - window.innerHeight);
    const cur = phraseIdxRef.current;

    if (cur < HERO_PHRASES.length - 1) {
      const targetY = trackTop + PHRASE_STOPS[cur + 1] * scrollable;
      window.scrollTo({ top: targetY, behavior: "smooth" });
    } else {
      const nextSectionY = trackTop + track.offsetHeight;
      window.scrollTo({ top: nextSectionY, behavior: "smooth" });
    }
  }, [reducedMotion]);

  const activeInstall = INSTALL_TABS.find((t) => t.id === installTab) || INSTALL_TABS[0];

  const copyCommand = async () => {
    try {
      await navigator.clipboard.writeText(activeInstall.command);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    } catch {
      // Clipboard blocked in non-secure context
    }
  };

  return (
    <div className="bg-[var(--stone-0)] text-[var(--ink-primary)]">
      {/* Native CSS-Sticky Scroll-Driven Oculus Chamber */}
      <section
        ref={trackRef}
        className={
          reducedMotion
            ? "relative w-full min-h-[82svh]"
            : "relative w-full h-[260svh] sm:h-[300vh]"
        }
      >
        <div
          ref={stageRef}
          className={
            reducedMotion
              ? "relative min-h-[82svh] w-full overflow-hidden flex flex-col justify-between"
              : "sticky top-0 h-[100svh] w-full overflow-hidden flex flex-col justify-between"
          }
        >
          {/* Depth-Zoomed Basalt Dome Backdrop */}
          <img
            src="/hero-backdrop.jpg"
            alt=""
            aria-hidden="true"
            className="oculus-dome-img absolute inset-0 w-full h-full object-cover object-center opacity-75 select-none pointer-events-none"
          />
          <div
            aria-hidden="true"
            className="pointer-events-none absolute inset-0 bg-gradient-to-b from-[#07080b]/85 via-[#07080b]/38 to-[#07080b]"
          />
          <div
            aria-hidden="true"
            className="pointer-events-none absolute inset-0"
            style={{
              background:
                "radial-gradient(ellipse 75% 60% at 50% 42%, rgba(7, 8, 11, 0.14) 0%, rgba(7, 8, 11, 0.72) 72%, rgba(7, 8, 11, 0.96) 100%)",
            }}
          />

          {/* Centered Focal Content + Always-Reachable Lower Controls */}
          <div className="relative z-10 mx-auto w-full max-w-5xl px-4 sm:px-6 pt-20 sm:pt-28 pb-4 sm:pb-6 flex-1 flex flex-col items-center justify-center text-center">
            <div className="animate-rise w-full flex flex-col items-center">
              <h1 className="font-display font-semibold text-[2.15rem] sm:text-6xl lg:text-[4.5rem] tracking-[-0.03em] leading-[1.06]">
                <span className="block text-[var(--ink-primary)]">Pantheon is</span>
                <button
                  type="button"
                  onClick={advancePhraseOnClick}
                  aria-label="Scroll to next motto phrase"
                  className="oculus-phrase-stage mt-1.5 sm:mt-2 w-full min-h-[2.3em] sm:min-h-[1.25em] cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)]"
                >
                  {HERO_PHRASES.map((phrase, idx) => {
                    const isFinal = idx === HERO_PHRASES.length - 1;
                    const stateClass =
                      idx === phraseIdx
                        ? "oculus-phrase-active"
                        : idx < phraseIdx
                        ? "oculus-phrase-past"
                        : "oculus-phrase-upcoming";
                    return (
                      <span
                        key={phrase}
                        aria-hidden={idx !== phraseIdx}
                        className={`oculus-phrase-item ${stateClass} ${
                          isFinal ? "text-[var(--oculus)]" : "text-[var(--ink-primary)]"
                        }`}
                      >
                        {phrase}
                      </span>
                    );
                  })}
                </button>
              </h1>

              <p className="mt-4 sm:mt-6 max-w-2xl text-sm sm:text-lg leading-relaxed text-[var(--ink-secondary)]">
                A self-hosted Kubernetes workspace that routes across your models, remembers your projects, and runs durable builds while you are away.
              </p>

              {/* Action Strip */}
              <div className="mt-5 sm:mt-8 flex flex-wrap items-center justify-center gap-2.5 sm:gap-3">
                <Button
                  variant="primary"
                  size="md"
                  onClick={() => onNavigate("/docs")}
                  className="h-10 sm:h-11 px-4 sm:px-5 text-xs sm:text-sm"
                >
                  <span>Get Started</span>
                  <ArrowRight className="w-4 h-4" />
                </Button>
                <Button
                  variant="secondary"
                  size="md"
                  onClick={() => onNavigate("/api")}
                  className="h-10 sm:h-11 px-4 sm:px-5 text-xs sm:text-sm"
                >
                  API Reference
                </Button>
                <a
                  href="https://github.com/janpuc/pantheon"
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex items-center gap-1.5 h-10 sm:h-11 rounded-[2px] px-3.5 sm:px-4 text-xs sm:text-sm text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120"
                >
                  <span>GitHub</span>
                  <ExternalLink className="w-3.5 h-3.5" />
                </a>
              </div>

              {/* Monolithic Basalt Install Bar */}
              <div className="mt-6 sm:mt-10 w-full max-w-2xl mx-auto rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 basalt-rim overflow-hidden text-left">
                <div className="flex items-center justify-between gap-2 border-b border-[var(--hairline)] px-2.5 sm:px-3 py-1.5 sm:py-2">
                  <div className="overflow-x-auto">
                    <SegmentedTabs
                      value={installTab}
                      onChange={(next) => {
                        setInstallTab(next);
                        setCopied(false);
                      }}
                      ariaLabel="Install method"
                      options={INSTALL_TABS.map((t) => ({ value: t.id, label: t.label }))}
                    />
                  </div>
                  <Button variant="ghost" size="sm" onClick={() => void copyCommand()} className="shrink-0 font-mono">
                    {copied ? (
                      <>
                        <Check className="w-3.5 h-3.5 text-[var(--oculus)]" />
                        <span className="text-[var(--oculus)]">Copied</span>
                      </>
                    ) : (
                      <>
                        <Copy className="w-3.5 h-3.5" />
                        <span>Copy</span>
                      </>
                    )}
                  </Button>
                </div>
                <div className="px-3.5 sm:px-4 py-2.5 sm:py-3.5 bg-[var(--stone-0)]/85 overflow-x-auto">
                  <code className="font-mono text-xs sm:text-sm text-[var(--ink-primary)] whitespace-nowrap">
                    <span className="text-[var(--oculus)] select-none mr-2.5">$</span>
                    {activeInstall.command}
                  </code>
                </div>
              </div>
            </div>
          </div>

          {/* Razor-Thin Vertical Oculus Light Thread */}
          <div
            aria-hidden="true"
            className="relative z-10 flex justify-center pb-3 sm:pb-5 pointer-events-none"
          >
            <div className="relative w-px h-8 sm:h-12 bg-white/[0.08] overflow-hidden">
              <div className="oculus-thread-fill absolute inset-0 bg-[var(--oculus)]" />
            </div>
          </div>
        </div>
      </section>

      {/* Interactive 3-Surface Product Stage */}
      <div className="pt-8 sm:pt-14">
        <ProductStage />
      </div>

      {/* Brain, Mouth, and Hands Architectural Triptych */}
      <section className="mx-auto max-w-6xl px-4 sm:px-6 py-16 sm:py-24 border-t border-[var(--hairline)]">
        <div className="max-w-2xl">
          <h2 className="font-display text-2xl sm:text-4xl font-semibold tracking-[-0.025em] text-[var(--ink-primary)]">
            Brain, mouth, and hands
          </h2>
          <p className="mt-3 text-sm sm:text-base text-[var(--ink-secondary)] leading-relaxed">
            Every piece of Pantheon plays one clear physical role inside your cluster.
          </p>
        </div>

        <div className="mt-12 grid grid-cols-1 lg:grid-cols-3 border-t border-b border-[var(--hairline)] divide-y lg:divide-y-0 lg:divide-x divide-[var(--hairline)]">
          <div className="py-8 lg:py-10 lg:pr-9 space-y-3">
            <div className="flex items-center gap-2.5 text-[var(--ink-primary)]">
              <Brain className="w-4 h-4 text-[var(--oculus)] shrink-0" />
              <h3 className="font-display text-lg font-semibold tracking-[-0.015em]">The Brain</h3>
            </div>
            <div className="font-mono text-xs text-[var(--ink-muted)]">
              pantheond · Memory · Durable state
            </div>
            <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">
              Remembers every project across sessions with hybrid vector and full-text recall, journals every workflow step in Restate, and routes each role to the right model under one declarative policy.
            </p>
          </div>

          <div className="py-8 lg:py-10 lg:px-9 space-y-3">
            <div className="flex items-center gap-2.5 text-[var(--ink-primary)]">
              <MessageSquare className="w-4 h-4 text-[var(--oculus)] shrink-0" />
              <h3 className="font-display text-lg font-semibold tracking-[-0.015em]">The Mouth</h3>
            </div>
            <div className="font-mono text-xs text-[var(--ink-muted)]">
              Stream · Inbox · TUI · Mobile PWA
            </div>
            <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">
              Gives you one calm voice across phone, browser, and terminal. Surfaces live step rails, ephemeral side-peeks, inline completions, and push alerts only when a decision waits on you.
            </p>
          </div>

          <div className="py-8 lg:py-10 lg:pl-9 space-y-3">
            <div className="flex items-center gap-2.5 text-[var(--ink-primary)]">
              <Wrench className="w-4 h-4 text-[var(--oculus)] shrink-0" />
              <h3 className="font-display text-lg font-semibold tracking-[-0.015em]">The Hands</h3>
            </div>
            <div className="font-mono text-xs text-[var(--ink-muted)]">
              k8s-job workers · Code Mode · Subscriptions
            </div>
            <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">
              Executes real work inside isolated non-root containers and a 64 MiB QuickJS-WASM sandbox, runs checks automatically, breaks stuck loops, previews live apps, and ships clean pull requests.
            </p>
          </div>
        </div>

        {/* Live Loop Flow Strip */}
        <div className="mt-6 flex flex-wrap items-center gap-x-2.5 gap-y-1.5 font-mono text-xs text-[var(--ink-secondary)]">
          <span className="text-[var(--ink-primary)]">Mouth</span>
          <span className="text-[var(--ink-muted)]">(Stream, Inbox, TUI)</span>
          <ArrowRight className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
          <span className="text-[var(--ink-primary)]">Brain</span>
          <span className="text-[var(--ink-muted)]">(Policy, Memory, Restate)</span>
          <ArrowRight className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
          <span className="text-[var(--ink-primary)]">Hands</span>
          <span className="text-[var(--ink-muted)]">(Code Mode, k8s-job Workers)</span>
          <ArrowRight className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
          <span className="text-[var(--ink-primary)]">Inbox</span>
          <span className="text-[var(--ink-muted)]">(Human Gate &amp; Ship PR)</span>
        </div>
      </section>

      {/* Architectural Specification Ledger */}
      <section className="mx-auto max-w-6xl px-4 sm:px-6 py-16 sm:py-24 border-t border-[var(--hairline)]">
        <div className="max-w-2xl">
          <h2 className="font-display text-2xl sm:text-4xl font-semibold tracking-[-0.025em] text-[var(--ink-primary)]">
            Built for your own cluster
          </h2>
          <p className="mt-3 text-sm sm:text-base text-[var(--ink-secondary)] leading-relaxed">
            Every layer stays inside one self-hosted control plane with explicit boundaries, inspectable state, and zero vendor lock-in.
          </p>
        </div>

        <div className="mt-12 grid grid-cols-1 md:grid-cols-2 border-t border-[var(--hairline)]">
          {CAPABILITIES.map((cap, idx) => (
            <div
              key={cap.title}
              className={`py-8 sm:py-9 border-b border-[var(--hairline)] ${
                idx % 2 === 0 ? "md:pr-10 md:border-r md:border-[var(--hairline)]" : "md:pl-10"
              }`}
            >
              <h3 className="font-display text-lg font-semibold tracking-[-0.015em] text-[var(--ink-primary)]">
                {cap.title}
              </h3>
              <p className="mt-2.5 text-sm leading-relaxed text-[var(--ink-secondary)]">
                {cap.body}
              </p>
              <div className="mt-4 font-mono text-xs text-[var(--ink-muted)]">
                {cap.detail}
              </div>
            </div>
          ))}
        </div>
      </section>

      {/* Closing Action Band */}
      <section className="mx-auto max-w-6xl px-4 sm:px-6 pb-20 sm:pb-24">
        <div className="rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim px-6 py-10 sm:px-10 sm:py-12 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-8">
          <div className="max-w-xl">
            <h2 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.02em] text-[var(--ink-primary)]">
              Deploy on your cluster in minutes
            </h2>
            <p className="mt-2.5 text-sm sm:text-base text-[var(--ink-secondary)]">
              Start locally with SQLite or install the OCI Helm chart with PostgreSQL, Restate, and the OpenAPI 3.1 CLI.
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-3 shrink-0">
            <Button
              variant="primary"
              size="md"
              onClick={() => onNavigate("/docs/quickstart")}
              className="h-11 px-5 text-sm"
            >
              <span>Quickstart Guide</span>
              <ArrowRight className="w-4 h-4" />
            </Button>
            <a
              href="/openapi.json"
              className="inline-flex items-center gap-2 h-11 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-4 font-mono text-xs text-[var(--ink-primary)] hover:border-[var(--oculus)]/60 transition-colors duration-120"
            >
              openapi.json
            </a>
          </div>
        </div>
      </section>
    </div>
  );
};
