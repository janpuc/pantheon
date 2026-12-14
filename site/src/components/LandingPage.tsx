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

function lerp(a: number, b: number, t: number): number {
  return a + (b - a) * t;
}

function smoothstep(t: number): number {
  const c = Math.max(0, Math.min(1, t));
  return c * c * (3 - 2 * c);
}

function computeCameraState(pageP: number): {
  scale: number;
  shift: number;
  opacity: number;
  beam: number;
} {
  const p = Math.max(0, Math.min(1, pageP));
  if (p <= 0.14) {
    const t = p / 0.14;
    const s = smoothstep(t);
    return {
      scale: lerp(1.0, 1.16, t),
      shift: lerp(0.0, -1.8, t),
      opacity: lerp(0.8, 0.3, s),
      beam: lerp(0.36, 0.58, s),
    };
  }
  if (p <= 0.84) {
    const t = (p - 0.14) / 0.7;
    // Gentle atmospheric trough through Act II so coffered arches loom clearly without hurting legibility.
    const op = t < 0.5 ? lerp(0.3, 0.26, smoothstep(t * 2)) : lerp(0.26, 0.32, smoothstep((t - 0.5) * 2));
    return {
      scale: lerp(1.16, 1.44, t),
      shift: lerp(-1.8, -6.0, t),
      opacity: op,
      beam: lerp(0.58, 0.44, t),
    };
  }
  const t = smoothstep((p - 0.84) / 0.16);
  return {
    scale: lerp(1.44, 1.26, t),
    shift: lerp(-6.0, -3.2, t),
    opacity: lerp(0.32, 0.62, t),
    beam: lerp(0.44, 0.72, t),
  };
}

function handleSheenMove(e: React.MouseEvent<HTMLElement>) {
  const rect = e.currentTarget.getBoundingClientRect();
  e.currentTarget.style.setProperty("--mx", `${e.clientX - rect.left}px`);
  e.currentTarget.style.setProperty("--my", `${e.clientY - rect.top}px`);
}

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
      onMouseMove={handleSheenMove}
      className={`basalt-sheen w-full max-w-2xl mx-auto rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim overflow-hidden text-left ${className}`}
    >
      <div className="flex items-center justify-between gap-2 border-b border-[var(--hairline)] px-2 sm:px-3 py-1.5 sm:py-2">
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
      <div className="px-3 sm:px-4 py-2 sm:py-3.5 bg-[var(--stone-0)]/85 overflow-x-auto">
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
  const cameraRef = useRef<HTMLDivElement | null>(null);
  const heroRef = useRef<HTMLElement | null>(null);
  const climaxRef = useRef<HTMLElement | null>(null);
  const rafRef = useRef<number | null>(null);
  const parallaxRef = useRef<{ tx: number; ty: number; cx: number; cy: number; raf: number | null }>({
    tx: 0,
    ty: 0,
    cx: 0,
    cy: 0,
    raf: null,
  });

  useEffect(() => {
    const reduced = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (reduced) {
      if (cameraRef.current) {
        cameraRef.current.style.setProperty("--cam-scale", "1");
        cameraRef.current.style.setProperty("--cam-shift", "0%");
        cameraRef.current.style.setProperty("--cam-opacity", "0.45");
        cameraRef.current.style.setProperty("--beam-opacity", "0.45");
        cameraRef.current.style.setProperty("--px", "0px");
        cameraRef.current.style.setProperty("--py", "0px");
      }
      if (heroRef.current) {
        heroRef.current.style.setProperty("--hero-p", "1");
        heroRef.current.style.setProperty("--cue-fade", "0");
      }
      if (climaxRef.current) {
        climaxRef.current.style.setProperty("--climax-p", "1");
      }
      return;
    }

    const update = () => {
      rafRef.current = null;
      const vh = Math.max(1, window.innerHeight);
      const docScrollable = Math.max(1, document.documentElement.scrollHeight - vh);
      const pageP = Math.max(0, Math.min(1, window.scrollY / docScrollable));

      if (cameraRef.current) {
        const cam = computeCameraState(pageP);
        cameraRef.current.style.setProperty("--cam-scale", cam.scale.toFixed(4));
        cameraRef.current.style.setProperty("--cam-shift", `${cam.shift.toFixed(3)}%`);
        cameraRef.current.style.setProperty("--cam-opacity", cam.opacity.toFixed(4));
        cameraRef.current.style.setProperty("--beam-opacity", cam.beam.toFixed(4));
      }

      if (heroRef.current) {
        const rect = heroRef.current.getBoundingClientRect();
        const heroP = Math.max(0, Math.min(1, -rect.top / Math.max(1, rect.height * 0.85)));
        const cueFade = Math.max(0, Math.min(1, window.scrollY / 40));
        heroRef.current.style.setProperty("--hero-p", Math.max(0.28, heroP).toFixed(4));
        heroRef.current.style.setProperty("--beam-opacity", (0.34 + heroP * 0.66).toFixed(4));
        heroRef.current.style.setProperty("--cue-fade", cueFade.toFixed(4));
      }

      if (climaxRef.current) {
        const rect = climaxRef.current.getBoundingClientRect();
        const startY = vh * 0.94;
        const endY = vh * 0.24;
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

    // Smooth damped desktop pointer micro-parallax (+-6px via rAF) composed into the fixed dome camera.
    const isPointerFine = window.matchMedia("(pointer: fine)").matches;
    const pState = parallaxRef.current;

    const tickParallax = () => {
      pState.raf = null;
      pState.cx += (pState.tx - pState.cx) * 0.12;
      pState.cy += (pState.ty - pState.cy) * 0.12;
      if (cameraRef.current) {
        cameraRef.current.style.setProperty("--px", `${pState.cx.toFixed(2)}px`);
        cameraRef.current.style.setProperty("--py", `${pState.cy.toFixed(2)}px`);
      }
      if (Math.abs(pState.tx - pState.cx) > 0.04 || Math.abs(pState.ty - pState.cy) > 0.04) {
        pState.raf = window.requestAnimationFrame(tickParallax);
      }
    };

    const onPointerMove = (e: MouseEvent) => {
      const nx = (e.clientX / Math.max(1, window.innerWidth)) * 2 - 1;
      const ny = (e.clientY / Math.max(1, window.innerHeight)) * 2 - 1;
      pState.tx = -nx * 6;
      pState.ty = -ny * 6;
      if (pState.raf === null) {
        pState.raf = window.requestAnimationFrame(tickParallax);
      }
    };

    if (isPointerFine) {
      window.addEventListener("mousemove", onPointerMove, { passive: true });
    }

    return () => {
      window.removeEventListener("scroll", schedule);
      window.removeEventListener("resize", schedule);
      if (isPointerFine) {
        window.removeEventListener("mousemove", onPointerMove);
      }
      if (rafRef.current !== null) {
        window.cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }
      if (pState.raf !== null) {
        window.cancelAnimationFrame(pState.raf);
        pState.raf = null;
      }
    };
  }, []);

  return (
    <div className="relative overflow-x-clip text-[var(--ink-primary)]">
      {/* SINGLE CONTINUOUS FIXED CAMERA BACKDROP ACROSS ALL THREE ACTS */}
      <div
        ref={cameraRef}
        aria-hidden="true"
        className="fixed inset-0 z-0 pointer-events-none overflow-hidden bg-[#07080b]"
      >
        <img
          src="/hero-backdrop.jpg"
          alt=""
          className="oculus-camera-img absolute inset-0 w-full h-full object-cover object-center select-none"
        />
        <div className="oculus-volumetric-beam absolute inset-0" />
        <div className="absolute inset-0 bg-gradient-to-b from-[#07080b]/82 via-[#07080b]/28 to-[#07080b]/88" />
        <div
          className="absolute inset-0"
          style={{
            background:
              "radial-gradient(ellipse 76% 62% at 50% 42%, rgba(7, 8, 11, 0.10) 0%, rgba(7, 8, 11, 0.68) 72%, rgba(7, 8, 11, 0.94) 100%)",
          }}
        />
      </div>

      {/* ALL THREE ACTS FLOAT ABOVE THE CONTINUOUS APPROACHING DOME */}
      <div className="relative z-10">
        {/* ACT I: THE THRESHOLD (Immediately Actionable Frame 1) */}
        <section
          ref={heroRef}
          className="relative w-full min-h-[100svh] sm:min-h-[92svh] overflow-hidden flex flex-col justify-between bg-transparent"
        >
          <div className="relative z-10 mx-auto w-full max-w-5xl px-4 sm:px-6 pt-20 sm:pt-32 pb-4 sm:pb-8 flex-1 flex flex-col items-center justify-center text-center">
            <div className="animate-rise w-full flex flex-col items-center">
              <h1 className="font-display font-semibold text-[2.1rem] sm:text-6xl lg:text-[4.5rem] tracking-[-0.03em] leading-[1.08] sm:leading-[1.06]">
                <span className="block text-[#f2f4f8]">Pantheon is</span>
                <span className="block mt-1.5">
                  <span className="text-[#9ba3b4]">the </span>
                  <span className="text-[#f2f4f8]">mind</span>
                  <span className="text-[#9ba3b4]">, the </span>
                  <span className="text-[#f2f4f8]">voice</span>
                  <span className="text-[#9ba3b4]">, and the </span>
                  <span className="text-[#f2f4f8]">hands</span>
                  <span className="text-[#9ba3b4]">.</span>
                </span>
              </h1>

              <p className="mt-4 sm:mt-6 max-w-2xl text-sm sm:text-lg leading-relaxed text-[var(--ink-secondary)]">
                A self-hosted Kubernetes workspace that routes across your models, remembers your projects, and finishes real engineering work while you sleep.
              </p>

              {/* Primary CTA Strip */}
              <div className="mt-5 sm:mt-8 flex flex-wrap items-center justify-center gap-2 sm:gap-3">
                <Button
                  variant="primary"
                  size="md"
                  onClick={() => onNavigate("/docs")}
                  className="h-9 sm:h-11 px-3.5 sm:px-5 text-xs sm:text-sm"
                >
                  <span>Get Started</span>
                  <ArrowRight className="w-3.5 h-3.5 sm:w-4 sm:h-4" />
                </Button>
                <Button
                  variant="secondary"
                  size="md"
                  onClick={() => onNavigate("/api")}
                  className="h-9 sm:h-11 px-3.5 sm:px-5 text-xs sm:text-sm"
                >
                  <span className="sm:hidden">API</span>
                  <span className="hidden sm:inline">API Reference</span>
                </Button>
                <a
                  href="https://github.com/janpuc/pantheon"
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex items-center gap-1.5 h-9 sm:h-11 rounded-[2px] px-2.5 sm:px-4 text-xs sm:text-sm text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120"
                >
                  <span>GitHub</span>
                  <ExternalLink className="w-3.5 h-3.5" />
                </a>
              </div>

              <InstallBar className="mt-5 sm:mt-10" />
            </div>
          </div>

          {/* Vertical 1px Oculus Light Thread + Whisper-Quiet Scroll Cue */}
          <div aria-hidden="true" className="relative z-10 flex flex-col items-center pointer-events-none">
            <div className="relative flex items-start justify-center">
              <div className="relative w-px h-10 sm:h-20 bg-white/[0.09] overflow-hidden">
                <div className="oculus-thread-fill absolute inset-0 bg-[var(--oculus)]" />
              </div>
              <span className="oculus-scroll-cue absolute left-4 top-0 whitespace-nowrap font-mono text-[10px] tracking-[0.04em] text-[var(--ink-muted)]">
                Scroll to descend
              </span>
            </div>
          </div>
        </section>

        {/* ACT II: THE FIVE SCROLL-DRIVEN ARCHITECTURE CHAPTERS */}
        <OculusDescent />

        {/* ACT III: MONUMENTAL CLOSING SANCTUARY */}
        <section
          id="act-for-you"
          ref={climaxRef}
          className="relative w-full min-h-[82svh] sm:min-h-[88svh] overflow-hidden border-t border-[var(--hairline)] bg-gradient-to-b from-[#07080b]/55 via-transparent to-[#07080b]/78 flex flex-col justify-between scroll-mt-16"
        >
          {/* Incoming Vertical Oculus Thread */}
          <div aria-hidden="true" className="relative z-10 flex justify-center pointer-events-none">
            <div className="relative w-px h-14 sm:h-28 bg-white/[0.08] overflow-hidden">
              <div className="oculus-climax-thread absolute inset-0 bg-gradient-to-b from-[var(--oculus)] to-[var(--oculus)]/20" />
            </div>
          </div>

          <div className="relative z-10 mx-auto w-full max-w-4xl px-4 sm:px-6 pt-6 pb-16 sm:pb-28 flex-1 flex flex-col items-center justify-center text-center">
            <div className="oculus-climax-reveal">
              <h2 className="font-display font-semibold text-[2.6rem] sm:text-6xl lg:text-[4.5rem] leading-[1.06]">
                <span className="block text-[#f2f4f8]">Pantheon is</span>
                <span className="block mt-1.5 text-[var(--oculus)]">for you.</span>
              </h2>
              <p className="mt-4 sm:mt-5 max-w-xl mx-auto text-sm sm:text-base text-[var(--ink-secondary)] leading-relaxed">
                Start locally in two minutes with SQLite, or install the OCI Helm chart on your Kubernetes cluster.
              </p>
            </div>

            <InstallBar className="mt-7 sm:mt-10" />

            <div className="mt-6 sm:mt-8 flex flex-wrap items-center justify-center gap-2.5 sm:gap-3">
              <Button
                variant="primary"
                size="md"
                onClick={() => onNavigate("/docs")}
                className="h-10 sm:h-11 px-4 sm:px-5 text-xs sm:text-sm"
              >
                <span>Read the Docs</span>
                <ArrowRight className="w-4 h-4" />
              </Button>
              <Button
                variant="secondary"
                size="md"
                onClick={() => onNavigate("/api")}
                className="h-10 sm:h-11 px-4 sm:px-5 text-xs sm:text-sm"
              >
                <span className="sm:hidden">API</span>
                <span className="hidden sm:inline">API Reference</span>
              </Button>
              <a
                href="https://github.com/janpuc/pantheon"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1.5 h-10 sm:h-11 rounded-[2px] px-3 sm:px-4 text-xs sm:text-sm text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120"
              >
                <span>GitHub</span>
                <ExternalLink className="w-3.5 h-3.5" />
              </a>
            </div>
          </div>
        </section>
      </div>
    </div>
  );
};
