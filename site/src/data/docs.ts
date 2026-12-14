import quickstartMd from "../../../docs/quickstart.md?raw";
import architectureMd from "../../../docs/architecture.md?raw";
import configurationMd from "../../../docs/configuration.md?raw";
import cliTuiMd from "../../../docs/cli-tui.md?raw";
import subscriptionRunnerMd from "../../../docs/subscription-runner.md?raw";
import securityMd from "../../../docs/security.md?raw";

export interface DocPage {
  slug: string;
  title: string;
  summary: string;
  content: string;
}

export const DOC_PAGES: DocPage[] = [
  {
    slug: "quickstart",
    title: "Quickstart",
    summary: "Local SQLite startup and production Kubernetes deployment.",
    content: quickstartMd,
  },
  {
    slug: "architecture",
    title: "Architecture",
    summary: "Control plane, hybrid Brain storage, QuickJS-WASM Code Mode, and Restate workflows.",
    content: architectureMd,
  },
  {
    slug: "configuration",
    title: "Configuration Schema",
    summary: "Helm chart values, declarative 5-role routing, and XDG client config.toml.",
    content: configurationMd,
  },
  {
    slug: "cli-tui",
    title: "CLI and TUI",
    summary: "Nine first-class commands, interactive terminal workspace, ghost-text, and remappable shortcuts.",
    content: cliTuiMd,
  },
  {
    slug: "subscription-runner",
    title: "Subscription Runner",
    summary: "Optional non-root CLI runner for flat-rate subscriptions and isolated quota probes.",
    content: subscriptionRunnerMd,
  },
  {
    slug: "security",
    title: "Security",
    summary: "Auth boundaries, WASM isolation, hardened worker Jobs, and vulnerability reporting.",
    content: securityMd,
  },
];

export function getDocBySlug(slug: string): DocPage {
  return DOC_PAGES.find((d) => d.slug === slug) || DOC_PAGES[0];
}
