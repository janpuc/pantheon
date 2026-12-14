import React, { useEffect, useMemo, useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { ArrowLeft, ArrowRight, Menu, Search, X } from "lucide-react";
import { CodeBlock } from "@pantheon/ui";
import {
  DOC_GROUPS,
  DOC_PAGES,
  createSlugger,
  extractHeadings,
  getDocBySlug,
  searchDocs,
} from "../data/docs";

interface DocsPageProps {
  slug: string;
  onNavigate: (path: string) => void;
}

function extractText(node: React.ReactNode): string {
  if (typeof node === "string") return node;
  if (typeof node === "number") return String(node);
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
  const [searchQuery, setSearchQuery] = useState("");
  const [activeHeadingId, setActiveHeadingId] = useState("");

  const current = getDocBySlug(slug);
  const currentIdx = DOC_PAGES.findIndex((p) => p.slug === current.slug);
  const prevPage = currentIdx > 0 ? DOC_PAGES[currentIdx - 1] : null;
  const nextPage = currentIdx < DOC_PAGES.length - 1 ? DOC_PAGES[currentIdx + 1] : null;

  const headings = useMemo(() => extractHeadings(current.content), [current.content]);
  const searchHits = useMemo(() => searchDocs(searchQuery), [searchQuery]);
  const isSearching = searchQuery.trim().length > 0;

  useEffect(() => {
    setActiveHeadingId(headings[0]?.id || "");
  }, [current.slug, headings]);

  useEffect(() => {
    if (headings.length === 0) return;
    const onScroll = () => {
      const offset = 112;
      let chosen = headings[0].id;
      for (const h of headings) {
        const el = document.getElementById(h.id);
        if (!el) continue;
        if (el.getBoundingClientRect().top <= offset) {
          chosen = h.id;
        }
      }
      setActiveHeadingId(chosen);
    };
    onScroll();
    window.addEventListener("scroll", onScroll, { passive: true });
    return () => window.removeEventListener("scroll", onScroll);
  }, [headings]);

  const scrollToHeading = (headingId: string) => {
    const el = document.getElementById(headingId);
    if (el) {
      el.scrollIntoView({ behavior: "smooth", block: "start" });
      setActiveHeadingId(headingId);
    }
  };

  const selectDoc = (targetSlug: string, headingId?: string) => {
    setMobileNavOpen(false);
    const sameDoc = targetSlug === current.slug;
    if (!sameDoc) {
      onNavigate(`/docs/${targetSlug}`);
    }
    if (headingId) {
      window.setTimeout(() => scrollToHeading(headingId), sameDoc ? 10 : 60);
    } else if (sameDoc) {
      window.scrollTo({ top: 0, behavior: "smooth" });
    }
  };

  // Fresh deterministic slugger per render matching extractHeadings()
  const renderHeadingSlug = createSlugger();

  const renderSidebarContent = () => (
    <div className="space-y-6">
      {/* Live Client-Side Docs Search */}
      <div className="relative">
        <Search className="w-3.5 h-3.5 text-[var(--ink-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
        <input
          type="search"
          value={searchQuery}
          onChange={(e) => setSearchQuery(e.target.value)}
          placeholder="Search docs"
          aria-label="Search documentation"
          className="w-full rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] pl-8 pr-7 py-1.5 text-xs text-[var(--ink-primary)] placeholder:text-[var(--ink-muted)] focus:outline-none focus:border-[var(--oculus)] transition-colors"
        />
        {searchQuery && (
          <button
            type="button"
            onClick={() => setSearchQuery("")}
            aria-label="Clear search"
            className="absolute right-2 top-1/2 -translate-y-1/2 text-[var(--ink-muted)] hover:text-[var(--ink-primary)] cursor-pointer"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        )}
      </div>

      {isSearching ? (
        <div className="space-y-2">
          <div className="text-[11px] font-mono text-[var(--ink-muted)] px-1">
            {searchHits.length} {searchHits.length === 1 ? "match" : "matches"}
          </div>
          {searchHits.length === 0 ? (
            <div className="rounded-none border border-[var(--hairline)] bg-[var(--stone-1)] p-3 text-xs text-[var(--ink-secondary)]">
              No chapters matched "{searchQuery.trim()}".
            </div>
          ) : (
            <div className="divide-y divide-[var(--hairline)] border border-[var(--hairline-strong)] bg-[var(--stone-1)]">
              {searchHits.map((hit) => (
                <button
                  key={`${hit.page.slug}:${hit.headingId || "top"}`}
                  type="button"
                  onClick={() => selectDoc(hit.page.slug, hit.headingId)}
                  className="w-full text-left p-2.5 hover:bg-[var(--stone-2)] transition-colors duration-120 cursor-pointer space-y-1"
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-xs font-medium text-[var(--ink-primary)]">{hit.page.title}</span>
                    <span className="font-mono text-[10px] text-[var(--ink-muted)]">{hit.page.group}</span>
                  </div>
                  {hit.headingText && (
                    <div className="font-mono text-[10px] text-[var(--oculus)] truncate">
                      {hit.headingText}
                    </div>
                  )}
                  <p className="text-[11px] text-[var(--ink-secondary)] line-clamp-2 leading-snug">
                    {hit.snippet}
                  </p>
                </button>
              ))}
            </div>
          )}
        </div>
      ) : (
        <div className="space-y-6">
          {DOC_GROUPS.map((group) => {
            const pages = DOC_PAGES.filter((p) => p.group === group);
            return (
              <div key={group}>
                <div className="text-xs font-medium text-[var(--ink-muted)] mb-2 px-3">{group}</div>
                <nav className="space-y-0.5">
                  {pages.map((page) => {
                    const active = page.slug === current.slug;
                    return (
                      <button
                        key={page.slug}
                        type="button"
                        onClick={() => selectDoc(page.slug)}
                        className={`w-full text-left rounded-[2px] px-3 py-1.5 text-sm border-l-2 transition-colors duration-120 cursor-pointer ${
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
            );
          })}
        </div>
      )}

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
    </div>
  );

  return (
    <div className="mx-auto max-w-[90rem] px-4 sm:px-6 lg:px-8 py-8 sm:py-12">
      {/* Mobile / Tablet Chapter Picker */}
      <div className="lg:hidden mb-4 flex items-center justify-between rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] basalt-rim px-4 py-3">
        <div className="min-w-0">
          <div className="text-[11px] text-[var(--ink-muted)]">{current.group}</div>
          <div className="text-sm font-medium text-[var(--ink-primary)] truncate">{current.title}</div>
        </div>
        <button
          type="button"
          onClick={() => setMobileNavOpen((o) => !o)}
          className="inline-flex items-center gap-1.5 rounded-[2px] border border-[var(--hairline)] px-2.5 py-1.5 text-xs text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer shrink-0"
        >
          {mobileNavOpen ? <X className="w-4 h-4" /> : <Menu className="w-4 h-4" />}
          <span>Chapters</span>
        </button>
      </div>

      {mobileNavOpen && (
        <div className="lg:hidden mb-6 rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)] p-4">
          {renderSidebarContent()}
        </div>
      )}

      <div className="grid grid-cols-1 lg:grid-cols-[230px_minmax(0,1fr)] xl:grid-cols-[230px_minmax(0,1fr)_210px] gap-10 xl:gap-14 items-start">
        {/* Left Navigation Sidebar */}
        <aside className="hidden lg:block sticky top-24 max-h-[calc(100vh-7rem)] overflow-y-auto pr-2">
          {renderSidebarContent()}
        </aside>

        {/* Center Documentation Prose */}
        <article className="w-full max-w-4xl min-w-0 mx-auto xl:mx-0">
          <div className="mb-3 text-xs font-mono text-[var(--ink-muted)]">{current.group}</div>
          <div className="pantheon-prose">
            <ReactMarkdown
              remarkPlugins={[remarkGfm]}
              components={{
                h2: ({ children }) => {
                  const id = renderHeadingSlug(extractText(children));
                  return (
                    <h2 id={id} className="scroll-mt-24">
                      {children}
                    </h2>
                  );
                },
                h3: ({ children }) => {
                  const id = renderHeadingSlug(extractText(children));
                  return (
                    <h3 id={id} className="scroll-mt-24">
                      {children}
                    </h3>
                  );
                },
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

        {/* Right-Rail Table of Contents */}
        <aside className="hidden xl:block sticky top-24 max-h-[calc(100vh-7rem)] overflow-y-auto pl-4 border-l border-[var(--hairline)]">
          {headings.length > 0 && (
            <div className="space-y-2.5">
              <div className="text-xs font-medium text-[var(--ink-muted)]">On this page</div>
              <nav aria-label="On this page" className="space-y-1">
                {headings.map((h) => {
                  const active = activeHeadingId === h.id;
                  return (
                    <button
                      key={h.id}
                      type="button"
                      onClick={() => scrollToHeading(h.id)}
                      className={`block w-full text-left py-1 text-xs transition-colors duration-120 cursor-pointer border-l-2 ${
                        h.level === 3 ? "pl-4" : "pl-2.5"
                      } ${
                        active
                          ? "border-l-[var(--oculus)] text-[var(--ink-primary)] font-medium"
                          : "border-l-transparent text-[var(--ink-secondary)] hover:text-[var(--ink-primary)]"
                      }`}
                    >
                      {h.text}
                    </button>
                  );
                })}
              </nav>
            </div>
          )}
        </aside>
      </div>
    </div>
  );
};
