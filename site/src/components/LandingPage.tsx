import React, { useEffect, useState } from "react";
import { ArrowRight, Check, Copy, ExternalLink } from "lucide-react";
import { ProductStage } from "./ProductStage";

const HERO_PHRASES = [
  "every frontier mind, united.",
  "memory that never forgets.",
  "work that outlasts the night.",
  "glass, never a black box.",
  "sovereign, on your metal.",
  "for you.",
];

const INSTALL_TABS = [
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

const PILLARS = [
  {
    num: "01",
    verb: "Unite",
    title: "Every frontier mind, governed by role",
    body: "Route across flat-rate subscription CLIs and OpenAI-compatible gateways under one declarative policy. Pin your foreground voice for chat and fail over builders automatically when a pool runs low.",
    spec: "chat · code · fast · deep · review · microTask",
  },
  {
    num: "02",
    verb: "Remember",
    title: "Memory that outlives every session",
    body: "Combine PostgreSQL pgvector embeddings with full-text recall and compiled project context packets. Repository rules in AGENTS.md and SKILL.md stay hashed and synced automatically.",
    spec: "SQLite default or Postgres + pgvector",
  },
  {
    num: "03",
    verb: "Survive",
    title: "Durable builds that outlast restarts",
    body: "Every worker build, check loop, and Human Gate runs as a step-journaled Restate workflow. Suspended review cards hold zero RAM overnight until you approve or iterate in the morning.",
    spec: "Restate Virtual Objects + 3-strike Loop-Breaker",
  },
  {
    num: "04",
    verb: "See",
    title: "Glass telemetry, never a black box",
    body: "Inspect live vertical Step Rails, steer active runs mid-flight, and expand QuickJS-WASM Code Mode tool traces. Track waiting cards with native iOS Web Push and OSC 7501 terminal indicators.",
    spec: "AG-UI SSE · Web Push · OSC 7501",
  },
  {
    num: "05",
    verb: "Command",
    title: "One static binary and a native-feel PWA",
    body: "Move seamlessly across Stream, Inbox, and Projects from your phone or terminal. Inline ghost-text autocomplete runs locally with zero cloud burn, and pantheon api discovers every endpoint live.",
    spec: "Bubble Tea TUI + OpenAPI 3.1 CLI",
  },
  {
    num: "06",
    verb: "Own",
    title: "Sovereign execution on your metal",
    body: "Deploy a single Apache-2.0 Go binary inside your own cluster with zero telemetry. Inline scripts run inside a 64 MiB QuickJS-WASM sandbox, and workers run in hardened non-root Kubernetes Jobs.",
    spec: "Apache-2.0 · QuickJS-WASM · SLSA provenance",
  },
];

interface LandingPageProps {
  onNavigate: (path: string) => void;
}

export const LandingPage: React.FC<LandingPageProps> = ({ onNavigate }) => {
  const [phraseIdx, setPhraseIdx] = useState<number>(() => {
    if (typeof window !== "undefined" && window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      return HERO_PHRASES.length - 1;
    }
    return 0;
  });
  const [installTab, setInstallTab] = useState(INSTALL_TABS[0].id);
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (phraseIdx >= HERO_PHRASES.length - 1) return;
    const timer = window.setTimeout(() => {
      setPhraseIdx((cur) => Math.min(HERO_PHRASES.length - 1, cur + 1));
    }, 2400);
    return () => window.clearTimeout(timer);
  }, [phraseIdx]);

  const activeInstall = INSTALL_TABS.find((t) => t.id === installTab) || INSTALL_TABS[0];
  const isFinalPhrase = phraseIdx === HERO_PHRASES.length - 1;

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
    <div className="bg-[#07080b] text-[#f4f4f6]">
      {/* Monumental Full-Bleed Edge-to-Edge Oculus Hero */}
      <section className="relative w-full min-h-[84vh] flex flex-col justify-center overflow-hidden">
        <img
          src="/hero-backdrop.jpg"
          alt=""
          aria-hidden="true"
          className="absolute inset-0 w-full h-full object-cover object-center opacity-75 select-none pointer-events-none"
        />
        {/* Seamless top, bottom, and radial obsidian vignettes */}
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 bg-gradient-to-b from-[#07080b]/85 via-[#07080b]/35 to-[#07080b]"
        />
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0"
          style={{
            background:
              "radial-gradient(ellipse 75% 60% at 50% 42%, rgba(7, 8, 11, 0.12) 0%, rgba(7, 8, 11, 0.72) 72%, rgba(7, 8, 11, 0.96) 100%)",
          }}
        />

        <div className="relative z-10 mx-auto w-full max-w-5xl px-4 sm:px-6 pt-28 sm:pt-36 pb-16 sm:pb-24 text-center">
          <div className="animate-rise flex flex-col items-center">
            {/* Quiet Obsidian-Glass Eyebrow Pill */}
            <div className="inline-flex items-center rounded-full border border-white/10 bg-white/[0.04] backdrop-blur-md px-3.5 py-1 text-xs text-[#b4bccb]">
              Open-Source · Kubernetes-Native · Apache-2.0
            </div>

            {/* Massive Centered Headline */}
            <h1 className="mt-7 text-4xl sm:text-6xl lg:text-[4.5rem] tracking-[-0.03em] leading-[1.06]">
              <span className="block font-display font-semibold text-[#f4f4f6]">Pantheon is</span>
              <span className="block min-h-[1.25em] mt-1">
                <span
                  key={phraseIdx}
                  className={`animate-phrase inline-block font-serif-accent italic font-normal tracking-[-0.015em] ${
                    isFinalPhrase
                      ? "text-[#22d3ee]"
                      : "bg-gradient-to-b from-[#f4f4f6] to-[#9fb6c8] bg-clip-text text-transparent"
                  }`}
                >
                  {HERO_PHRASES[phraseIdx]}
                </span>
              </span>
            </h1>

            {/* Subtle Clickable Phrase Indicators */}
            <div className="mt-5 flex items-center justify-center gap-2" aria-label="Pantheon motto sequence">
              {HERO_PHRASES.map((p, idx) => (
                <button
                  key={p}
                  type="button"
                  onClick={() => setPhraseIdx(idx)}
                  aria-label={`Show motto: Pantheon is ${p}`}
                  className={`h-1.5 rounded-full transition-all duration-300 cursor-pointer ${
                    idx === phraseIdx
                      ? "w-8 bg-[#22d3ee]"
                      : "w-2.5 bg-white/20 hover:bg-white/40"
                  }`}
                />
              ))}
            </div>

            {/* Crisp 1-Sentence Human Lead */}
            <p className="mt-6 max-w-2xl text-base sm:text-lg leading-relaxed text-[#b4bccb]">
              One sovereign workspace that unites every frontier model, remembers every project, and finishes real engineering work while you sleep.
            </p>

            {/* Centered CTA Strip */}
            <div className="mt-8 flex flex-wrap items-center justify-center gap-3">
              <button
                type="button"
                onClick={() => onNavigate("/docs")}
                className="inline-flex items-center gap-2 rounded-lg bg-[#22d3ee] text-[#061318] font-semibold text-sm px-5 py-3 hover:bg-[#38dcf4] shadow-[0_0_32px_rgba(34,211,238,0.22)] transition-all cursor-pointer"
              >
                Get Started
                <ArrowRight className="w-4 h-4" />
              </button>
              <button
                type="button"
                onClick={() => onNavigate("/api")}
                className="inline-flex items-center gap-2 rounded-lg border border-white/[0.12] bg-[#0c0e15]/80 backdrop-blur-md text-[#f4f4f6] font-medium text-sm px-5 py-3 hover:border-[#22d3ee]/50 hover:bg-[#131722] transition-all cursor-pointer"
              >
                API Reference
              </button>
              <a
                href="https://github.com/janpuc/pantheon"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1.5 rounded-lg px-4 py-3 text-sm text-[#9aa3b2] hover:text-[#f4f4f6] transition-colors"
              >
                GitHub
                <ExternalLink className="w-3.5 h-3.5" />
              </a>
            </div>

            {/* Centered Floating Obsidian-Glass Install Bar */}
            <div className="mt-10 w-full max-w-2xl mx-auto rounded-xl border border-white/[0.1] bg-[#0c0e15]/85 backdrop-blur-xl shadow-[0_24px_80px_rgba(0,0,0,0.65),inset_0_1px_0_rgba(255,255,255,0.06)] overflow-hidden text-left">
              <div className="flex items-center justify-between gap-2 border-b border-white/[0.08] px-3 py-2">
                <div className="flex items-center gap-1 overflow-x-auto">
                  {INSTALL_TABS.map((t) => {
                    const active = t.id === activeInstall.id;
                    return (
                      <button
                        key={t.id}
                        type="button"
                        onClick={() => {
                          setInstallTab(t.id);
                          setCopied(false);
                        }}
                        className={`rounded-md px-2.5 py-1 text-xs font-mono transition-colors cursor-pointer ${
                          active
                            ? "bg-[#181c28] text-[#f4f4f6] ring-1 ring-white/[0.08]"
                            : "text-[#8b92a1] hover:text-[#f4f4f6]"
                        }`}
                      >
                        {t.label}
                      </button>
                    );
                  })}
                </div>
                <button
                  type="button"
                  onClick={() => void copyCommand()}
                  className="inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-mono text-[#8b92a1] hover:text-[#22d3ee] hover:bg-white/[0.04] transition-colors cursor-pointer shrink-0"
                >
                  {copied ? (
                    <>
                      <Check className="w-3.5 h-3.5 text-[#22d3ee]" />
                      <span className="text-[#22d3ee]">Copied</span>
                    </>
                  ) : (
                    <>
                      <Copy className="w-3.5 h-3.5" />
                      <span>Copy</span>
                    </>
                  )}
                </button>
              </div>
              <div className="px-4 py-3.5 overflow-x-auto">
                <code className="font-mono text-xs sm:text-sm text-[#f4f4f6] whitespace-nowrap">
                  <span className="text-[#22d3ee] select-none mr-2.5">$</span>
                  {activeInstall.command}
                </code>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* Interactive 3-Surface Product Showcase Stage */}
      <div className="pt-6 sm:pt-10">
        <ProductStage />
      </div>

      {/* Architectural Bento Pillar Grid (#1 Unite -> #6 Own) */}
      <section className="mx-auto max-w-6xl px-4 sm:px-6 py-16 sm:py-24 border-t border-white/[0.07]">
        <div className="max-w-2xl">
          <h2 className="font-display text-2xl sm:text-4xl font-semibold tracking-[-0.025em] text-[#f4f4f6]">
            Six pillars built for autonomous engineering
          </h2>
          <p className="mt-3 text-sm sm:text-base text-[#8b92a1] leading-relaxed">
            Every layer stays inside one self-hosted control plane with explicit boundaries, inspectable state, and zero cloud lock-in.
          </p>
        </div>

        <div className="mt-12 grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-5">
          {PILLARS.map((pillar) => (
            <div
              key={pillar.num}
              className="bento-card flex flex-col justify-between rounded-xl border border-white/[0.08] bg-[#0c0e15]/85 p-6 sm:p-7 hover:border-[#22d3ee]/30 transition-all duration-200"
            >
              <div>
                <div className="flex items-baseline justify-between gap-2">
                  <span className="font-display text-xl font-semibold tracking-[-0.02em] text-[#f4f4f6]">
                    {pillar.verb}
                  </span>
                  <span className="font-mono text-xs text-[#22d3ee]/80">{pillar.num}</span>
                </div>
                <h3 className="mt-3 font-display text-base font-medium text-[#f4f4f6]">
                  {pillar.title}
                </h3>
                <p className="mt-2.5 text-sm leading-relaxed text-[#8b92a1]">
                  {pillar.body}
                </p>
              </div>
              <div className="mt-6 pt-4 border-t border-white/[0.06]">
                <span className="inline-block rounded-md border border-white/[0.07] bg-[#07080b] px-2.5 py-1 font-mono text-[11px] text-[#9aa3b2]">
                  {pillar.spec}
                </span>
              </div>
            </div>
          ))}
        </div>
      </section>

      {/* Closing Action Band */}
      <section className="mx-auto max-w-6xl px-4 sm:px-6 pb-20 sm:pb-24">
        <div className="rounded-2xl border border-white/[0.09] bg-[#0c0e15] px-6 py-10 sm:px-10 sm:py-12 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-8 shadow-[inset_0_1px_0_rgba(255,255,255,0.06)]">
          <div className="max-w-xl">
            <h2 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.02em] text-[#f4f4f6]">
              Deploy on your cluster in minutes
            </h2>
            <p className="mt-2.5 text-sm sm:text-base text-[#8b92a1]">
              Start locally with SQLite or install the OCI Helm chart with PostgreSQL, Restate, and your OpenAPI 3.1 CLI.
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-3 shrink-0">
            <button
              type="button"
              onClick={() => onNavigate("/docs/quickstart")}
              className="inline-flex items-center gap-2 rounded-lg bg-[#22d3ee] text-[#061318] font-semibold text-sm px-5 py-3 hover:bg-[#38dcf4] transition-colors cursor-pointer"
            >
              Quickstart Guide
              <ArrowRight className="w-4 h-4" />
            </button>
            <a
              href="/openapi.json"
              className="inline-flex items-center gap-2 rounded-lg border border-white/[0.12] bg-[#07080b] px-4 py-3 font-mono text-xs text-[#f4f4f6] hover:border-[#22d3ee]/50 transition-colors"
            >
              openapi.json
            </a>
          </div>
        </div>
      </section>
    </div>
  );
};
