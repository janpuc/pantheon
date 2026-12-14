import React, { useEffect, useRef, useState } from "react";
import { ArrowRight, Check, Copy, ExternalLink } from "lucide-react";
import { Button, SegmentedTabs } from "@pantheon/ui";
import { OculusDescent } from "./OculusDescent";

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

const InstallBar: React.FC<{ className?: string }> = ({ className = "" }) => {
  const [installTab, setInstallTab] = useState<InstallId>("curl");
  const [copied, setCopied] = useState(false);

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
    <div
      className={`w-full max-w-2xl mx-auto rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 basalt-rim overflow-hidden text-left ${className}`}
    >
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
  );
};

interface LandingPageProps {
  onNavigate: (path: string) => void;
}

export const LandingPage: React.FC<LandingPageProps> = ({ onNavigate }) => {
  const heroRef = useRef<HTMLElement | null>(null);
  const climaxRef = useRef<HTMLElement | null>(null);
  const rafRef = useRef<number | null>(null);

  useEffect(() => {
    const reduced = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (reduced) {
      if (heroRef.current) {
        heroRef.current.style.setProperty("--dome-scale", "1");
        heroRef.current.style.setProperty("--dome-shift", "0%");
        heroRef.current.style.setProperty("--hero-p", "1");
        heroRef.current.style.setProperty("--beam-opacity", "1");
      }
      if (climaxRef.current) {
        climaxRef.current.style.setProperty("--climax-p", "1");
      }
      return;
    }

    const update = () => {
      rafRef.current = null;
      const vh = Math.max(1, window.innerHeight);

      if (heroRef.current) {
        const rect = heroRef.current.getBoundingClientRect();
        const heroP = Math.max(0, Math.min(1, -rect.top / Math.max(1, rect.height * 0.85)));
        heroRef.current.style.setProperty("--hero-p", Math.max(0.28, heroP).toFixed(4));
        heroRef.current.style.setProperty("--dome-scale", (1 + heroP * 0.12).toFixed(4));
        heroRef.current.style.setProperty("--dome-shift", `${(heroP * -2.2).toFixed(3)}%`);
        heroRef.current.style.setProperty("--beam-opacity", (0.4 + heroP * 0.6).toFixed(4));
      }

      if (climaxRef.current) {
        const rect = climaxRef.current.getBoundingClientRect();
        const startY = vh * 0.92;
        const endY = vh * 0.34;
        const climaxP = Math.max(0, Math.min(1, (startY - rect.top) / Math.max(1, startY - endY)));
        climaxRef.current.style.setProperty("--climax-p", climaxP.toFixed(4));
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
  }, []);

  return (
    <div className="bg-[var(--stone-0)] text-[var(--ink-primary)]">
      {/* ACT I: THE THRESHOLD (Immediately Actionable Frame 1) */}
      <section
        ref={heroRef}
        className="relative w-full min-h-[92svh] overflow-hidden flex flex-col justify-between"
      >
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

        <div className="relative z-10 mx-auto w-full max-w-5xl px-4 sm:px-6 pt-24 sm:pt-32 pb-8 flex-1 flex flex-col items-center justify-center text-center">
          <div className="animate-rise w-full flex flex-col items-center">
            <h1 className="font-display font-semibold text-[2.25rem] sm:text-6xl lg:text-[4.5rem] tracking-[-0.03em] leading-[1.06]">
              <span className="block text-[var(--ink-primary)]">Pantheon is</span>
              <span className="block mt-1.5 text-[var(--ink-primary)]">
                the mind, the voice, and the hands.
              </span>
            </h1>

            <p className="mt-5 sm:mt-6 max-w-2xl text-sm sm:text-lg leading-relaxed text-[var(--ink-secondary)]">
              A self-hosted Kubernetes workspace that routes across your models, remembers your projects, and finishes real engineering work while you sleep.
            </p>

            {/* Primary CTA Strip */}
            <div className="mt-6 sm:mt-8 flex flex-wrap items-center justify-center gap-2.5 sm:gap-3">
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

            <InstallBar className="mt-7 sm:mt-10" />
          </div>
        </div>

        {/* Vertical 1px Oculus Light Thread dropping directly into Act II */}
        <div aria-hidden="true" className="relative z-10 flex justify-center pointer-events-none">
          <div className="relative w-px h-14 sm:h-20 bg-white/[0.09] overflow-hidden">
            <div className="oculus-thread-fill absolute inset-0 bg-[var(--oculus)]" />
          </div>
        </div>
      </section>

      {/* ACT II: THE FIVE SCROLL-DRIVEN ARCHITECTURE CHAPTERS */}
      <OculusDescent />

      {/* ACT III: THE PERSONAL CLIMAX (CLOSING SANCTUARY) */}
      <section
        ref={climaxRef}
        className="relative w-full overflow-hidden border-t border-[var(--hairline)] bg-[var(--stone-0)]"
      >
        <img
          src="/hero-backdrop.jpg"
          alt=""
          aria-hidden="true"
          className="absolute inset-0 w-full h-full object-cover object-center opacity-25 select-none pointer-events-none"
        />
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 bg-gradient-to-b from-[#07080b] via-[#07080b]/70 to-[#07080b]"
        />

        {/* Incoming Vertical Oculus Thread terminating in the sanctuary */}
        <div aria-hidden="true" className="relative z-10 flex justify-center pointer-events-none">
          <div className="w-px h-16 sm:h-24 bg-gradient-to-b from-[var(--oculus)] to-transparent" />
        </div>

        <div className="relative z-10 mx-auto max-w-4xl px-4 sm:px-6 pt-6 pb-20 sm:pb-28 text-center">
          <div className="oculus-climax-reveal">
            <h2 className="font-display font-semibold text-4xl sm:text-6xl lg:text-[4.5rem] tracking-[-0.03em] leading-[1.06]">
              <span className="block text-[var(--ink-primary)]">Pantheon is</span>
              <span className="block mt-1 text-[var(--oculus)]">for you.</span>
            </h2>
            <p className="mt-5 max-w-xl mx-auto text-sm sm:text-base text-[var(--ink-secondary)] leading-relaxed">
              Start locally in two minutes with SQLite, or install the OCI Helm chart on your Kubernetes cluster.
            </p>
          </div>

          <InstallBar className="mt-9" />

          <div className="mt-8 flex flex-wrap items-center justify-center gap-3">
            <Button
              variant="primary"
              size="md"
              onClick={() => onNavigate("/docs")}
              className="h-11 px-5 text-sm"
            >
              <span>Read the Docs</span>
              <ArrowRight className="w-4 h-4" />
            </Button>
            <Button
              variant="secondary"
              size="md"
              onClick={() => onNavigate("/api")}
              className="h-11 px-5 text-sm"
            >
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
        </div>
      </section>
    </div>
  );
};
