import React, { useEffect, useState } from "react";
import { ArrowRight, Check, Copy, ExternalLink } from "lucide-react";
import { Button, SegmentedTabs } from "@pantheon/ui";
import { ProductStage } from "./ProductStage";

const HERO_PHRASES = [
  "every frontier mind, united.",
  "memory that never forgets.",
  "work that outlasts the night.",
  "visible, never a black box.",
  "sovereign, on your metal.",
  "for you.",
];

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
  const [phraseIdx, setPhraseIdx] = useState<number>(() => {
    if (typeof window !== "undefined" && window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      return HERO_PHRASES.length - 1;
    }
    return 0;
  });
  const [installTab, setInstallTab] = useState<InstallId>("curl");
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
    <div className="bg-[var(--stone-0)] text-[var(--ink-primary)]">
      {/* Full-Bleed Oculus Hero */}
      <section className="relative w-full min-h-[82vh] flex flex-col justify-center overflow-hidden">
        <img
          src="/hero-backdrop.jpg"
          alt=""
          aria-hidden="true"
          className="absolute inset-0 w-full h-full object-cover object-center opacity-75 select-none pointer-events-none"
        />
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 bg-gradient-to-b from-[#07080b]/85 via-[#07080b]/40 to-[#07080b]"
        />
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0"
          style={{
            background:
              "radial-gradient(ellipse 75% 60% at 50% 42%, rgba(7, 8, 11, 0.14) 0%, rgba(7, 8, 11, 0.72) 72%, rgba(7, 8, 11, 0.96) 100%)",
          }}
        />

        <div className="relative z-10 mx-auto w-full max-w-5xl px-4 sm:px-6 pt-28 sm:pt-36 pb-16 sm:pb-24 text-center">
          <div className="animate-rise flex flex-col items-center">
            <h1 className="font-display font-semibold text-4xl sm:text-6xl lg:text-[4.25rem] tracking-[-0.03em] leading-[1.06]">
              <span className="block text-[var(--ink-primary)]">Pantheon is</span>
              <span className="block min-h-[1.2em] mt-1">
                <span
                  key={phraseIdx}
                  className={`animate-phrase inline-block ${
                    isFinalPhrase ? "text-[var(--oculus)]" : "text-[var(--ink-primary)]"
                  }`}
                >
                  {HERO_PHRASES[phraseIdx]}
                </span>
              </span>
            </h1>

            {/* Flat Architectural Cadence Bars */}
            <div className="mt-6 flex items-center justify-center gap-2" aria-label="Pantheon motto sequence">
              {HERO_PHRASES.map((p, idx) => (
                <button
                  key={p}
                  type="button"
                  onClick={() => setPhraseIdx(idx)}
                  aria-label={`Show motto: Pantheon is ${p}`}
                  className={`h-[2px] rounded-none transition-all duration-200 cursor-pointer ${
                    idx === phraseIdx
                      ? "w-10 bg-[var(--oculus)]"
                      : "w-4 bg-white/20 hover:bg-white/40"
                  }`}
                />
              ))}
            </div>

            <p className="mt-6 max-w-2xl text-base sm:text-lg leading-relaxed text-[var(--ink-secondary)]">
              A self-hosted Kubernetes workspace that routes across your models, remembers your projects, and runs durable builds while you are away.
            </p>

            {/* Action Strip */}
            <div className="mt-8 flex flex-wrap items-center justify-center gap-3">
              <Button variant="primary" size="md" onClick={() => onNavigate("/docs")} className="h-11 px-5 text-sm">
                <span>Get Started</span>
                <ArrowRight className="w-4 h-4" />
              </Button>
              <Button variant="secondary" size="md" onClick={() => onNavigate("/api")} className="h-11 px-5 text-sm">
                API Reference
              </Button>
              <a
                href="https://github.com/janpuc/pantheon"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1.5 h-11 rounded-[2px] px-4 text-sm text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120"
              >
                <span>GitHub</span>
                <ExternalLink className="w-3.5 h-3.5" />
              </a>
            </div>

            {/* Install Bar */}
            <div className="mt-10 w-full max-w-2xl mx-auto rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 basalt-rim overflow-hidden text-left">
              <div className="flex items-center justify-between gap-2 border-b border-[var(--hairline)] px-3 py-2">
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
              <div className="px-4 py-3.5 bg-[var(--stone-0)]/85 overflow-x-auto">
                <code className="font-mono text-xs sm:text-sm text-[var(--ink-primary)] whitespace-nowrap">
                  <span className="text-[var(--oculus)] select-none mr-2.5">$</span>
                  {activeInstall.command}
                </code>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* Interactive 3-Surface Product Stage */}
      <div className="pt-6 sm:pt-10">
        <ProductStage />
      </div>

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
