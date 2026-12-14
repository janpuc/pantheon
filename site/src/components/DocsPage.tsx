import React, { useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { ArrowLeft, ArrowRight, Check, Copy, Menu, X } from "lucide-react";
import { DOC_PAGES, getDocBySlug } from "../data/docs";

interface DocsPageProps {
  slug: string;
  onNavigate: (path: string) => void;
}

const CodeBlock: React.FC<{ children?: React.ReactNode }> = ({ children }) => {
  const [copied, setCopied] = useState(false);

  const extractText = (node: React.ReactNode): string => {
    if (typeof node === "string") return node;
    if (Array.isArray(node)) return node.map(extractText).join("");
    if (React.isValidElement(node)) {
      const props = node.props as { children?: React.ReactNode };
      return extractText(props.children);
    }
    return "";
  };

  const extractLanguage = (node: React.ReactNode): string => {
    if (React.isValidElement(node)) {
      const props = node.props as { className?: string };
      const match = (props.className || "").match(/language-([a-z0-9_-]+)/i);
      if (match) return match[1];
    }
    return "";
  };

  const raw = extractText(children).replace(/\n$/, "");
  const lang = extractLanguage(children);

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(raw);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1600);
    } catch {
      // Ignore clipboard failures
    }
  };

  return (
    <div className="my-5 rounded-xl border border-[var(--border)] bg-[var(--code-bg)] text-[var(--code-text)] overflow-hidden">
      <div className="flex items-center justify-between px-4 py-2 border-b border-white/[0.08] bg-white/[0.02]">
        <span className="font-mono text-[11px] text-[#8b92a1]">{lang || "code"}</span>
        <button
          type="button"
          onClick={() => void handleCopy()}
          aria-label="Copy code block"
          className="inline-flex items-center gap-1.5 rounded-md px-2 py-1 text-[11px] font-mono text-[#8b92a1] hover:text-[#22d3ee] hover:bg-white/[0.05] transition-colors cursor-pointer"
        >
          {copied ? <Check className="w-3 h-3 text-[#22d3ee]" /> : <Copy className="w-3 h-3" />}
          <span>{copied ? "Copied" : "Copy"}</span>
        </button>
      </div>
      <pre className="overflow-x-auto p-4 text-[13px] leading-relaxed font-mono">{children}</pre>
    </div>
  );
};

export const DocsPage: React.FC<DocsPageProps> = ({ slug, onNavigate }) => {
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const current = getDocBySlug(slug);
  const currentIdx = DOC_PAGES.findIndex((p) => p.slug === current.slug);
  const prevPage = currentIdx > 0 ? DOC_PAGES[currentIdx - 1] : null;
  const nextPage = currentIdx < DOC_PAGES.length - 1 ? DOC_PAGES[currentIdx + 1] : null;

  const selectDoc = (targetSlug: string) => {
    setMobileNavOpen(false);
    onNavigate(`/docs/${targetSlug}`);
    window.scrollTo({ top: 0, behavior: "instant" as ScrollBehavior });
  };

  return (
    <div className="mx-auto max-w-6xl px-4 sm:px-6 py-8 sm:py-12">
      {/* Mobile Doc Section Picker */}
      <div className="md:hidden mb-4 flex items-center justify-between rounded-xl border border-[var(--border)] bg-[var(--surface)] px-4 py-3">
        <span className="text-sm font-medium text-[var(--text)]">{current.title}</span>
        <button
          type="button"
          onClick={() => setMobileNavOpen((o) => !o)}
          className="inline-flex items-center gap-1.5 rounded-md px-2 py-1 text-xs text-[var(--muted)] hover:text-[var(--text)] hover:bg-[var(--elevated)] cursor-pointer"
        >
          {mobileNavOpen ? <X className="w-4 h-4" /> : <Menu className="w-4 h-4" />}
          <span>Chapters</span>
        </button>
      </div>

      {mobileNavOpen && (
        <nav className="md:hidden mb-6 rounded-xl border border-[var(--border)] bg-[var(--surface)] p-2 space-y-1">
          {DOC_PAGES.map((page) => (
            <button
              key={page.slug}
              type="button"
              onClick={() => selectDoc(page.slug)}
              className={`w-full text-left rounded-lg px-3 py-2 text-sm transition-colors cursor-pointer ${
                page.slug === current.slug
                  ? "text-[var(--text)] font-medium bg-[var(--elevated)]"
                  : "text-[var(--muted)] hover:text-[var(--text)] hover:bg-[var(--elevated)]/60"
              }`}
            >
              {page.title}
            </button>
          ))}
        </nav>
      )}

      <div className="grid grid-cols-1 md:grid-cols-12 gap-10 lg:gap-14 items-start">
        {/* Sticky Sidebar */}
        <aside className="hidden md:block md:col-span-3 sticky top-24 space-y-6">
          <div>
            <div className="text-xs font-medium text-[var(--muted)] mb-2 px-3">Documentation</div>
            <nav className="space-y-1">
              {DOC_PAGES.map((page) => {
                const active = page.slug === current.slug;
                return (
                  <button
                    key={page.slug}
                    type="button"
                    onClick={() => selectDoc(page.slug)}
                    className={`w-full text-left rounded-lg px-3 py-2 text-sm transition-colors cursor-pointer ${
                      active
                        ? "bg-[var(--elevated)] text-[var(--text)] font-medium ring-1 ring-[var(--border)]"
                        : "text-[var(--muted)] hover:text-[var(--text)] hover:bg-[var(--elevated)]/60"
                    }`}
                  >
                    {page.title}
                  </button>
                );
              })}
            </nav>
          </div>

          <div className="border-t border-[var(--border)] pt-5 px-3 space-y-2.5">
            <div className="text-xs font-medium text-[var(--muted)]">Reference</div>
            <button
              type="button"
              onClick={() => onNavigate("/api")}
              className="block text-sm text-[var(--accent)] hover:underline cursor-pointer"
            >
              Interactive API Explorer
            </button>
            <a
              href="/openapi.json"
              className="block font-mono text-xs text-[var(--muted)] hover:text-[var(--text)]"
            >
              /openapi.json
            </a>
          </div>
        </aside>

        {/* Main Editorial Prose */}
        <article className="md:col-span-9 max-w-3xl">
          <div className="pantheon-prose">
            <ReactMarkdown
              remarkPlugins={[remarkGfm]}
              components={{
                pre: ({ children }) => <CodeBlock>{children}</CodeBlock>,
                table: ({ children }) => (
                  <div className="overflow-x-auto my-6 rounded-lg border border-[var(--border)] bg-[var(--surface)]">
                    <table>{children}</table>
                  </div>
                ),
              }}
            >
              {current.content}
            </ReactMarkdown>
          </div>

          {/* Previous / Next Navigation */}
          <div className="mt-14 pt-6 border-t border-[var(--border)] grid grid-cols-1 sm:grid-cols-2 gap-4">
            {prevPage ? (
              <button
                type="button"
                onClick={() => selectDoc(prevPage.slug)}
                className="text-left rounded-xl border border-[var(--border)] bg-[var(--surface)] p-4 hover:border-[var(--accent)]/60 transition-colors cursor-pointer"
              >
                <div className="inline-flex items-center gap-1.5 text-xs text-[var(--muted)]">
                  <ArrowLeft className="w-3.5 h-3.5" />
                  <span>Previous</span>
                </div>
                <div className="mt-1 font-display font-medium text-[var(--text)]">
                  {prevPage.title}
                </div>
              </button>
            ) : (
              <div />
            )}

            {nextPage ? (
              <button
                type="button"
                onClick={() => selectDoc(nextPage.slug)}
                className="text-right rounded-xl border border-[var(--border)] bg-[var(--surface)] p-4 hover:border-[var(--accent)]/60 transition-colors cursor-pointer"
              >
                <div className="inline-flex items-center gap-1.5 text-xs text-[var(--muted)]">
                  <span>Next</span>
                  <ArrowRight className="w-3.5 h-3.5" />
                </div>
                <div className="mt-1 font-display font-medium text-[var(--text)]">
                  {nextPage.title}
                </div>
              </button>
            ) : (
              <button
                type="button"
                onClick={() => onNavigate("/api")}
                className="text-right rounded-xl border border-[var(--border)] bg-[var(--surface)] p-4 hover:border-[var(--accent)]/60 transition-colors cursor-pointer"
              >
                <div className="inline-flex items-center gap-1.5 text-xs text-[var(--muted)]">
                  <span>Next</span>
                  <ArrowRight className="w-3.5 h-3.5" />
                </div>
                <div className="mt-1 font-display font-medium text-[var(--accent)]">
                  API Reference
                </div>
              </button>
            )}
          </div>
        </article>
      </div>
    </div>
  );
};
