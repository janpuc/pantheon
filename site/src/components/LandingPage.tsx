import React, { useEffect, useState } from "react";
import { ArrowRight, Check, Copy, ExternalLink } from "lucide-react";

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

const CAPABILITIES = [
  {
    num: "01",
    verb: "Unite",
    title: "Every frontier mind, governed by role",
    body: "Route across flat-rate subscription CLIs and OpenAI-compatible gateways under one declarative policy. Pin your foreground voice for chat, fail over builders automatically when a pool hits 90% used, and keep local micro-tasks off cloud quotas.",
    detail: "roles.chat, code, fast, deep, review, microTask in Helm values",
  },
  {
    num: "02",
    verb: "Remember",
    title: "Hybrid memory that outlives every session",
    body: "Combine PostgreSQL pgvector embeddings with full-text tsvector recall and frozen compiled project contexts. Repo rules in AGENTS.md and SKILL.md stay hashed and synced automatically without bloating prompt windows.",
    detail: "SQLite zero-config default or PostgreSQL + pgvector + tsvector",
  },
  {
    num: "03",
    verb: "Survive",
    title: "Durable builds that outlast pod restarts",
    body: "Every worker build, verification loop, and Human Gate runs as a step-journaled Restate workflow. Loop-Breaker escalates stuck code automatically, while suspended review cards hold zero RAM until you decide in the morning.",
    detail: "Restate Virtual Objects, HumanGateWorkflow, and 3-strike escalation",
  },
  {
    num: "04",
    verb: "See",
    title: "Glass telemetry, never a black box",
    body: "Inspect live vertical Step Rails, steer active worker runs mid-flight, expand collapsible QuickJS-WASM Code Mode tool traces, receive native iOS Web Push alerts, and track waiting cards through native OSC 7501 terminal indicators.",
    detail: "AG-UI SSE stream, RFC 8291 Web Push, and OSC 7501 status protocol",
  },
  {
    num: "05",
    verb: "Command",
    title: "One static binary and a native-feel PWA",
    body: "Work across three calm views (Stream, Inbox, Projects and Brain) from your phone or terminal. Inline ghost-text autocomplete runs locally on roles.microTask, while pantheon api discovers every OpenAPI 3.1 operation live with typed flags.",
    detail: "Bubble Tea TUI with mouse clicks, remappable keybindings, and OpenAPI 3.1 CLI",
  },
  {
    num: "06",
    verb: "Own",
    title: "Sovereign execution on your own metal",
    body: "Run a single Apache-2.0 Go binary inside your Kubernetes cluster. Inline agent scripts execute inside a 64 MiB QuickJS-WASM sandbox, workers run in hardened non-root Kubernetes Jobs, and every release ships with SLSA build provenance.",
    detail: "Apache-2.0, QuickJS-WASM on wazero, non-root k8s-job workers, zero telemetry",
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
      {/* Monumental Full-Bleed Oculus Hero */}
      <section className="relative overflow-hidden border-b border-[#f4f4f6]/10">
        <div className="relative mx-auto max-w-6xl px-4 sm:px-6 pt-8 sm:pt-12">
          <div className="relative overflow-hidden border border-[#f4f4f6]/10 bg-[#07080b]">
            <img
              src="/banner.jpg"
              alt="Pantheon basalt coffered dome with oculus light shaft"
              className="w-full h-[240px] sm:h-[360px] lg:h-[430px] object-cover object-center opacity-92"
            />
            <div
              aria-hidden="true"
              className="pointer-events-none absolute inset-0 bg-gradient-to-b from-[#07080b]/15 via-transparent to-[#07080b]"
            />
            <div
              aria-hidden="true"
              className="pointer-events-none absolute inset-0 bg-gradient-to-r from-[#07080b]/45 via-transparent to-[#07080b]/45"
            />
          </div>
        </div>

        <div className="relative mx-auto max-w-5xl px-4 sm:px-6 -mt-8 sm:-mt-14 pb-16 sm:pb-24">
          <div className="animate-rise max-w-4xl">
            <h1 className="font-display text-3xl sm:text-5xl lg:text-[3.75rem] font-semibold tracking-[-0.03em] leading-[1.08] text-[#f4f4f6]">
              <span>Pantheon is </span>
              <span
                key={phraseIdx}
                className={`animate-phrase inline-block ${
                  isFinalPhrase ? "text-[#22d3ee]" : "text-[#f4f4f6]/90"
                }`}
              >
                {HERO_PHRASES[phraseIdx]}
              </span>
            </h1>

            <p className="mt-6 max-w-2xl text-base sm:text-lg leading-relaxed text-[#8b92a1]">
              A self-hosted Kubernetes AI operating system uniting your frontier subscriptions,
              durable Restate workflows, hybrid project memory, and sandboxed QuickJS-WASM Code Mode
              behind one calm interface.
            </p>

            {/* Quiet cadence selector dots */}
            <div className="mt-5 flex items-center gap-2" aria-label="Pantheon motto sequence">
              {HERO_PHRASES.map((p, idx) => (
                <button
                  key={p}
                  type="button"
                  onClick={() => setPhraseIdx(idx)}
                  aria-label={`Show motto: Pantheon is ${p}`}
                  className={`h-1 transition-all duration-300 cursor-pointer ${
                    idx === phraseIdx
                      ? "w-8 bg-[#22d3ee]"
                      : "w-3 bg-[#f4f4f6]/20 hover:bg-[#f4f4f6]/40"
                  }`}
                />
              ))}
            </div>

            {/* Primary CTA Strip */}
            <div className="mt-9 flex flex-wrap items-center gap-3">
              <button
                type="button"
                onClick={() => onNavigate("/docs")}
                className="inline-flex items-center gap-2 bg-[#22d3ee] text-[#061318] font-medium text-sm px-5 py-3 hover:bg-[#38dcf4] transition-colors cursor-pointer"
              >
                Read the Docs
                <ArrowRight className="w-4 h-4" />
              </button>
              <button
                type="button"
                onClick={() => onNavigate("/api")}
                className="inline-flex items-center gap-2 border border-[#f4f4f6]/18 bg-[#0d0f15] text-[#f4f4f6] font-medium text-sm px-5 py-3 hover:border-[#22d3ee]/60 transition-colors cursor-pointer"
              >
                API Reference
              </button>
              <a
                href="https://github.com/janpuc/pantheon"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-2 border border-[#f4f4f6]/12 px-5 py-3 text-sm text-[#8b92a1] hover:text-[#f4f4f6] hover:border-[#f4f4f6]/30 transition-colors"
              >
                GitHub
                <ExternalLink className="w-3.5 h-3.5" />
              </a>
            </div>

            {/* Tabbed 1-Click Copy Install Bar */}
            <div className="mt-10 border border-[#f4f4f6]/12 bg-[#0d0f15]">
              <div className="flex items-center justify-between border-b border-[#f4f4f6]/10 px-2 sm:px-3">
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
                        className={`px-3 py-2.5 text-xs font-mono transition-colors cursor-pointer border-b-2 -mb-px ${
                          active
                            ? "border-[#22d3ee] text-[#f4f4f6]"
                            : "border-transparent text-[#8b92a1] hover:text-[#f4f4f6]"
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
                  className="inline-flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-mono text-[#8b92a1] hover:text-[#22d3ee] transition-colors cursor-pointer shrink-0"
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
                  <span className="text-[#22d3ee] select-none mr-2">$</span>
                  {activeInstall.command}
                </code>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* Numbered Architectural Capability Showcase (#1 - #6) */}
      <section className="mx-auto max-w-5xl px-4 sm:px-6 py-20 sm:py-28">
        <div className="max-w-2xl">
          <h2 className="font-display text-2xl sm:text-4xl font-semibold tracking-[-0.025em] text-[#f4f4f6]">
            Six pillars built for autonomous engineering
          </h2>
          <p className="mt-3 text-sm sm:text-base text-[#8b92a1] leading-relaxed">
            Every layer stays inside one self-hosted control plane with explicit boundaries,
            inspectable state, and zero cloud lock-in.
          </p>
        </div>

        <div className="mt-14 divide-y divide-[#f4f4f6]/10 border-t border-b border-[#f4f4f6]/10">
          {CAPABILITIES.map((cap) => (
            <div
              key={cap.num}
              className="grid grid-cols-1 md:grid-cols-12 gap-5 md:gap-8 py-10 sm:py-12 items-start"
            >
              <div className="md:col-span-4 flex items-baseline gap-4">
                <span className="font-mono text-xs text-[#22d3ee] shrink-0">#{Number(cap.num)}</span>
                <h3 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.02em] text-[#f4f4f6]">
                  {cap.verb}
                </h3>
              </div>
              <div className="md:col-span-8 space-y-3">
                <div className="font-display text-lg font-medium text-[#f4f4f6]">
                  {cap.title}
                </div>
                <p className="text-sm sm:text-[0.95rem] leading-relaxed text-[#8b92a1]">
                  {cap.body}
                </p>
                <div className="pt-1 font-mono text-xs text-[#8b92a1]/80">
                  {cap.detail}
                </div>
              </div>
            </div>
          ))}
        </div>
      </section>

      {/* Closing Action Band */}
      <section className="border-t border-[#f4f4f6]/10 bg-[#0d0f15]">
        <div className="mx-auto max-w-5xl px-4 sm:px-6 py-16 sm:py-20 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-8">
          <div className="max-w-xl">
            <h2 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.02em] text-[#f4f4f6]">
              Deploy on your cluster in minutes
            </h2>
            <p className="mt-2.5 text-sm sm:text-base text-[#8b92a1]">
              Start locally with SQLite or install the OCI Helm chart with PostgreSQL, Restate, and
              your OpenAPI 3.1 CLI.
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-3 shrink-0">
            <button
              type="button"
              onClick={() => onNavigate("/docs/quickstart")}
              className="inline-flex items-center gap-2 bg-[#22d3ee] text-[#061318] font-medium text-sm px-5 py-3 hover:bg-[#38dcf4] transition-colors cursor-pointer"
            >
              Quickstart Guide
              <ArrowRight className="w-4 h-4" />
            </button>
            <a
              href="/openapi.json"
              className="inline-flex items-center gap-2 border border-[#f4f4f6]/15 px-4 py-3 font-mono text-xs text-[#f4f4f6] hover:border-[#22d3ee]/60 transition-colors"
            >
              openapi.json
            </a>
          </div>
        </div>
      </section>
    </div>
  );
};
