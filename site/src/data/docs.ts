import quickstartMd from "../../../docs/quickstart.md?raw";
import conceptsMd from "../../../docs/concepts.md?raw";
import architectureMd from "../../../docs/architecture.md?raw";
import configurationMd from "../../../docs/configuration.md?raw";
import routingAndQuotasMd from "../../../docs/routing-and-quotas.md?raw";
import codeModeAndBrainMd from "../../../docs/code-mode-and-brain.md?raw";
import workflowsAndSuperpowersMd from "../../../docs/workflows-and-superpowers.md?raw";
import cliTuiMd from "../../../docs/cli-tui.md?raw";
import mobileAndPushMd from "../../../docs/mobile-and-push.md?raw";
import subscriptionRunnerMd from "../../../docs/subscription-runner.md?raw";
import securityMd from "../../../docs/security.md?raw";
import apiMd from "../../../docs/api.md?raw";
import { DOC_TITLES } from "./docTitles";

export type DocGroup = "Getting Started" | "Core Architecture" | "Interfaces" | "Operations";
export const DOC_GROUPS: DocGroup[] = ["Getting Started", "Core Architecture", "Interfaces", "Operations"];

export interface DocPage { slug: string; group: DocGroup; title: string; summary: string; content: string; }
export interface DocHeading { id: string; text: string; level: 2 | 3; }
export interface DocSearchHit { page: DocPage; headingId?: string; headingText?: string; snippet: string; }

const RAW_PAGES: Array<[string, DocGroup, string, string]> = [
  ["quickstart", "Getting Started", "Local two-minute SQLite startup and production Kubernetes Helm deployment.", quickstartMd],
  ["concepts", "Getting Started", "Stream, the Forge, Space stages, multi-repo splits, decisions, Side-Peek, and Undo semantics.", conceptsMd],
  ["architecture", "Core Architecture", "Control plane topology, interactive Stream vs Restate workflows, storage, and SSE.", architectureMd],
  ["configuration", "Core Architecture", "Helm values, JSON Schema validation, XDG config.toml, haptics, keybindings, and env vars.", configurationMd],
  ["routing-and-quotas", "Core Architecture", "Four model tiers, five work roles, quota pools with independent windows, and the Personal Scoreboard.", routingAndQuotasMd],
  ["code-mode-and-brain", "Core Architecture", "QuickJS-WASM sandbox helpers, AGENTS.md and SKILL.md sync, and hybrid vector recall.", codeModeAndBrainMd],
  ["workflows-and-superpowers", "Core Architecture", "Restate Virtual Objects, mise workers, sensors, wake conditions, previews, and races.", workflowsAndSuperpowersMd],
  ["cli-tui", "Interfaces", "The two surface terminal workspace, the exact key map, slash commands, overlays, and terminal protocols.", cliTuiMd],
  ["mobile-and-push", "Interfaces", "iOS Home Screen install, RFC 8291 VAPID Web Push, Settings drawer, and reviewing a decision on your phone.", mobileAndPushMd],
  ["subscription-runner", "Operations", "Non-root CLI sidecar, interactive OAuth login, drift-tolerant quota probes, and metrics.", subscriptionRunnerMd],
  ["security", "Operations", "Threat model, auth modes, WASM and Job hardening, secret scanning, SLSA, and backups.", securityMd],
  ["api", "Operations", "Live OpenAPI 3.1 reference, pantheon api, and the operation groups of the control plane.", apiMd],
];

export const DOC_PAGES: DocPage[] = RAW_PAGES.map(([slug, group, summary, content]) => ({
  slug,
  group,
  title: DOC_TITLES[slug] || slug,
  summary,
  content,
}));

export const getDocBySlug = (slug: string): DocPage => DOC_PAGES.find((d) => d.slug === slug) || DOC_PAGES[0];

const stripMdInline = (raw: string) =>
  raw.replace(/`([^`]+)`/g, "$1").replace(/\[([^\]]+)\]\([^)]+\)/g, "$1").replace(/\*\*([^*]+)\*\*/g, "$1").trim();

export const slugifyHeading = (raw: string): string =>
  raw.toLowerCase().replace(/`+/g, "").replace(/[^a-z0-9\s-]/g, "").trim().replace(/\s+/g, "-").replace(/-+/g, "-");

export function createSlugger(): (text: string) => string {
  const seen = new Map<string, number>();
  return (text: string) => {
    const base = slugifyHeading(text) || "section";
    const count = seen.get(base) || 0;
    seen.set(base, count + 1);
    return count === 0 ? base : `${base}-${count}`;
  };
}

export function extractHeadings(markdown: string): DocHeading[] {
  const headings: DocHeading[] = [];
  const nextSlug = createSlugger();
  let inFence = false;
  for (const line of markdown.split("\n")) {
    const trimmed = line.trim();
    if (trimmed.startsWith("```")) { inFence = !inFence; continue; }
    if (inFence) continue;
    const match = trimmed.match(/^(#{2,3})\s+(.+)$/);
    if (!match) continue;
    const text = stripMdInline(match[2]);
    headings.push({ id: nextSlug(text), text, level: match[1].length as 2 | 3 });
  }
  return headings;
}

export function searchDocs(query: string): DocSearchHit[] {
  const q = query.trim().toLowerCase();
  if (!q) return [];
  const hits: DocSearchHit[] = [];

  for (const page of DOC_PAGES) {
    const nextSlug = createSlugger();
    let inFence = false;
    let headingId: string | undefined;
    let headingText: string | undefined;
    let matched = false;
    const lines = page.content.split("\n");

    for (let i = 0; i < lines.length; i++) {
      const trimmed = lines[i].trim();
      if (trimmed.startsWith("```")) { inFence = !inFence; continue; }
      if (!inFence) {
        const hMatch = trimmed.match(/^(#{2,3})\s+(.+)$/);
        if (hMatch) {
          headingText = stripMdInline(hMatch[2]);
          headingId = nextSlug(headingText);
          if (headingText.toLowerCase().includes(q)) {
            const nextPara = lines.slice(i + 1, i + 5).map((l) => l.trim()).find((l) => l && !/^(#|```|\|)/.test(l));
            hits.push({ page, headingId, headingText, snippet: (nextPara || page.summary).replace(/[`*#]/g, "").slice(0, 120) });
            matched = true;
            break;
          }
          continue;
        }
      }
      if (trimmed && trimmed.toLowerCase().includes(q)) {
        hits.push({ page, headingId, headingText, snippet: trimmed.replace(/[`*#|]/g, " ").replace(/\s+/g, " ").trim().slice(0, 120) });
        matched = true;
        break;
      }
    }
    if (!matched && (page.title.toLowerCase().includes(q) || page.summary.toLowerCase().includes(q))) {
      hits.push({ page, snippet: page.summary });
    }
  }
  return hits;
}
