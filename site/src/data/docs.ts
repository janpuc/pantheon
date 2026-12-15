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

export type DocGroup = "Getting Started" | "Core Architecture" | "Interfaces" | "Operations";

export const DOC_GROUPS: DocGroup[] = [
  "Getting Started",
  "Core Architecture",
  "Interfaces",
  "Operations",
];

export interface DocPage {
  slug: string;
  group: DocGroup;
  title: string;
  summary: string;
  content: string;
}

export interface DocHeading {
  id: string;
  text: string;
  level: 2 | 3;
}

export interface DocSearchHit {
  page: DocPage;
  headingId?: string;
  headingText?: string;
  snippet: string;
}

export const DOC_PAGES: DocPage[] = [
  {
    slug: "quickstart",
    group: "Getting Started",
    title: "Quickstart",
    summary: "Local two-minute SQLite startup and production Kubernetes Helm deployment.",
    content: quickstartMd,
  },
  {
    slug: "concepts",
    group: "Getting Started",
    title: "Core Concepts",
    summary: "Stream, Inbox, Projects, multi-repo splits, Human Gates, Side-Peek, and Undo semantics.",
    content: conceptsMd,
  },
  {
    slug: "architecture",
    group: "Core Architecture",
    title: "Architecture",
    summary: "Control plane topology, interactive Stream vs Restate workflows, storage, and SSE.",
    content: architectureMd,
  },
  {
    slug: "configuration",
    group: "Core Architecture",
    title: "Configuration Schema",
    summary: "Helm values, JSON Schema validation, XDG config.toml, haptics, keybindings, and env vars.",
    content: configurationMd,
  },
  {
    slug: "routing-and-quotas",
    group: "Core Architecture",
    title: "Routing and Quotas",
    summary: "Five work roles, quota-aware failover, subscription pools, and Personal Scoreboard.",
    content: routingAndQuotasMd,
  },
  {
    slug: "code-mode-and-brain",
    group: "Core Architecture",
    title: "Code Mode and Brain",
    summary: "QuickJS-WASM sandbox helpers, AGENTS.md and SKILL.md sync, and hybrid vector recall.",
    content: codeModeAndBrainMd,
  },
  {
    slug: "workflows-and-superpowers",
    group: "Core Architecture",
    title: "Workflows and Superpowers",
    summary: "Restate Virtual Objects, mise workers, sensors, Watch and Wake, previews, and races.",
    content: workflowsAndSuperpowersMd,
  },
  {
    slug: "cli-tui",
    group: "Interfaces",
    title: "CLI and Terminal TUI",
    summary: "Install channels, pantheon api, Local Intelligence Layer, Force Touch haptics, and terminal protocols.",
    content: cliTuiMd,
  },
  {
    slug: "mobile-and-push",
    group: "Interfaces",
    title: "Mobile PWA and Web Push",
    summary: "iOS Home Screen install, RFC 8291 VAPID Web Push, Settings drawer, and touch workflows.",
    content: mobileAndPushMd,
  },
  {
    slug: "subscription-runner",
    group: "Operations",
    title: "Subscription Runner",
    summary: "Non-root CLI sidecar, interactive OAuth login, drift-tolerant quota probes, and metrics.",
    content: subscriptionRunnerMd,
  },
  {
    slug: "security",
    group: "Operations",
    title: "Security and Operations",
    summary: "Threat model, auth modes, WASM and Job hardening, secret scanning, SLSA, and backups.",
    content: securityMd,
  },
];

export function getDocBySlug(slug: string): DocPage {
  return DOC_PAGES.find((d) => d.slug === slug) || DOC_PAGES[0];
}

export function slugifyHeading(raw: string): string {
  return raw
    .toLowerCase()
    .replace(/`+/g, "")
    .replace(/[^a-z0-9\s-]/g, "")
    .trim()
    .replace(/\s+/g, "-")
    .replace(/-+/g, "-");
}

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
    if (trimmed.startsWith("```")) {
      inFence = !inFence;
      continue;
    }
    if (inFence) continue;

    const match = trimmed.match(/^(#{2,3})\s+(.+)$/);
    if (!match) continue;
    const level = match[1].length as 2 | 3;
    const text = match[2]
      .replace(/`([^`]+)`/g, "$1")
      .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
      .replace(/\*\*([^*]+)\*\*/g, "$1")
      .trim();
    headings.push({ id: nextSlug(text), text, level });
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
    let currentHeadingId: string | undefined;
    let currentHeadingText: string | undefined;
    let matchedSection = false;

    const lines = page.content.split("\n");
    for (let i = 0; i < lines.length; i++) {
      const trimmed = lines[i].trim();
      if (trimmed.startsWith("```")) {
        inFence = !inFence;
        continue;
      }
      if (!inFence) {
        const hMatch = trimmed.match(/^(#{2,3})\s+(.+)$/);
        if (hMatch) {
          const clean = hMatch[2]
            .replace(/`([^`]+)`/g, "$1")
            .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
            .replace(/\*\*([^*]+)\*\*/g, "$1")
            .trim();
          currentHeadingId = nextSlug(clean);
          currentHeadingText = clean;
          if (clean.toLowerCase().includes(q)) {
            const nextPara = lines
              .slice(i + 1, i + 5)
              .map((l) => l.trim())
              .find((l) => l && !l.startsWith("#") && !l.startsWith("```") && !l.startsWith("|"));
            hits.push({
              page,
              headingId: currentHeadingId,
              headingText: currentHeadingText,
              snippet: (nextPara || page.summary).replace(/[`*#]/g, "").slice(0, 120),
            });
            matchedSection = true;
            break;
          }
          continue;
        }
      }

      if (trimmed && trimmed.toLowerCase().includes(q)) {
        const cleanLine = trimmed.replace(/[`*#|]/g, " ").replace(/\s+/g, " ").trim();
        hits.push({
          page,
          headingId: currentHeadingId,
          headingText: currentHeadingText,
          snippet: cleanLine.slice(0, 120),
        });
        matchedSection = true;
        break;
      }
    }

    if (!matchedSection && (page.title.toLowerCase().includes(q) || page.summary.toLowerCase().includes(q))) {
      hits.push({
        page,
        snippet: page.summary,
      });
    }
  }

  return hits;
}
