import { useEffect, useMemo, useState, type ReactNode } from "react";
import { ChevronDown, ChevronRight, Download, Search } from "lucide-react";
import { CodeBlock, OculusBeam } from "@pantheon/ui";

interface OpenAPIParam { name: string; in: string; required?: boolean; description?: string; schema?: { type?: string }; }
interface OpenAPISchemaProp { type?: string; description?: string; items?: { type?: string }; }
interface OpenAPIOperation {
  operationId: string;
  summary?: string;
  tags?: string[];
  parameters?: OpenAPIParam[];
  requestBody?: { content?: { "application/json"?: { schema?: { required?: string[]; properties?: Record<string, OpenAPISchemaProp> } } } };
}
interface OpenAPIDoc { openapi: string; info: { title: string; version: string }; paths: Record<string, Record<string, OpenAPIOperation>>; }
interface BodyProp { name: string; type: string; required: boolean; description: string; }
interface FlatOperation { id: string; resource: string; action: string; tag: string; method: string; path: string; summary: string; params: OpenAPIParam[]; bodyProps: BodyProp[]; cliCommand: string; curlCommand: string; }

const toFlagName = (name: string) => name.replace(/_/g, "-");
const sampleForType = (type: string, name: string) => (type === "boolean" ? "true" : type === "integer" || type === "number" ? "10" : type === "array" ? "item" : `<${name}>`);

function buildCliCommand(resource: string, action: string, params: OpenAPIParam[], bodyProps: BodyProp[]): string {
  const parts = ["pantheon", "api", resource, ...(action ? [action] : [])];
  for (const p of params.filter((x) => x.in === "path")) parts.push(`<${p.name}>`);
  for (const p of params.filter((x) => x.in === "query" && x.required)) parts.push(`--${toFlagName(p.name)}`, `"${sampleForType(p.schema?.type || "string", p.name)}"`);
  const req = bodyProps.filter((b) => b.required);
  for (const b of req.length ? req : bodyProps.slice(0, 2)) {
    parts.push(`--${toFlagName(b.name)}`);
    if (b.type !== "boolean") parts.push(`"${sampleForType(b.type, b.name)}"`);
  }
  return parts.join(" ");
}

function buildCurlCommand(method: string, path: string, bodyProps: BodyProp[]): string {
  const base = `curl -sS -X ${method.toUpperCase()} -H "Authorization: Bearer $PANTHEON_TOKEN"`;
  if (!bodyProps.length) return `${base} "https://<your-pantheon-host>${path}"`;
  const sample: Record<string, unknown> = {};
  const req = bodyProps.filter((b) => b.required);
  for (const b of req.length ? req : bodyProps.slice(0, 2)) {
    sample[b.name] = b.type === "boolean" ? true : b.type === "integer" || b.type === "number" ? 10 : b.type === "array" ? [] : `<${b.name}>`;
  }
  return `${base} -H "Content-Type: application/json" -d '${JSON.stringify(sample)}' "https://<your-pantheon-host>${path}"`;
}

const METHOD_COLORS: Record<string, string> = {
  GET: "text-[#0891b2] dark:text-[#22d3ee] bg-[#0891b2]/10 dark:bg-[#22d3ee]/10 border-[#0891b2]/30 dark:border-[#22d3ee]/30",
  POST: "text-[#059669] dark:text-[#34d399] bg-[#059669]/10 dark:bg-[#34d399]/10 border-[#059669]/30 dark:border-[#34d399]/30",
  PUT: "text-[#d97706] dark:text-[#f59e0b] bg-[#d97706]/10 dark:bg-[#f59e0b]/10 border-[#d97706]/30 dark:border-[#f59e0b]/30",
  DELETE: "text-[#dc2626] dark:text-[#f87171] bg-[#dc2626]/10 dark:bg-[#f87171]/10 border-[#dc2626]/30 dark:border-[#f87171]/30",
};

function SchemaTable({ title, headers, rows }: { title: string; headers: string[]; rows: Array<{ key: string; cells: ReactNode[] }> }) {
  return (
    <div className="space-y-2">
      <div className="text-xs font-medium text-[var(--ink-secondary)]">{title}</div>
      <div className="overflow-x-auto rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]">
        <table className="w-full text-xs">
          <thead>
            <tr className="border-b border-[var(--hairline)] bg-[var(--stone-2)]/70 text-left text-[var(--ink-secondary)]">
              {headers.map((h) => <th key={h} className="px-3.5 py-2.5 font-medium">{h}</th>)}
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--hairline)]">
            {rows.map((r) => (
              <tr key={r.key}>{r.cells.map((cell, ci) => <td key={ci} className="px-3.5 py-2.5">{cell}</td>)}</tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}

export function ApiExplorerPage() {
  const [spec, setSpec] = useState<OpenAPIDoc | null>(null);
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");
  const [activeTag, setActiveTag] = useState("all");
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});

  useEffect(() => {
    let active = true;
    fetch("/openapi.json")
      .then((res) => { if (!res.ok) throw new Error(`HTTP ${res.status}`); return res.json() as Promise<OpenAPIDoc>; })
      .then((doc) => { if (active) setSpec(doc); })
      .catch((err) => { if (active) setError(err instanceof Error ? err.message : String(err)); });
    return () => { active = false; };
  }, []);

  const operations = useMemo<FlatOperation[]>(() => {
    if (!spec) return [];
    const list: FlatOperation[] = [];
    for (const [path, methods] of Object.entries(spec.paths || {})) {
      for (const [method, op] of Object.entries(methods || {})) {
        const opId = op.operationId || `${method}.${path}`;
        const [resource, action] = opId.includes(".") ? opId.split(".", 2) : [op.tags?.[0] || "api", opId];
        const params = op.parameters || [];
        const schema = op.requestBody?.content?.["application/json"]?.schema;
        const reqSet = new Set(schema?.required || []);
        const bodyProps = Object.entries(schema?.properties || {})
          .map(([name, prop]) => ({ name, type: prop.type || "string", required: reqSet.has(name), description: prop.description || "" }))
          .sort((a, b) => Number(b.required) - Number(a.required) || a.name.localeCompare(b.name));
        list.push({
          id: `${method.toUpperCase()} ${path}`,
          resource,
          action,
          tag: op.tags?.[0] || resource,
          method: method.toUpperCase(),
          path,
          summary: op.summary || "",
          params,
          bodyProps,
          cliCommand: buildCliCommand(resource, action, params, bodyProps),
          curlCommand: buildCurlCommand(method, path, bodyProps),
        });
      }
    }
    return list.sort((a, b) => a.tag.localeCompare(b.tag) || a.path.localeCompare(b.path) || a.method.localeCompare(b.method));
  }, [spec]);

  const tags = useMemo(() => {
    const counts = new Map<string, number>();
    for (const op of operations) counts.set(op.tag, (counts.get(op.tag) || 0) + 1);
    return [["all", operations.length] as [string, number], ...Array.from(counts.entries()).sort((a, b) => a[0].localeCompare(b[0]))];
  }, [operations]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return operations.filter((op) => {
      if (activeTag !== "all" && op.tag !== activeTag) return false;
      if (!q) return true;
      return [op.path, op.resource, op.action, op.summary, op.method, ...op.params.map((p) => p.name), ...op.bodyProps.map((b) => b.name)].some((s) => s.toLowerCase().includes(q));
    });
  }, [operations, activeTag, query]);

  return (
    <div className="mx-auto max-w-6xl px-4 sm:px-6 py-10 sm:py-14">
      <div className="flex flex-col md:flex-row md:items-end md:justify-between gap-6 pb-8 border-b border-[var(--hairline)]">
        <div className="max-w-2xl">
          <h1 className="font-display text-3xl sm:text-4xl font-semibold tracking-[-0.025em] text-[var(--ink-primary)]">API Reference</h1>
          <p className="mt-2.5 text-sm sm:text-base text-[var(--ink-secondary)] leading-relaxed">
            Generated directly from Pantheon control plane routes as OpenAPI {spec?.openapi || "3.1.0"} ({spec?.info?.version || "latest"}). Every operation works over HTTP or directly through <code className="font-mono text-[var(--oculus)]">pantheon api</code>.
          </p>
        </div>
        <a href="/openapi.json" download="pantheon-openapi.json" className="inline-flex items-center gap-2 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-4 py-2.5 text-xs font-mono text-[var(--ink-primary)] hover:border-[var(--oculus)] transition-colors duration-120 shrink-0">
          <Download className="w-3.5 h-3.5 text-[var(--oculus)]" /><span>openapi.json</span>
        </a>
      </div>

      <div className="mt-6 space-y-4">
        <div className="relative">
          <Search className="w-4 h-4 text-[var(--ink-muted)] absolute left-3.5 top-1/2 -translate-y-1/2 pointer-events-none" />
          <input type="search" value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Filter by path, resource, action, or parameter (for example stream.suggest or steer)" className="w-full rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] pl-10 pr-4 py-2.5 text-sm text-[var(--ink-primary)] placeholder:text-[var(--ink-muted)] focus:outline-none focus:border-[var(--oculus)] transition-colors" />
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          {tags.map(([tag, count]) => (
            <button key={tag} type="button" onClick={() => setActiveTag(tag)} className={`rounded-[2px] px-3 py-1 text-xs font-mono border transition-colors duration-120 cursor-pointer ${activeTag === tag ? "border-[var(--oculus)]/60 text-[var(--ink-primary)] bg-[var(--stone-2)]" : "border-[var(--hairline)] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]/50"}`}>
              {tag} ({count})
            </button>
          ))}
        </div>
      </div>

      {error && <div className="mt-8 rounded-none border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 p-4 text-sm text-[var(--crimson)]">Failed to load OpenAPI specification: {error}</div>}

      <div className="relative mt-6 rounded-none border border-[var(--hairline-strong)] divide-y divide-[var(--hairline)] bg-[var(--stone-1)] basalt-rim overflow-hidden">
        {!spec && !error && (
          <>
            <OculusBeam variant="hairline" tone="oculus" thickness={2} className="absolute inset-x-0 top-0" />
            <OculusBeam variant="shaft" tone="oculus" label="Loading OpenAPI specification" />
          </>
        )}
        {filtered.map((op) => {
          const isOpen = !!expanded[op.id];
          return (
            <div key={op.id}>
              <button type="button" onClick={() => setExpanded((p) => ({ ...p, [op.id]: !p[op.id] }))} className="w-full text-left px-4 sm:px-5 py-3.5 flex flex-col sm:flex-row sm:items-center gap-2 sm:gap-4 hover:bg-[var(--stone-2)]/60 transition-colors duration-120 cursor-pointer">
                <div className="flex items-center gap-2.5 min-w-0">
                  {isOpen ? <ChevronDown className="w-4 h-4 text-[var(--ink-secondary)] shrink-0" /> : <ChevronRight className="w-4 h-4 text-[var(--ink-secondary)] shrink-0" />}
                  <span className={`rounded-[2px] font-mono text-[11px] font-medium px-2 py-0.5 border w-16 text-center shrink-0 ${METHOD_COLORS[op.method] || "text-[var(--ink-secondary)] bg-[var(--stone-2)] border-[var(--hairline)]"}`}>{op.method}</span>
                  <span className="font-mono text-xs sm:text-sm text-[var(--ink-primary)] truncate">{op.path}</span>
                </div>
                <div className="sm:ml-auto flex items-center gap-3 pl-6 sm:pl-0">
                  <span className="text-xs text-[var(--ink-secondary)] line-clamp-1">{op.summary}</span>
                  <span className="hidden lg:inline rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-2)] px-2 py-0.5 font-mono text-[11px] text-[var(--ink-secondary)] shrink-0">{op.resource}.{op.action}</span>
                </div>
              </button>

              {isOpen && (
                <div className="px-4 sm:px-6 pb-6 pt-4 bg-[var(--stone-0)] border-t border-[var(--hairline)] space-y-5">
                  <div className="text-sm text-[var(--ink-primary)]">{op.summary}</div>
                  <CodeBlock label="pantheon api" code={op.cliCommand} className="my-0" />
                  <CodeBlock label="curl" code={op.curlCommand} className="my-0" />
                  {op.params.length > 0 && (
                    <SchemaTable
                      title="Parameters"
                      headers={["Name", "In", "Type", "Description"]}
                      rows={op.params.map((p) => ({
                        key: `${p.in}:${p.name}`,
                        cells: [
                          <span className="font-mono text-[var(--ink-primary)]">{p.name}{p.required && <span className="ml-1 text-[var(--oculus)]">*</span>}</span>,
                          <span className="font-mono text-[var(--ink-secondary)]">{p.in}</span>,
                          <span className="font-mono text-[var(--ink-secondary)]">{p.schema?.type || "string"}</span>,
                          <span className="text-[var(--ink-secondary)]">{p.description || ""}</span>,
                        ],
                      }))}
                    />
                  )}
                  {op.bodyProps.length > 0 && (
                    <SchemaTable
                      title="JSON request body"
                      headers={["Field", "Type", "CLI Flag", "Description"]}
                      rows={op.bodyProps.map((b) => ({
                        key: b.name,
                        cells: [
                          <span className="font-mono text-[var(--ink-primary)]">{b.name}{b.required && <span className="ml-1 text-[var(--oculus)]">*</span>}</span>,
                          <span className="font-mono text-[var(--ink-secondary)]">{b.type}</span>,
                          <span className="font-mono text-[var(--oculus)]">--{toFlagName(b.name)}</span>,
                          <span className="text-[var(--ink-secondary)]">{b.description}</span>,
                        ],
                      }))}
                    />
                  )}
                </div>
              )}
            </div>
          );
        })}
        {filtered.length === 0 && !error && <div className="px-6 py-12 text-center text-sm text-[var(--ink-secondary)]">No operations matched your filter.</div>}
      </div>
    </div>
  );
}
