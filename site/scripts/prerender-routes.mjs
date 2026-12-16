import fs from "node:fs";
import path from "node:path";

const distDir = path.resolve("dist");
const baseHtml = fs.readFileSync(path.join(distDir, "index.html"), "utf8");

const routes = [
  {
    dir: "docs",
    title: "Documentation | Pantheon",
    description: "Twelve-chapter operator manual covering quickstart, core concepts, architecture, configuration, routing, Code Mode, durable workflows, CLI, mobile PWA, security, and the HTTP API.",
  },
  {
    dir: "docs/quickstart",
    title: "Quickstart | Pantheon Docs",
    description: "Run Pantheon locally in two minutes with SQLite or deploy to Kubernetes with Helm OCI, PostgreSQL, and Restate.",
  },
  {
    dir: "docs/concepts",
    title: "Core Concepts | Pantheon Docs",
    description: "Stream, the Forge, Space stages, multi-repo splits, decisions on a change, Ephemeral Side-Peek, and Undo semantics.",
  },
  {
    dir: "docs/architecture",
    title: "Architecture | Pantheon Docs",
    description: "Single-binary control plane topology, interactive Stream vs Restate durable workflows, storage schema, and AG-UI SSE.",
  },
  {
    dir: "docs/configuration",
    title: "Configuration Schema | Pantheon Docs",
    description: "Annotated Helm values, JSON Schema validation, XDG config.toml, remappable keybindings, and environment variable reference.",
  },
  {
    dir: "docs/routing-and-quotas",
    title: "Routing and Quotas | Pantheon Docs",
    description: "Four model tiers, five work roles, quota pools with independent windows, the Personal Scoreboard, and Prometheus alerts.",
  },
  {
    dir: "docs/code-mode-and-brain",
    title: "Code Mode and Brain | Pantheon Docs",
    description: "Universal two-tool Code Mode in a 64 MiB QuickJS-WASM sandbox, AGENTS.md and SKILL.md sync, and hybrid vector Brain.",
  },
  {
    dir: "docs/workflows-and-superpowers",
    title: "Workflows and Superpowers | Pantheon Docs",
    description: "Restate Virtual Objects, mise-first worker Jobs, multi-language sensors, wake conditions, live previews, and Best-of-2 races.",
  },
  {
    dir: "docs/cli-tui",
    title: "CLI and Terminal TUI | Pantheon Docs",
    description: "The two surface terminal workspace, the exact key map, slash commands, overlays, the queue, and terminal protocols.",
  },
  {
    dir: "docs/mobile-and-push",
    title: "Mobile PWA and Web Push | Pantheon Docs",
    description: "Installing Pantheon on iOS Home Screen, RFC 8291 Web Push with auto-generated VAPID keys, Settings drawer, and reviewing a decision on your phone.",
  },
  {
    dir: "docs/subscription-runner",
    title: "Subscription Runner | Pantheon Docs",
    description: "Optional non-root sidecar for official subscription CLIs, interactive OAuth login, and drift-tolerant quota probes.",
  },
  {
    dir: "docs/security",
    title: "Security and Operations | Pantheon Docs",
    description: "Threat model, bearer and OIDC auth, WASM and worker Job hardening, secret scanning, SLSA attestations, and backups.",
  },
  {
    dir: "docs/api",
    title: "HTTP API Reference | Pantheon Docs",
    description: "Live OpenAPI 3.1.0 reference, pantheon api commands, and the operation groups of the control plane.",
  },
  {
    dir: "api",
    title: "API Reference | Pantheon",
    description: "Interactive OpenAPI 3.1.0 reference and copyable pantheon api commands for every Pantheon control plane operation.",
  },
];

for (const r of routes) {
  const targetDir = path.join(distDir, r.dir);
  fs.mkdirSync(targetDir, { recursive: true });
  const html = baseHtml
    .replace(/<title>[^<]*<\/title>/, `<title>${r.title}</title>`)
    .replace(
      /<meta\s+name="description"\s+content="[^"]*"\s*\/>/,
      `<meta name="description" content="${r.description}" />`
    );
  fs.writeFileSync(path.join(targetDir, "index.html"), html, "utf8");
}

for (const required of ["openapi.json", "install.sh", "banner.jpg", "_headers"]) {
  const p = path.join(distDir, required);
  if (!fs.existsSync(p)) {
    throw new Error(`Missing required built asset: ${p}`);
  }
}

console.log(`Prerendered ${routes.length} static route entrypoints in ${distDir}`);
