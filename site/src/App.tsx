import React, { useCallback, useEffect, useState } from "react";
import { ExternalLink, Moon, Sun } from "lucide-react";
import { LandingPage } from "./components/LandingPage";
import { DocsPage } from "./components/DocsPage";
import { ApiExplorerPage } from "./components/ApiExplorerPage";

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

  useEffect(() => {
    const onScroll = () => setScrolled(window.scrollY > 12);
    onScroll();
    window.addEventListener("scroll", onScroll, { passive: true });
    return () => window.removeEventListener("scroll", onScroll);
  }, []);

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
    if (isLanding) document.title = "Pantheon | pantheon.is";
    else if (isApi) document.title = "API Reference | Pantheon";
    else document.title = "Documentation | Pantheon";
  }, [isLanding, isApi, docSlug]);

  const headerClass = isLanding
    ? scrolled
      ? "fixed inset-x-0 top-0 z-40 border-b border-white/[0.08] bg-[#07080b]/80 backdrop-blur-xl text-[#f4f4f6] transition-all duration-200"
      : "fixed inset-x-0 top-0 z-40 border-b border-transparent bg-transparent text-[#f4f4f6] transition-all duration-200"
    : "sticky top-0 z-40 border-b border-[var(--border)] bg-[var(--bg)]/85 backdrop-blur-xl text-[var(--text)] transition-colors";

  return (
    <div className={`min-h-screen flex flex-col ${isLanding ? "bg-[#07080b] text-[#f4f4f6]" : "bg-[var(--bg)] text-[var(--text)]"}`}>
      {/* Top Navigation */}
      <header className={headerClass}>
        <div className="mx-auto max-w-6xl px-4 sm:px-6 h-16 flex items-center justify-between gap-4">
          <button
            type="button"
            onClick={() => navigate("/")}
            className="inline-flex items-center gap-2.5 rounded-lg py-1 pr-2 cursor-pointer"
          >
            <img src="/icon.svg" alt="" className="w-7 h-7" />
            <span className="font-display font-semibold tracking-tight text-base">Pantheon</span>
          </button>

          <nav className="flex items-center gap-1 sm:gap-1.5">
            <button
              type="button"
              onClick={() => navigate("/docs")}
              className={`rounded-lg px-3 py-1.5 text-sm transition-colors cursor-pointer ${
                isDocs
                  ? "bg-[var(--elevated)] text-[var(--text)] font-medium"
                  : isLanding
                  ? "text-[#b4bccb] hover:text-[#f4f4f6] hover:bg-white/[0.05]"
                  : "text-[var(--muted)] hover:text-[var(--text)] hover:bg-[var(--elevated)]"
              }`}
            >
              Docs
            </button>
            <button
              type="button"
              onClick={() => navigate("/api")}
              className={`rounded-lg px-3 py-1.5 text-sm transition-colors cursor-pointer ${
                isApi
                  ? "bg-[var(--elevated)] text-[var(--text)] font-medium"
                  : isLanding
                  ? "text-[#b4bccb] hover:text-[#f4f4f6] hover:bg-white/[0.05]"
                  : "text-[var(--muted)] hover:text-[var(--text)] hover:bg-[var(--elevated)]"
              }`}
            >
              API
            </button>
            <a
              href="https://github.com/janpuc/pantheon"
              target="_blank"
              rel="noreferrer"
              className={`hidden sm:inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-sm transition-colors ${
                isLanding
                  ? "text-[#b4bccb] hover:text-[#f4f4f6] hover:bg-white/[0.05]"
                  : "text-[var(--muted)] hover:text-[var(--text)] hover:bg-[var(--elevated)]"
              }`}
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
                className="ml-1 inline-flex items-center justify-center w-8 h-8 rounded-lg border border-[var(--border)] bg-[var(--surface)] text-[var(--muted)] hover:text-[var(--text)] hover:border-[var(--border-strong)] transition-colors cursor-pointer"
              >
                {dark ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />}
              </button>
            )}
          </nav>
        </div>
      </header>

      {/* Main Content */}
      <main className="flex-1">
        {isLanding && <LandingPage onNavigate={navigate} />}
        {isDocs && <DocsPage slug={docSlug} onNavigate={navigate} />}
        {isApi && <ApiExplorerPage />}
        {!isLanding && !isDocs && !isApi && <LandingPage onNavigate={navigate} />}
      </main>

      {/* Architectural Footer */}
      <footer
        className={`border-t ${
          isLanding
            ? "border-white/[0.08] bg-[#07080b] text-[#8b92a1]"
            : "border-[var(--border)] bg-[var(--bg)] text-[var(--muted)]"
        }`}
      >
        <div className="mx-auto max-w-6xl px-4 sm:px-6 py-9 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-4 text-xs">
          <div className="flex items-center gap-2.5">
            <img src="/icon.svg" alt="" className="w-5 h-5" />
            <span className="font-mono text-[var(--text)]">pantheon.is</span>
            <span className="rounded-full border border-white/[0.09] px-2 py-0.5 font-mono text-[10px]">
              Apache-2.0
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-5">
            <button
              type="button"
              onClick={() => navigate("/docs")}
              className="hover:text-[var(--accent)] transition-colors cursor-pointer"
            >
              Docs
            </button>
            <button
              type="button"
              onClick={() => navigate("/api")}
              className="hover:text-[var(--accent)] transition-colors cursor-pointer"
            >
              API Reference
            </button>
            <a href="/openapi.json" className="font-mono hover:text-[var(--accent)] transition-colors">
              openapi.json
            </a>
            <a href="/install.sh" className="font-mono hover:text-[var(--accent)] transition-colors">
              install.sh
            </a>
            <a
              href="https://github.com/janpuc/pantheon"
              target="_blank"
              rel="noreferrer"
              className="hover:text-[var(--accent)] transition-colors"
            >
              GitHub
            </a>
          </div>
        </div>
      </footer>
    </div>
  );
};
