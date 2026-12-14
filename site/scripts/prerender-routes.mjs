import fs from "node:fs";
import path from "node:path";

const distDir = path.resolve("dist");
const baseHtml = fs.readFileSync(path.join(distDir, "index.html"), "utf8");

const routes = [
  {
    dir: "docs",
    title: "Documentation | Pantheon",
    description: "Quickstart, architecture, declarative configuration schema, CLI and TUI, subscription runner, and security documentation for Pantheon.",
  },
  {
    dir: "docs/quickstart",
    title: "Quickstart | Pantheon Docs",
    description: "Run Pantheon locally with SQLite or deploy to Kubernetes with PostgreSQL, Restate, and agentgateway.",
  },
  {
    dir: "docs/architecture",
    title: "Architecture | Pantheon Docs",
    description: "Control plane, hybrid Brain storage, QuickJS-WASM Code Mode, and Restate durable workflows.",
  },
  {
    dir: "docs/configuration",
    title: "Configuration Schema | Pantheon Docs",
    description: "Helm values, declarative 5-role model routing, and XDG client config.toml reference.",
  },
  {
    dir: "docs/cli-tui",
    title: "CLI and TUI | Pantheon Docs",
    description: "Nine first-class commands, interactive terminal interface, ghost-text autocomplete, and remappable keybindings.",
  },
  {
    dir: "docs/subscription-runner",
    title: "Subscription Runner | Pantheon Docs",
    description: "Optional non-root sidecar for official subscription CLIs and fault-isolated quota probes.",
  },
  {
    dir: "docs/security",
    title: "Security Model | Pantheon Docs",
    description: "Control plane authentication, QuickJS-WASM sandboxing, hardened Kubernetes worker Jobs, and build provenance.",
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
