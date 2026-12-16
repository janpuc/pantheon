import { useEffect, useRef, useState } from "react";
import { ArrowRight, Check, Copy, Cpu, ExternalLink, GitBranch, ShieldCheck, Terminal } from "lucide-react";
import { Button, SegmentedTabs } from "@pantheon/ui";
import { OculusDescent } from "./OculusDescent";
import { clamp01, handleSheenMove, useRafScroll } from "../utils";

type InstallId = "curl" | "mise" | "brew" | "helm";

const INSTALL_TABS: Array<{ id: InstallId; label: string; command: string }> = [
  { id: "curl", label: "curl", command: "curl -fsSL https://pantheon.is/install.sh | sh" },
  { id: "mise", label: "mise", command: "mise use -g github:janpuc/pantheon" },
  { id: "brew", label: "Homebrew", command: "brew tap janpuc/pantheon https://github.com/janpuc/pantheon && brew install pantheon" },
  { id: "helm", label: "Helm", command: "helm install pantheon oci://ghcr.io/janpuc/charts/pantheon --namespace ai --create-namespace" },
];

const V2_PILLARS = [
  {
    icon: GitBranch,
    eyebrow: "Two-Surface Architecture",
    title: "Stream + The Forge",
    description: "Replace pull request ceremony with a living jj Change Graph, built-in /git origins, 1-click Land to main, atomic jj undo, Freeze and Fork Here time-travel, and live X-Ray telemetry.",
    specs: ["jj Change Graph", "1-click Land / Undo", "Freeze + Fork Here", "Live X-Ray"],
  },
  {
    icon: ShieldCheck,
    eyebrow: "Modular Cluster Runtime",
    title: "Warm Sandboxes",
    description: "Claim pre-warmed SandboxWarmPool pods in roughly 0.3 to 0.9 seconds, mount modular Kubernetes ImageVolume toolchains read-only, share rootless BuildKit cache, and confine every worker with Linux Landlock LSM.",
    specs: ["SandboxWarmPool", "ImageVolume", "Rootless BuildKit", "Landlock LSM"],
  },
  {
    icon: Terminal,
    eyebrow: "Zero-Poll Realtime",
    title: "Modern Terminal Trinity",
    description: "Render tear-free DEC 2026 frames, native OSC 9;4 taskbar progress, OSC 99 desktop alerts, and Kitty Graphics inline previews over PostgreSQL LISTEN / NOTIFY and an embedded Wish SSH server.",
    specs: ["DEC 2026 + OSC 9;4", "Kitty Graphics", "LISTEN / NOTIFY", "Wish SSH + Git"],
  },
  {
    icon: Cpu,
    eyebrow: "Zero-Drop Fabric",
    title: "0ms Offline-First PWA",
    description: "Deduplicate artifacts and CRIU checkpoints with BLAKE3 blobs, optional Iroh P2P and HTTP/3 QUIC transport, RRF BM25 + pgvector Brain search, and WebAuthn PRF Passkeys with client-side E2EE.",
    specs: ["BLAKE3 + Iroh + H3", "RRF BM25 + pgvector", "IndexedDB 0ms Sync", "WebAuthn PRF"],
  },
];

const lerp = (a: number, b: number, t: number) => a + (b - a) * t;
const smoothstep = (t: number) => { const c = clamp01(t); return c * c * (3 - 2 * c); };

function computeCameraState(pageP: number) {
  const p = clamp01(pageP);
  if (p <= 0.14) {
    const t = p / 0.14;
    const s = smoothstep(t);
    return { scale: lerp(1.0, 1.16, t), shift: lerp(0.0, -1.8, t), opacity: lerp(0.8, 0.3, s), beam: lerp(0.36, 0.58, s) };
  }
  if (p <= 0.84) {
    const t = (p - 0.14) / 0.7;
    const opacity = t < 0.5 ? lerp(0.3, 0.26, smoothstep(t * 2)) : lerp(0.26, 0.32, smoothstep((t - 0.5) * 2));
    return { scale: lerp(1.16, 1.44, t), shift: lerp(-1.8, -6.0, t), opacity, beam: lerp(0.58, 0.44, t) };
  }
  const t = smoothstep((p - 0.84) / 0.16);
  return { scale: lerp(1.44, 1.26, t), shift: lerp(-6.0, -3.2, t), opacity: lerp(0.32, 0.62, t), beam: lerp(0.44, 0.72, t) };
}

function InstallBar({ className = "" }: { className?: string }) {
  const [installTab, setInstallTab] = useState<InstallId>("curl");
  const [copied, setCopied] = useState(false);
  const active = INSTALL_TABS.find((t) => t.id === installTab) || INSTALL_TABS[0];

  const copyCommand = async () => {
    try {
      await navigator.clipboard.writeText(active.command);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    } catch { /* ignore */ }
  };

  return (
    <div onMouseMove={handleSheenMove} className={`basalt-sheen w-full max-w-2xl mx-auto border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim overflow-hidden text-left ${className}`}>
      <div className="flex items-center justify-between gap-2 border-b border-[var(--hairline)] px-2 sm:px-3 py-1.5 sm:py-2">
        <div className="overflow-x-auto">
          <SegmentedTabs value={installTab} onChange={(next) => { setInstallTab(next); setCopied(false); }} ariaLabel="Install method" options={INSTALL_TABS.map((t) => ({ value: t.id, label: t.label }))} />
        </div>
        <Button variant="ghost" size="sm" onClick={() => void copyCommand()} className="shrink-0 font-mono">
          {copied ? <><Check className="w-3.5 h-3.5 text-[var(--oculus)]" /><span className="text-[var(--oculus)]">Copied</span></> : <><Copy className="w-3.5 h-3.5" /><span>Copy</span></>}
        </Button>
      </div>
      <div className="px-3 sm:px-4 py-2 sm:py-3.5 bg-[var(--stone-0)]/85 overflow-x-auto">
        <code className="font-mono text-xs sm:text-sm text-[var(--ink-primary)] whitespace-nowrap">
          <span className="text-[var(--oculus)] select-none mr-2.5">$</span>
          {active.command}
        </code>
      </div>
    </div>
  );
}

function CtaStrip({ primaryLabel, onNavigate, compact, className = "" }: { primaryLabel: string; onNavigate: (path: string) => void; compact?: boolean; className?: string }) {
  const btnCls = compact ? "h-9 sm:h-11 px-3.5 sm:px-5 text-xs sm:text-sm" : "h-10 sm:h-11 px-4 sm:px-5 text-xs sm:text-sm";
  const linkCls = compact ? "h-9 sm:h-11 px-2.5 sm:px-4" : "h-10 sm:h-11 px-3 sm:px-4";
  return (
    <div className={`flex flex-wrap items-center justify-center gap-2 sm:gap-3 ${className}`}>
      <Button variant="primary" size="md" onClick={() => onNavigate("/docs")} className={btnCls}>
        <span>{primaryLabel}</span>
        <ArrowRight className="w-3.5 h-3.5 sm:w-4 sm:h-4" />
      </Button>
      <Button variant="secondary" size="md" onClick={() => onNavigate("/api")} className={btnCls}>
        <span className="sm:hidden">API</span>
        <span className="hidden sm:inline">API Reference</span>
      </Button>
      <a href="https://github.com/janpuc/pantheon" target="_blank" rel="noreferrer" className={`inline-flex items-center gap-1.5 ${linkCls} text-xs sm:text-sm text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120`}>
        <span>GitHub</span>
        <ExternalLink className="w-3.5 h-3.5" />
      </a>
    </div>
  );
}

export function LandingPage({ onNavigate }: { onNavigate: (path: string) => void }) {
  const cameraRef = useRef<HTMLDivElement | null>(null);
  const heroRef = useRef<HTMLElement | null>(null);
  const climaxRef = useRef<HTMLElement | null>(null);
  const reduced = typeof window !== "undefined" && window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  useEffect(() => {
    if (!reduced) return;
    if (cameraRef.current) {
      Object.entries({ "--cam-scale": "1", "--cam-shift": "0%", "--cam-opacity": "0.45", "--beam-opacity": "0.45", "--px": "0px", "--py": "0px" }).forEach(([k, v]) => cameraRef.current!.style.setProperty(k, v));
    }
    heroRef.current?.style.setProperty("--hero-p", "1");
    heroRef.current?.style.setProperty("--cue-fade", "0");
    climaxRef.current?.style.setProperty("--climax-p", "1");
  }, [reduced]);

  useRafScroll(() => {
    const vh = Math.max(1, window.innerHeight);
    const pageP = clamp01(window.scrollY / Math.max(1, document.documentElement.scrollHeight - vh));
    if (cameraRef.current) {
      const cam = computeCameraState(pageP);
      cameraRef.current.style.setProperty("--cam-scale", cam.scale.toFixed(4));
      cameraRef.current.style.setProperty("--cam-shift", `${cam.shift.toFixed(3)}%`);
      cameraRef.current.style.setProperty("--cam-opacity", cam.opacity.toFixed(4));
      cameraRef.current.style.setProperty("--beam-opacity", cam.beam.toFixed(4));
    }
    if (heroRef.current) {
      const rect = heroRef.current.getBoundingClientRect();
      const heroP = clamp01(-rect.top / Math.max(1, rect.height * 0.85));
      heroRef.current.style.setProperty("--hero-p", Math.max(0.28, heroP).toFixed(4));
      heroRef.current.style.setProperty("--beam-opacity", (0.34 + heroP * 0.66).toFixed(4));
      heroRef.current.style.setProperty("--cue-fade", clamp01(window.scrollY / 40).toFixed(4));
    }
    if (climaxRef.current) {
      const rect = climaxRef.current.getBoundingClientRect();
      climaxRef.current.style.setProperty("--climax-p", clamp01((vh * 0.94 - rect.top) / Math.max(1, vh * 0.7)).toFixed(4));
    }
  }, !reduced);

  useEffect(() => {
    if (reduced || !window.matchMedia("(pointer: fine)").matches) return;
    const p = { tx: 0, ty: 0, cx: 0, cy: 0, raf: null as number | null };
    const tick = () => {
      p.raf = null;
      p.cx += (p.tx - p.cx) * 0.12;
      p.cy += (p.ty - p.cy) * 0.12;
      cameraRef.current?.style.setProperty("--px", `${p.cx.toFixed(2)}px`);
      cameraRef.current?.style.setProperty("--py", `${p.cy.toFixed(2)}px`);
      if (Math.abs(p.tx - p.cx) > 0.04 || Math.abs(p.ty - p.cy) > 0.04) p.raf = window.requestAnimationFrame(tick);
    };
    const onMove = (e: MouseEvent) => {
      p.tx = -((e.clientX / Math.max(1, window.innerWidth)) * 2 - 1) * 6;
      p.ty = -((e.clientY / Math.max(1, window.innerHeight)) * 2 - 1) * 6;
      if (p.raf === null) p.raf = window.requestAnimationFrame(tick);
    };
    window.addEventListener("mousemove", onMove, { passive: true });
    return () => { window.removeEventListener("mousemove", onMove); if (p.raf !== null) window.cancelAnimationFrame(p.raf); };
  }, [reduced]);

  return (
    <div className="relative overflow-x-clip text-[var(--ink-primary)]">
      <div ref={cameraRef} aria-hidden="true" className="fixed inset-0 z-0 pointer-events-none overflow-hidden bg-[#07080b]">
        <img src="/hero-backdrop.jpg" alt="" className="oculus-camera-img absolute inset-0 w-full h-full object-cover object-center select-none" />
        <div className="oculus-volumetric-beam absolute inset-0" />
        <div className="absolute inset-0 bg-gradient-to-b from-[#07080b]/82 via-[#07080b]/28 to-[#07080b]/88" />
        <div className="absolute inset-0" style={{ background: "radial-gradient(ellipse 76% 62% at 50% 42%, rgba(7, 8, 11, 0.10) 0%, rgba(7, 8, 11, 0.68) 72%, rgba(7, 8, 11, 0.94) 100%)" }} />
      </div>

      <div className="relative z-10">
        <section ref={heroRef} className="relative w-full min-h-[100svh] sm:min-h-[92svh] overflow-hidden flex flex-col justify-between bg-transparent">
          <div className="relative z-10 mx-auto w-full max-w-5xl px-4 sm:px-6 pt-20 sm:pt-32 pb-4 sm:pb-8 flex-1 flex flex-col items-center justify-center text-center">
            <div className="animate-rise w-full flex flex-col items-center">
              <h1 className="font-display font-semibold text-[2.1rem] sm:text-6xl lg:text-[4.5rem] tracking-[-0.03em] leading-[1.08] sm:leading-[1.06]">
                <span className="block text-[#f2f4f8]">Pantheon is</span>
                <span className="block mt-1.5">
                  <span className="text-[#9ba3b4]">the </span><span className="text-[#f2f4f8]">mind</span>
                  <span className="text-[#9ba3b4]">, the </span><span className="text-[#f2f4f8]">voice</span>
                  <span className="text-[#9ba3b4]">, and the </span><span className="text-[#f2f4f8]">hands</span>
                  <span className="text-[#9ba3b4]">.</span>
                </span>
              </h1>
              <p className="mt-4 sm:mt-6 max-w-2xl text-sm sm:text-lg leading-relaxed text-[var(--ink-secondary)]">
                A self-hosted Kubernetes AI operating system with two surfaces (Stream and The Forge), Landlock sandboxes claimed in under a second, a living jj Change Graph, and 0ms offline-first sync.
              </p>
              <CtaStrip primaryLabel="Get Started" onNavigate={onNavigate} compact className="mt-5 sm:mt-8" />
              <InstallBar className="mt-5 sm:mt-10" />
            </div>
          </div>

          <div aria-hidden="true" className="relative z-10 flex flex-col items-center pointer-events-none">
            <div className="relative flex items-start justify-center">
              <div className="relative w-px h-10 sm:h-20 bg-white/[0.09] overflow-hidden">
                <div className="oculus-thread-fill absolute inset-0 bg-[var(--oculus)]" />
              </div>
              <span className="oculus-scroll-cue absolute left-4 top-0 whitespace-nowrap font-mono text-[10px] tracking-[0.04em] text-[var(--ink-muted)]">Scroll to descend</span>
            </div>
          </div>
        </section>

        <OculusDescent />

        <section aria-label="Pantheon V2 architecture pillars" className="relative w-full border-t border-[var(--hairline)] bg-[#07080b]/62 py-16 sm:py-24">
          <div className="mx-auto max-w-6xl px-4 sm:px-6">
            <div className="max-w-2xl mb-10 sm:mb-12">
              <div className="font-mono text-xs text-[var(--oculus)] mb-2">Pantheon V2 Architecture</div>
              <h2 className="font-display text-2xl sm:text-4xl font-semibold tracking-[-0.025em] text-[var(--ink-primary)]">Built for verified change velocity on your own metal</h2>
              <p className="mt-3 text-sm sm:text-base leading-relaxed text-[var(--ink-secondary)]">
                Every layer from kernel confinement to browser storage runs inside your boundary with zero external forge lock-in and zero background polling.
              </p>
            </div>

            <div className="grid grid-cols-1 md:grid-cols-2 border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim divide-y md:divide-y-0 md:grid-rows-2">
              {V2_PILLARS.map((pillar, idx) => {
                const Icon = pillar.icon;
                const borderCls = [
                  idx % 2 === 1 ? "md:border-l md:border-[var(--hairline)]" : "",
                  idx >= 2 ? "md:border-t md:border-[var(--hairline)]" : "",
                ].join(" ");
                return (
                  <div key={pillar.title} onMouseMove={handleSheenMove} className={`basalt-sheen p-6 sm:p-7 flex flex-col justify-between gap-5 ${borderCls}`}>
                    <div className="space-y-3">
                      <div className="flex items-center justify-between gap-3">
                        <span className="font-mono text-[11px] text-[var(--oculus)]">{pillar.eyebrow}</span>
                        <Icon className="w-4 h-4 text-[var(--oculus)] shrink-0" />
                      </div>
                      <h3 className="font-display text-lg sm:text-xl font-semibold text-[var(--ink-primary)]">{pillar.title}</h3>
                      <p className="text-sm leading-relaxed text-[var(--ink-secondary)]">{pillar.description}</p>
                    </div>
                    <div className="flex flex-wrap gap-2 pt-3 border-t border-[var(--hairline)]">
                      {pillar.specs.map((spec) => (
                        <span key={spec} className="border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2 py-0.5 font-mono text-[11px] text-[var(--ink-secondary)]">
                          {spec}
                        </span>
                      ))}
                    </div>
                  </div>
                );
              })}
            </div>
          </div>
        </section>

        <section id="act-for-you" ref={climaxRef} className="relative w-full min-h-[82svh] sm:min-h-[88svh] overflow-hidden border-t border-[var(--hairline)] bg-gradient-to-b from-[#07080b]/55 via-transparent to-[#07080b]/78 flex flex-col justify-between scroll-mt-16">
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
                Start locally in two minutes with SQLite and built-in /git origins, or install the OCI Helm chart with WarmPools, Wish SSH, and Zero-Drop Fabric.
              </p>
            </div>
            <InstallBar className="mt-7 sm:mt-10" />
            <CtaStrip primaryLabel="Read the Docs" onNavigate={onNavigate} className="mt-6 sm:mt-8" />
          </div>
        </section>
      </div>
    </div>
  );
}
