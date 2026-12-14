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

  const navigate = useCallback((target: string) => {
    const next = normalizePath(target);
    if (next !== path) {
      window.history.pushState({}, "", next);
      setPath(next);
    }
    window.scrollTo({ top: 0, behavior: "instant" as ScrollBehavior });
  }, [path]);

  const isLanding = path === "/";
  const isDocs = path === "/docs" || path.startsWith("/docs/");
  const isApi = path === "/api";
  const docSlug = path.startsWith("/docs/") ? path.slice("/docs/".length) : "quickstart";

  useEffect(() => {
    if (isLanding) document.title = "Pantheon | pantheon.is";
    else if (isApi) document.title = "API Reference | Pantheon";
    else document.title = "Documentation | Pantheon";
  }, [isLanding, isApi, docSlug]);

  return (
    <div className="min-h-screen flex flex-col bg-[var(--bg)] text-[var(--text)]">
      {/* Top Navigation */}
      <header
        className={`sticky top-0 z-40 border-b backdrop-blur-md ${
          isLanding
            ? "border-[#f4f4f6]/10 bg-[#07080b]/85 text-[#f4f4f6]"
            : "border-[var(--border)] bg-[var(--bg)]/90 text-[var(--text)]"
        }`}
      >
        <div className="mx-auto max-w-6xl px-4 sm:px-6 h-14 flex items-center justify-between gap-4">
          <button
            type="button"
            onClick={() => navigate("/")}
            className="inline-flex items-center gap-2.5 cursor-pointer"
          >
            <img src="/icon.svg" alt="" className="w-7 h-7" />
            <span className="font-display font-semibold tracking-tight text-base">Pantheon</span>
          </button>

          <nav className="flex items-center gap-1 sm:gap-2">
            <button
              type="button"
              onClick={() => navigate("/docs")}
              className={`px-3 py-1.5 text-sm transition-colors cursor-pointer ${
                isDocs
                  ? "text-[var(--accent)] font-medium"
                  : isLanding
                  ? "text-[#8b92a1] hover:text-[#f4f4f6]"
                  : "text-[var(--muted)] hover:text-[var(--text)]"
              }`}
            >
              Docs
            </button>
            <button
              type="button"
              onClick={() => navigate("/api")}
              className={`px-3 py-1.5 text-sm transition-colors cursor-pointer ${
                isApi
                  ? "text-[var(--accent)] font-medium"
                  : isLanding
                  ? "text-[#8b92a1] hover:text-[#f4f4f6]"
                  : "text-[var(--muted)] hover:text-[var(--text)]"
              }`}
            >
              API
            </button>
            <a
              href="https://github.com/janpuc/pantheon"
              target="_blank"
              rel="noreferrer"
              className={`hidden sm:inline-flex items-center gap-1.5 px-3 py-1.5 text-sm transition-colors ${
                isLanding
                  ? "text-[#8b92a1] hover:text-[#f4f4f6]"
                  : "text-[var(--muted)] hover:text-[var(--text)]"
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
                className="ml-1 inline-flex items-center justify-center w-8 h-8 border border-[var(--border)] text-[var(--muted)] hover:text-[var(--text)] cursor-pointer"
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
            ? "border-[#f4f4f6]/10 bg-[#07080b] text-[#8b92a1]"
            : "border-[var(--border)] bg-[var(--bg)] text-[var(--muted)]"
        }`}
      >
        <div className="mx-auto max-w-6xl px-4 sm:px-6 py-8 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-4 text-xs">
          <div className="flex items-center gap-2.5">
            <img src="/icon.svg" alt="" className="w-5 h-5" />
            <span className="font-mono">pantheon.is</span>
            <span>Apache-2.0</span>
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
