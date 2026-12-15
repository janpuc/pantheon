import { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { ExternalLink, Moon, Sun } from "lucide-react";
import { OculusBeam } from "@pantheon/ui";
import { LandingPage } from "./components/LandingPage";
import { DOC_TITLES } from "./data/docTitles";
import { clamp01, useRafScroll } from "./utils";

const DocsPage = lazy(() => import("./components/DocsPage").then((m) => ({ default: m.DocsPage })));
const ApiExplorerPage = lazy(() => import("./components/ApiExplorerPage").then((m) => ({ default: m.ApiExplorerPage })));

const normalizePath = (pathname: string) => pathname.replace(/\/+$/, "") || "/";

export function App() {
  const [path, setPath] = useState(() => normalizePath(window.location.pathname));
  const [scrolled, setScrolled] = useState(false);
  const [dark, setDark] = useState(() => {
    const saved = localStorage.getItem("pantheon_site_theme");
    return saved ? saved === "dark" : true;
  });
  const headerRef = useRef<HTMLElement | null>(null);

  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    localStorage.setItem("pantheon_site_theme", dark ? "dark" : "light");
  }, [dark]);

  useEffect(() => {
    const onPop = () => setPath(normalizePath(window.location.pathname));
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  useRafScroll(() => {
    const y = window.scrollY;
    setScrolled(y > 12);
    if (headerRef.current) {
      const docH = Math.max(1, document.documentElement.scrollHeight - window.innerHeight);
      headerRef.current.style.setProperty("--page-p", clamp01(y / docH).toFixed(4));
    }
  }, true, [path]);

  const navigate = useCallback((target: string) => {
    const next = normalizePath(target);
    if (next !== path) { window.history.pushState({}, "", next); setPath(next); }
    window.scrollTo({ top: 0, behavior: "instant" as ScrollBehavior });
  }, [path]);

  const isLanding = path === "/";
  const isDocs = path === "/docs" || path.startsWith("/docs/");
  const isApi = path === "/api";
  const docSlug = path.startsWith("/docs/") ? path.slice(6) : "quickstart";

  useEffect(() => {
    document.title = isLanding ? "Pantheon" : isApi ? "API Reference - Pantheon" : `${DOC_TITLES[docSlug] || "Quickstart"} - Pantheon Docs`;
  }, [isLanding, isApi, docSlug]);

  const headerClass = isLanding
    ? `fixed inset-x-0 top-0 z-40 border-b ${scrolled ? "border-[var(--hairline)] bg-[#07080b]/85 backdrop-blur-md" : "border-transparent bg-transparent"} text-[#f2f4f8] transition-colors duration-160`
    : "sticky top-0 z-40 border-b border-[var(--hairline)] bg-[var(--stone-0)]/90 backdrop-blur-md text-[var(--ink-primary)] transition-colors duration-160";
  const containerClass = isDocs ? "max-w-[90rem] px-4 sm:px-6 lg:px-8" : "max-w-6xl px-4 sm:px-6";

  return (
    <div className={`min-h-screen flex flex-col bg-[var(--stone-0)] text-[var(--ink-primary)] ${isLanding ? "dark" : ""}`}>
      <header ref={headerRef} className={headerClass}>
        <div className={`mx-auto ${containerClass} h-16 flex items-center justify-between gap-4`}>
          <button type="button" onClick={() => navigate("/")} className="inline-flex items-center gap-2.5 rounded-[2px] py-1 pr-2 cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)]">
            <img src="/icon.svg" alt="" className="w-7 h-7" />
            <span className="font-display font-semibold tracking-tight text-base">Pantheon</span>
          </button>

          <nav className="flex items-center gap-1 sm:gap-1.5">
            {([["Docs", "/docs", isDocs], ["API", "/api", isApi]] as const).map(([label, href, active]) => (
              <button
                key={label}
                type="button"
                onClick={() => navigate(href)}
                className={`rounded-[2px] px-3 py-1.5 text-sm transition-colors duration-120 cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] ${
                  active ? "bg-[var(--stone-2)] text-[var(--ink-primary)] font-medium border border-[var(--hairline-strong)]" : "border border-transparent text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]"
                }`}
              >
                {label}
              </button>
            ))}
            <a href="https://github.com/janpuc/pantheon" target="_blank" rel="noreferrer" className="hidden sm:inline-flex items-center gap-1.5 rounded-[2px] px-3 py-1.5 text-sm text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120">
              GitHub <ExternalLink className="w-3.5 h-3.5" />
            </a>
            {!isLanding && (
              <button type="button" onClick={() => setDark((d) => !d)} aria-label="Toggle color theme" title={dark ? "Switch to light theme" : "Switch to dark theme"} className="ml-1 inline-flex items-center justify-center w-8 h-8 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120 cursor-pointer">
                {dark ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />}
              </button>
            )}
          </nav>
        </div>
        {isLanding && (
          <div aria-hidden="true" className="hidden lg:block pointer-events-none absolute inset-x-0 bottom-0 h-px overflow-hidden">
            <div className="oculus-global-progress h-full w-full bg-[var(--oculus)]/65" />
          </div>
        )}
      </header>

      <main className="flex-1">
        <Suspense fallback={<div className="py-24"><OculusBeam variant="shaft" tone="oculus" label="Loading" /></div>}>
          {isDocs ? <DocsPage slug={docSlug} onNavigate={navigate} /> : isApi ? <ApiExplorerPage /> : <LandingPage onNavigate={navigate} />}
        </Suspense>
      </main>

      <footer className="relative z-20 border-t border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-secondary)]">
        <div className={`mx-auto ${containerClass} py-9 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-4 text-xs`}>
          <div className="flex items-center gap-2.5">
            <img src="/icon.svg" alt="" className="w-5 h-5" />
            <span className="font-mono text-[var(--ink-primary)]">pantheon.is</span>
            <span className="rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2 py-0.5 font-mono text-[10px]">Apache-2.0</span>
          </div>
          <div className="flex flex-wrap items-center gap-5">
            <button type="button" onClick={() => navigate("/docs")} className="hover:text-[var(--oculus)] transition-colors cursor-pointer">Docs</button>
            <button type="button" onClick={() => navigate("/api")} className="hover:text-[var(--oculus)] transition-colors cursor-pointer">API Reference</button>
            <a href="/openapi.json" className="font-mono hover:text-[var(--oculus)] transition-colors">openapi.json</a>
            <a href="/install.sh" className="font-mono hover:text-[var(--oculus)] transition-colors">install.sh</a>
            <a href="https://github.com/janpuc/pantheon" target="_blank" rel="noreferrer" className="hover:text-[var(--oculus)] transition-colors">GitHub</a>
          </div>
        </div>
      </footer>
    </div>
  );
}
