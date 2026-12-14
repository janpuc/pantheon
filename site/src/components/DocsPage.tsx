import React, { useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { ArrowLeft, ArrowRight, Menu, X } from "lucide-react";
import { CodeBlock } from "@pantheon/ui";
import { DOC_PAGES, getDocBySlug } from "../data/docs";

interface DocsPageProps {
  slug: string;
  onNavigate: (path: string) => void;
}

function extractText(node: React.ReactNode): string {
  if (typeof node === "string") return node;
  if (Array.isArray(node)) return node.map(extractText).join("");
  if (React.isValidElement(node)) {
    const props = node.props as { children?: React.ReactNode };
    return extractText(props.children);
  }
  return "";
}

function extractLanguage(node: React.ReactNode): string {
  if (React.isValidElement(node)) {
    const props = node.props as { className?: string };
    const match = (props.className || "").match(/language-([a-z0-9_-]+)/i);
    if (match) return match[1];
  }
  return "";
}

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
      <div className="md:hidden mb-4 flex items-center justify-between rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim px-4 py-3">
        <span className="text-sm font-medium text-[var(--ink-primary)]">{current.title}</span>
        <button
          type="button"
          onClick={() => setMobileNavOpen((o) => !o)}
          className="inline-flex items-center gap-1.5 rounded-[2px] px-2 py-1 text-xs text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer"
        >
          {mobileNavOpen ? <X className="w-4 h-4" /> : <Menu className="w-4 h-4" />}
          <span>Chapters</span>
        </button>
      </div>

      {mobileNavOpen && (
        <nav className="md:hidden mb-6 rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] p-2 space-y-1">
          {DOC_PAGES.map((page) => {
            const active = page.slug === current.slug;
            return (
              <button
                key={page.slug}
                type="button"
                onClick={() => selectDoc(page.slug)}
                className={`w-full text-left rounded-[2px] px-3 py-2 text-sm border-l-2 transition-colors cursor-pointer ${
                  active
                    ? "border-l-[var(--oculus)] text-[var(--ink-primary)] font-medium bg-[var(--stone-2)]"
                    : "border-l-transparent text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]/60"
                }`}
              >
                {page.title}
              </button>
            );
          })}
        </nav>
      )}

      <div className="grid grid-cols-1 md:grid-cols-12 gap-10 lg:gap-14 items-start">
        {/* Sticky Sidebar */}
        <aside className="hidden md:block md:col-span-3 sticky top-24 space-y-6">
          <div>
            <div className="text-xs font-medium text-[var(--ink-muted)] mb-2 px-3">Documentation</div>
            <nav className="space-y-0.5">
              {DOC_PAGES.map((page) => {
                const active = page.slug === current.slug;
                return (
                  <button
                    key={page.slug}
                    type="button"
                    onClick={() => selectDoc(page.slug)}
                    className={`w-full text-left rounded-[2px] px-3 py-2 text-sm border-l-2 transition-colors duration-120 cursor-pointer ${
                      active
                        ? "border-l-[var(--oculus)] bg-[var(--stone-2)] text-[var(--ink-primary)] font-medium"
                        : "border-l-transparent text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]/60"
                    }`}
                  >
                    {page.title}
                  </button>
                );
              })}
            </nav>
          </div>

          <div className="border-t border-[var(--hairline)] pt-5 px-3 space-y-2.5">
            <div className="text-xs font-medium text-[var(--ink-muted)]">Reference</div>
            <button
              type="button"
              onClick={() => onNavigate("/api")}
              className="block text-sm text-[var(--oculus)] hover:underline cursor-pointer"
            >
              Interactive API Explorer
            </button>
            <a
              href="/openapi.json"
              className="block font-mono text-xs text-[var(--ink-secondary)] hover:text-[var(--ink-primary)]"
            >
              /openapi.json
            </a>
          </div>
        </aside>

        {/* Main Documentation Prose */}
        <article className="md:col-span-9 max-w-3xl">
          <div className="pantheon-prose">
            <ReactMarkdown
              remarkPlugins={[remarkGfm]}
              components={{
                pre: ({ children }) => {
                  const raw = extractText(children).replace(/\n$/, "");
                  const lang = extractLanguage(children);
                  return (
                    <CodeBlock label={lang || "code"} code={raw} className="my-5">
                      {children}
                    </CodeBlock>
                  );
                },
                table: ({ children }) => (
                  <div className="overflow-x-auto my-6 rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]">
                    <table>{children}</table>
                  </div>
                ),
              }}
            >
              {current.content}
            </ReactMarkdown>
          </div>

          {/* Previous / Next Navigation */}
          <div className="mt-14 pt-6 border-t border-[var(--hairline)] grid grid-cols-1 sm:grid-cols-2 gap-4">
            {prevPage ? (
              <button
                type="button"
                onClick={() => selectDoc(prevPage.slug)}
                className="text-left rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim p-4 hover:border-[var(--oculus)]/60 transition-colors duration-120 cursor-pointer"
              >
                <div className="inline-flex items-center gap-1.5 text-xs text-[var(--ink-secondary)]">
                  <ArrowLeft className="w-3.5 h-3.5" />
                  <span>Previous</span>
                </div>
                <div className="mt-1 font-display font-medium text-[var(--ink-primary)]">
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
                className="text-right rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim p-4 hover:border-[var(--oculus)]/60 transition-colors duration-120 cursor-pointer"
              >
                <div className="inline-flex items-center gap-1.5 text-xs text-[var(--ink-secondary)]">
                  <span>Next</span>
                  <ArrowRight className="w-3.5 h-3.5" />
                </div>
                <div className="mt-1 font-display font-medium text-[var(--ink-primary)]">
                  {nextPage.title}
                </div>
              </button>
            ) : (
              <button
                type="button"
                onClick={() => onNavigate("/api")}
                className="text-right rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim p-4 hover:border-[var(--oculus)]/60 transition-colors duration-120 cursor-pointer"
              >
                <div className="inline-flex items-center gap-1.5 text-xs text-[var(--ink-secondary)]">
                  <span>Next</span>
                  <ArrowRight className="w-3.5 h-3.5" />
                </div>
                <div className="mt-1 font-display font-medium text-[var(--oculus)]">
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
