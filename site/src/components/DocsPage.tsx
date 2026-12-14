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

  const raw = extractText(children).replace(/\n$/, "");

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
    <div className="relative group my-5 border border-[var(--border)] bg-[var(--code-bg)] text-[var(--code-text)]">
      <button
        type="button"
        onClick={() => void handleCopy()}
        aria-label="Copy code block"
        className="absolute right-2.5 top-2.5 inline-flex items-center gap-1 px-2 py-1 text-[11px] font-mono text-[#8b92a1] hover:text-[#22d3ee] bg-[#0c0e14]/90 border border-[#f4f4f6]/12 cursor-pointer"
      >
        {copied ? <Check className="w-3 h-3 text-[#22d3ee]" /> : <Copy className="w-3 h-3" />}
        <span>{copied ? "Copied" : "Copy"}</span>
      </button>
      <pre className="overflow-x-auto p-4 pr-20 text-[13px] leading-relaxed font-mono">
        {children}
      </pre>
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
      <div className="md:hidden mb-6 flex items-center justify-between border border-[var(--border)] bg-[var(--surface)] px-3.5 py-2.5">
        <span className="text-sm font-medium text-[var(--text)]">{current.title}</span>
        <button
          type="button"
          onClick={() => setMobileNavOpen((o) => !o)}
          className="inline-flex items-center gap-1.5 text-xs text-[var(--muted)] hover:text-[var(--text)] cursor-pointer"
        >
          {mobileNavOpen ? <X className="w-4 h-4" /> : <Menu className="w-4 h-4" />}
          <span>Chapters</span>
        </button>
      </div>

      {mobileNavOpen && (
        <nav className="md:hidden mb-6 border border-[var(--border)] bg-[var(--surface)] p-2 space-y-1">
          {DOC_PAGES.map((page) => (
            <button
              key={page.slug}
              type="button"
              onClick={() => selectDoc(page.slug)}
              className={`w-full text-left px-3 py-2 text-sm transition-colors cursor-pointer ${
                page.slug === current.slug
                  ? "text-[var(--accent)] font-medium bg-[var(--elevated)]"
                  : "text-[var(--muted)] hover:text-[var(--text)]"
              }`}
            >
              {page.title}
            </button>
          ))}
        </nav>
      )}

      <div className="grid grid-cols-1 md:grid-cols-12 gap-10 lg:gap-14 items-start">
        {/* Sticky Sidebar */}
        <aside className="hidden md:block md:col-span-3 sticky top-20 space-y-6">
          <div>
            <div className="text-xs font-medium text-[var(--muted)] mb-2.5 px-2.5">
              Documentation
            </div>
            <nav className="space-y-0.5 border-l border-[var(--border)]">
              {DOC_PAGES.map((page) => {
                const active = page.slug === current.slug;
                return (
                  <button
                    key={page.slug}
                    type="button"
                    onClick={() => selectDoc(page.slug)}
                    className={`w-full text-left pl-3.5 pr-2 py-2 text-sm border-l-2 -ml-px transition-colors cursor-pointer ${
                      active
                        ? "border-[var(--accent)] text-[var(--text)] font-medium"
                        : "border-transparent text-[var(--muted)] hover:text-[var(--text)] hover:border-[var(--border-strong)]"
                    }`}
                  >
                    {page.title}
                  </button>
                );
              })}
            </nav>
          </div>

          <div className="border-t border-[var(--border)] pt-5 px-2.5 space-y-2">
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
                  <div className="overflow-x-auto my-5">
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
                className="text-left border border-[var(--border)] bg-[var(--surface)] p-4 hover:border-[var(--accent)] transition-colors cursor-pointer"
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
                className="text-right border border-[var(--border)] bg-[var(--surface)] p-4 hover:border-[var(--accent)] transition-colors cursor-pointer"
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
                className="text-right border border-[var(--border)] bg-[var(--surface)] p-4 hover:border-[var(--accent)] transition-colors cursor-pointer"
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
