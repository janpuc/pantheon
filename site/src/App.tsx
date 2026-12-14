import React, { useCallback, useEffect, useRef, useState } from "react";
import { ExternalLink, Moon, Sun } from "lucide-react";
import { LandingPage } from "./components/LandingPage";
import { DocsPage } from "./components/DocsPage";
import { ApiExplorerPage } from "./components/ApiExplorerPage";
import { getDocBySlug } from "./data/docs";

function normalizePath(pathname: string): string {
  const cleaned = pathname.replace(/\/+$/, "");
  return cleaned || "/";
}

export const App: React.FC = () => {
  const [path, setPath] = useState<string>(() => normalizePath(window.location.pathname));
  const [scrolled, setScrolled] = useState<boolean>(false);
  const [dark, setDark] = useState<boolean>(() => {
    const saved = localStorage.getItem("pantheon_site_theme");
    return saved ? saved === "dark" : true;
  });

  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    localStorage.setItem("pantheon_site_theme", dark ? "dark" : "light");
  }, [dark]);

  useEffect(() => {
    const onPop = () => setPath(normalizePath(window.location.pathname));
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  const headerRef = useRef<HTMLElement | null>(null);
  const progressRafRef = useRef<number | null>(null);

  useEffect(() => {
    const updateScroll = () => {
      progressRafRef.current = null;
      const y = window.scrollY;
      setScrolled(y > 12);
      if (headerRef.current) {
        const docH = Math.max(1, document.documentElement.scrollHeight - window.innerHeight);
        const pageP = Math.max(0, Math.min(1, y / docH));
        headerRef.current.style.setProperty("--page-p", pageP.toFixed(4));
      }
    };
    const onScroll = () => {
      if (progressRafRef.current !== null) return;
      progressRafRef.current = window.requestAnimationFrame(updateScroll);
    };
    updateScroll();
    window.addEventListener("scroll", onScroll, { passive: true });
    window.addEventListener("resize", onScroll, { passive: true });
    return () => {
      window.removeEventListener("scroll", onScroll);
      window.removeEventListener("resize", onScroll);
      if (progressRafRef.current !== null) {
        window.cancelAnimationFrame(progressRafRef.current);
        progressRafRef.current = null;
      }
    };
  }, [path]);

  const navigate = useCallback(
    (target: string) => {
      const next = normalizePath(target);
      if (next !== path) {
        window.history.pushState({}, "", next);
        setPath(next);
      }
      window.scrollTo({ top: 0, behavior: "instant" as ScrollBehavior });
    },
    [path]
  );

  const isLanding = path === "/";
  const isDocs = path === "/docs" || path.startsWith("/docs/");
  const isApi = path === "/api";
  const docSlug = path.startsWith("/docs/") ? path.slice("/docs/".length) : "quickstart";

  useEffect(() => {
    if (isLanding) document.title = "Pantheon";
    else if (isApi) document.title = "API Reference - Pantheon";
    else document.title = `${getDocBySlug(docSlug).title} - Pantheon Docs`;
  }, [isLanding, isApi, docSlug]);

  const headerClass = isLanding
    ? scrolled
      ? "fixed inset-x-0 top-0 z-40 border-b border-[var(--hairline)] bg-[#07080b]/85 backdrop-blur-md text-[#f2f4f8] transition-colors duration-160"
      : "fixed inset-x-0 top-0 z-40 border-b border-transparent bg-transparent text-[#f2f4f8] transition-colors duration-160"
    : "sticky top-0 z-40 border-b border-[var(--hairline)] bg-[var(--stone-0)]/90 backdrop-blur-md text-[var(--ink-primary)] transition-colors duration-160";

  return (
    <div
      className={`min-h-screen flex flex-col ${
        isLanding ? "dark bg-[var(--stone-0)] text-[var(--ink-primary)]" : "bg-[var(--stone-0)] text-[var(--ink-primary)]"
      }`}
    >
      {/* Top Navigation */}
      <header ref={headerRef} className={headerClass}>
        <div
          className={`mx-auto ${
            isDocs ? "max-w-[90rem] px-4 sm:px-6 lg:px-8" : "max-w-6xl px-4 sm:px-6"
          } h-16 flex items-center justify-between gap-4`}
        >
          <button
            type="button"
            onClick={() => navigate("/")}
            className="inline-flex items-center gap-2.5 rounded-[2px] py-1 pr-2 cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)]"
          >
            <img src="/icon.svg" alt="" className="w-7 h-7" />
            <span className="font-display font-semibold tracking-tight text-base">Pantheon</span>
          </button>

          <nav className="flex items-center gap-1 sm:gap-1.5">
            <button
              type="button"
              onClick={() => navigate("/docs")}
              className={`rounded-[2px] px-3 py-1.5 text-sm transition-colors duration-120 cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] ${
                isDocs
                  ? "bg-[var(--stone-2)] text-[var(--ink-primary)] font-medium border border-[var(--hairline-strong)]"
                  : "border border-transparent text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]"
              }`}
            >
              Docs
            </button>
            <button
              type="button"
              onClick={() => navigate("/api")}
              className={`rounded-[2px] px-3 py-1.5 text-sm transition-colors duration-120 cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] ${
                isApi
                  ? "bg-[var(--stone-2)] text-[var(--ink-primary)] font-medium border border-[var(--hairline-strong)]"
                  : "border border-transparent text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]"
              }`}
            >
              API
            </button>
            <a
              href="https://github.com/janpuc/pantheon"
              target="_blank"
              rel="noreferrer"
              className="hidden sm:inline-flex items-center gap-1.5 rounded-[2px] px-3 py-1.5 text-sm text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120"
            >
              GitHub
              <ExternalLink className="w-3.5 h-3.5" />
            </a>
            {!isLanding && (
              <button
                type="button"
                onClick={() => setDark((d) => !d)}
                aria-label="Toggle color theme"
                title={dark ? "Switch to light theme" : "Switch to dark theme"}
                className="ml-1 inline-flex items-center justify-center w-8 h-8 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] transition-colors duration-120 cursor-pointer"
              >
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

      {/* Main Content */}
      <main className="flex-1">
        {isLanding && <LandingPage onNavigate={navigate} />}
        {isDocs && <DocsPage slug={docSlug} onNavigate={navigate} />}
        {isApi && <ApiExplorerPage />}
        {!isLanding && !isDocs && !isApi && <LandingPage onNavigate={navigate} />}
      </main>

      {/* Footer */}
      <footer className="relative z-20 border-t border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-secondary)]">
        <div
          className={`mx-auto ${
            isDocs ? "max-w-[90rem] px-4 sm:px-6 lg:px-8" : "max-w-6xl px-4 sm:px-6"
          } py-9 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-4 text-xs`}
        >
          <div className="flex items-center gap-2.5">
            <img src="/icon.svg" alt="" className="w-5 h-5" />
            <span className="font-mono text-[var(--ink-primary)]">pantheon.is</span>
            <span className="rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2 py-0.5 font-mono text-[10px]">
              Apache-2.0
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-5">
            <button
              type="button"
              onClick={() => navigate("/docs")}
              className="hover:text-[var(--oculus)] transition-colors cursor-pointer"
            >
              Docs
            </button>
            <button
              type="button"
              onClick={() => navigate("/api")}
              className="hover:text-[var(--oculus)] transition-colors cursor-pointer"
            >
              API Reference
            </button>
            <a href="/openapi.json" className="font-mono hover:text-[var(--oculus)] transition-colors">
              openapi.json
            </a>
            <a href="/install.sh" className="font-mono hover:text-[var(--oculus)] transition-colors">
              install.sh
            </a>
            <a
              href="https://github.com/janpuc/pantheon"
              target="_blank"
              rel="noreferrer"
              className="hover:text-[var(--oculus)] transition-colors"
            >
              GitHub
            </a>
          </div>
        </div>
      </footer>
    </div>
  );
};
