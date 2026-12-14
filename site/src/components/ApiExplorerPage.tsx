import React, { useEffect, useMemo, useState } from "react";
import { Check, ChevronDown, ChevronRight, Copy, Download, Search } from "lucide-react";

interface OpenAPIParam {
  name: string;
  in: string;
  required?: boolean;
  description?: string;
  schema?: { type?: string };
}

interface OpenAPISchemaProp {
  type?: string;
  description?: string;
  items?: { type?: string };
}

interface OpenAPIOperation {
  operationId: string;
  summary?: string;
  tags?: string[];
  parameters?: OpenAPIParam[];
  requestBody?: {
    required?: boolean;
    content?: {
      "application/json"?: {
        schema?: {
          type?: string;
          required?: string[];
          properties?: Record<string, OpenAPISchemaProp>;
        };
      };
    };
  };
}

interface OpenAPIDoc {
  openapi: string;
  info: { title: string; version: string; description?: string };
  tags?: Array<{ name: string }>;
  paths: Record<string, Record<string, OpenAPIOperation>>;
}

interface FlatOperation {
  id: string;
  resource: string;
  action: string;
  tag: string;
  method: string;
  path: string;
  summary: string;
  params: OpenAPIParam[];
  bodyProps: Array<{ name: string; type: string; required: boolean; description: string }>;
  cliCommand: string;
  curlCommand: string;
}

function toFlagName(name: string): string {
  return name.replace(/_/g, "-");
}

function sampleValueForType(type: string, name: string): string {
  if (type === "boolean") return "true";
  if (type === "integer" || type === "number") return "10";
  if (type === "array") return "item";
  return `<${name}>`;
}

function buildCliCommand(
  resource: string,
  action: string,
  params: OpenAPIParam[],
  bodyProps: Array<{ name: string; type: string; required: boolean }>
): string {
  const parts = ["pantheon", "api", resource];
  if (action && action !== "get" && action !== "list") {
    parts.push(action);
  } else if (action) {
    parts.push(action);
  }
  for (const p of params.filter((x) => x.in === "path")) {
    parts.push(`<${p.name}>`);
  }
  for (const p of params.filter((x) => x.in === "query" && x.required)) {
    parts.push(`--${toFlagName(p.name)}`, `"${sampleValueForType(p.schema?.type || "string", p.name)}"`);
  }
  const requiredBody = bodyProps.filter((b) => b.required);
  const shownBody = requiredBody.length > 0 ? requiredBody : bodyProps.slice(0, 2);
  for (const b of shownBody) {
    if (b.type === "boolean") {
      parts.push(`--${toFlagName(b.name)}`);
    } else {
      parts.push(`--${toFlagName(b.name)}`, `"${sampleValueForType(b.type, b.name)}"`);
    }
  }
  return parts.join(" ");
}

function buildCurlCommand(
  method: string,
  path: string,
  bodyProps: Array<{ name: string; type: string; required: boolean }>
): string {
  const upper = method.toUpperCase();
  const base = `curl -sS -X ${upper} -H "Authorization: Bearer $PANTHEON_TOKEN"`;
  if (bodyProps.length === 0) {
    return `${base} "https://<your-pantheon-host>${path}"`;
  }
  const sample: Record<string, unknown> = {};
  const fields = bodyProps.filter((b) => b.required);
  const chosen = fields.length > 0 ? fields : bodyProps.slice(0, 2);
  for (const b of chosen) {
    if (b.type === "boolean") sample[b.name] = true;
    else if (b.type === "integer" || b.type === "number") sample[b.name] = 10;
    else if (b.type === "array") sample[b.name] = [];
    else sample[b.name] = `<${b.name}>`;
  }
  return `${base} -H "Content-Type: application/json" -d '${JSON.stringify(sample)}' "https://<your-pantheon-host>${path}"`;
}

function methodColor(method: string): string {
  switch (method.toUpperCase()) {
    case "GET":
      return "text-[#0891b2] dark:text-[#22d3ee] border-[#0891b2]/30 dark:border-[#22d3ee]/30";
    case "POST":
      return "text-[#059669] dark:text-[#34d399] border-[#059669]/30 dark:border-[#34d399]/30";
    case "PUT":
      return "text-[#d97706] dark:text-[#f59e0b] border-[#d97706]/30 dark:border-[#f59e0b]/30";
    case "DELETE":
      return "text-[#dc2626] dark:text-[#f87171] border-[#dc2626]/30 dark:border-[#f87171]/30";
    default:
      return "text-[var(--muted)] border-[var(--border)]";
  }
}

export const ApiExplorerPage: React.FC = () => {
  const [spec, setSpec] = useState<OpenAPIDoc | null>(null);
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");
  const [activeTag, setActiveTag] = useState("all");
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [copiedKey, setCopiedKey] = useState("");

  useEffect(() => {
    let active = true;
    fetch("/openapi.json")
      .then((res) => {
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        return res.json() as Promise<OpenAPIDoc>;
      })
      .then((doc) => {
        if (active) setSpec(doc);
      })
      .catch((err) => {
        if (active) setError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      active = false;
    };
  }, []);

  const operations = useMemo<FlatOperation[]>(() => {
    if (!spec) return [];
    const list: FlatOperation[] = [];
    for (const [path, methods] of Object.entries(spec.paths || {})) {
      for (const [method, op] of Object.entries(methods || {})) {
        const opId = op.operationId || `${method}.${path}`;
        const [resource, action] = opId.includes(".") ? opId.split(".", 2) : [op.tags?.[0] || "api", opId];
        const tag = op.tags?.[0] || resource;
        const params = op.parameters || [];
        const schema = op.requestBody?.content?.["application/json"]?.schema;
        const reqSet = new Set(schema?.required || []);
        const bodyProps = Object.entries(schema?.properties || {})
          .map(([name, prop]) => ({
            name,
            type: prop.type || "string",
            required: reqSet.has(name),
            description: prop.description || "",
          }))
          .sort((a, b) => Number(b.required) - Number(a.required) || a.name.localeCompare(b.name));

        list.push({
          id: `${method.toUpperCase()} ${path}`,
          resource,
          action,
          tag,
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
    for (const op of operations) {
      counts.set(op.tag, (counts.get(op.tag) || 0) + 1);
    }
    return Array.from(counts.entries()).sort((a, b) => a[0].localeCompare(b[0]));
  }, [operations]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return operations.filter((op) => {
      if (activeTag !== "all" && op.tag !== activeTag) return false;
      if (!q) return true;
      return (
        op.path.toLowerCase().includes(q) ||
        op.resource.toLowerCase().includes(q) ||
        op.action.toLowerCase().includes(q) ||
        op.summary.toLowerCase().includes(q) ||
        op.method.toLowerCase().includes(q) ||
        op.params.some((p) => p.name.toLowerCase().includes(q)) ||
        op.bodyProps.some((b) => b.name.toLowerCase().includes(q))
      );
    });
  }, [operations, activeTag, query]);

  const copyText = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((cur) => (cur === key ? "" : cur)), 1600);
    } catch {
      // Ignore clipboard error
    }
  };

  return (
    <div className="mx-auto max-w-6xl px-4 sm:px-6 py-10 sm:py-14">
      <div className="flex flex-col md:flex-row md:items-end md:justify-between gap-6 pb-8 border-b border-[var(--border)]">
        <div className="max-w-2xl">
          <h1 className="font-display text-3xl sm:text-4xl font-semibold tracking-[-0.025em] text-[var(--text)]">
            API Reference
          </h1>
          <p className="mt-2.5 text-sm sm:text-base text-[var(--muted)] leading-relaxed">
            Generated directly from Pantheon control plane routes as OpenAPI{" "}
            {spec?.openapi || "3.1.0"} ({spec?.info?.version || "latest"}). Every operation works
            over HTTP or directly through <code className="font-mono text-[var(--accent)]">pantheon api</code>.
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-3 shrink-0">
          <a
            href="/openapi.json"
            download="pantheon-openapi.json"
            className="inline-flex items-center gap-2 border border-[var(--border-strong)] bg-[var(--surface)] px-4 py-2.5 text-xs font-mono text-[var(--text)] hover:border-[var(--accent)] transition-colors"
          >
            <Download className="w-3.5 h-3.5 text-[var(--accent)]" />
            <span>openapi.json</span>
          </a>
        </div>
      </div>

      {/* Search + Resource Filters */}
      <div className="mt-6 space-y-4">
        <div className="relative">
          <Search className="w-4 h-4 text-[var(--muted)] absolute left-3.5 top-1/2 -translate-y-1/2 pointer-events-none" />
          <input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Filter by path, resource, action, or parameter (for example stream.suggest or steer)"
            className="w-full border border-[var(--border)] bg-[var(--surface)] pl-10 pr-4 py-2.5 text-sm text-[var(--text)] placeholder:text-[var(--muted)] focus:outline-none focus:border-[var(--accent)]"
          />
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            onClick={() => setActiveTag("all")}
            className={`px-2.5 py-1 text-xs font-mono border transition-colors cursor-pointer ${
              activeTag === "all"
                ? "border-[var(--accent)] text-[var(--accent)] bg-[var(--elevated)]"
                : "border-[var(--border)] text-[var(--muted)] hover:text-[var(--text)]"
            }`}
          >
            all ({operations.length})
          </button>
          {tags.map(([tag, count]) => (
            <button
              key={tag}
              type="button"
              onClick={() => setActiveTag(tag)}
              className={`px-2.5 py-1 text-xs font-mono border transition-colors cursor-pointer ${
                activeTag === tag
                  ? "border-[var(--accent)] text-[var(--accent)] bg-[var(--elevated)]"
                  : "border-[var(--border)] text-[var(--muted)] hover:text-[var(--text)]"
              }`}
            >
              {tag} ({count})
            </button>
          ))}
        </div>
      </div>

      {error && (
        <div className="mt-8 border border-red-500/40 bg-red-500/10 p-4 text-sm text-red-400">
          Failed to load OpenAPI specification: {error}
        </div>
      )}

      {/* Operations List */}
      <div className="mt-6 border border-[var(--border)] divide-y divide-[var(--border)] bg-[var(--surface)]">
        {filtered.map((op) => {
          const isOpen = !!expanded[op.id];
          return (
            <div key={op.id}>
              <button
                type="button"
                onClick={() => setExpanded((prev) => ({ ...prev, [op.id]: !prev[op.id] }))}
                className="w-full text-left px-4 py-3.5 flex flex-col sm:flex-row sm:items-center gap-2 sm:gap-4 hover:bg-[var(--elevated)]/60 transition-colors cursor-pointer"
              >
                <div className="flex items-center gap-2.5 min-w-0">
                  {isOpen ? (
                    <ChevronDown className="w-4 h-4 text-[var(--muted)] shrink-0" />
                  ) : (
                    <ChevronRight className="w-4 h-4 text-[var(--muted)] shrink-0" />
                  )}
                  <span
                    className={`font-mono text-[11px] font-medium px-2 py-0.5 border w-16 text-center shrink-0 ${methodColor(
                      op.method
                    )}`}
                  >
                    {op.method}
                  </span>
                  <span className="font-mono text-xs sm:text-sm text-[var(--text)] truncate">
                    {op.path}
                  </span>
                </div>
                <div className="sm:ml-auto flex items-center gap-3 pl-6 sm:pl-0">
                  <span className="text-xs text-[var(--muted)] line-clamp-1">{op.summary}</span>
                  <span className="hidden lg:inline font-mono text-[11px] text-[var(--muted)] shrink-0">
                    {op.resource}.{op.action}
                  </span>
                </div>
              </button>

              {isOpen && (
                <div className="px-4 sm:px-6 pb-5 pt-2 bg-[var(--bg)] border-t border-[var(--border)] space-y-5">
                  <div className="text-sm text-[var(--text)]">{op.summary}</div>

                  {/* CLI Command */}
                  <div className="space-y-1.5">
                    <div className="flex items-center justify-between">
                      <span className="text-xs font-medium text-[var(--muted)]">CLI command</span>
                      <button
                        type="button"
                        onClick={() => void copyText(`cli:${op.id}`, op.cliCommand)}
                        className="inline-flex items-center gap-1 text-xs font-mono text-[var(--muted)] hover:text-[var(--accent)] cursor-pointer"
                      >
                        {copiedKey === `cli:${op.id}` ? (
                          <Check className="w-3.5 h-3.5 text-[var(--accent)]" />
                        ) : (
                          <Copy className="w-3.5 h-3.5" />
                        )}
                        <span>{copiedKey === `cli:${op.id}` ? "Copied" : "Copy"}</span>
                      </button>
                    </div>
                    <pre className="overflow-x-auto border border-[var(--border)] bg-[var(--code-bg)] text-[var(--code-text)] px-3.5 py-2.5 text-xs font-mono">
                      <code>{op.cliCommand}</code>
                    </pre>
                  </div>

                  {/* curl Command */}
                  <div className="space-y-1.5">
                    <div className="flex items-center justify-between">
                      <span className="text-xs font-medium text-[var(--muted)]">HTTP example</span>
                      <button
                        type="button"
                        onClick={() => void copyText(`curl:${op.id}`, op.curlCommand)}
                        className="inline-flex items-center gap-1 text-xs font-mono text-[var(--muted)] hover:text-[var(--accent)] cursor-pointer"
                      >
                        {copiedKey === `curl:${op.id}` ? (
                          <Check className="w-3.5 h-3.5 text-[var(--accent)]" />
                        ) : (
                          <Copy className="w-3.5 h-3.5" />
                        )}
                        <span>{copiedKey === `curl:${op.id}` ? "Copied" : "Copy"}</span>
                      </button>
                    </div>
                    <pre className="overflow-x-auto border border-[var(--border)] bg-[var(--code-bg)] text-[var(--code-text)] px-3.5 py-2.5 text-xs font-mono">
                      <code>{op.curlCommand}</code>
                    </pre>
                  </div>

                  {/* Parameters */}
                  {op.params.length > 0 && (
                    <div className="space-y-2">
                      <div className="text-xs font-medium text-[var(--muted)]">Parameters</div>
                      <div className="overflow-x-auto border border-[var(--border)] bg-[var(--surface)]">
                        <table className="w-full text-xs">
                          <thead>
                            <tr className="border-b border-[var(--border)] text-left text-[var(--muted)]">
                              <th className="px-3 py-2 font-medium">Name</th>
                              <th className="px-3 py-2 font-medium">In</th>
                              <th className="px-3 py-2 font-medium">Type</th>
                              <th className="px-3 py-2 font-medium">Description</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[var(--border)]">
                            {op.params.map((p) => (
                              <tr key={`${p.in}:${p.name}`}>
                                <td className="px-3 py-2 font-mono text-[var(--text)]">
                                  {p.name}
                                  {p.required && <span className="ml-1 text-[var(--accent)]">*</span>}
                                </td>
                                <td className="px-3 py-2 font-mono text-[var(--muted)]">{p.in}</td>
                                <td className="px-3 py-2 font-mono text-[var(--muted)]">
                                  {p.schema?.type || "string"}
                                </td>
                                <td className="px-3 py-2 text-[var(--muted)]">{p.description || ""}</td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </div>
                  )}

                  {/* Request Body Schema */}
                  {op.bodyProps.length > 0 && (
                    <div className="space-y-2">
                      <div className="text-xs font-medium text-[var(--muted)]">
                        JSON request body
                      </div>
                      <div className="overflow-x-auto border border-[var(--border)] bg-[var(--surface)]">
                        <table className="w-full text-xs">
                          <thead>
                            <tr className="border-b border-[var(--border)] text-left text-[var(--muted)]">
                              <th className="px-3 py-2 font-medium">Field</th>
                              <th className="px-3 py-2 font-medium">Type</th>
                              <th className="px-3 py-2 font-medium">CLI Flag</th>
                              <th className="px-3 py-2 font-medium">Description</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[var(--border)]">
                            {op.bodyProps.map((b) => (
                              <tr key={b.name}>
                                <td className="px-3 py-2 font-mono text-[var(--text)]">
                                  {b.name}
                                  {b.required && <span className="ml-1 text-[var(--accent)]">*</span>}
                                </td>
                                <td className="px-3 py-2 font-mono text-[var(--muted)]">{b.type}</td>
                                <td className="px-3 py-2 font-mono text-[var(--accent)]">
                                  --{toFlagName(b.name)}
                                </td>
                                <td className="px-3 py-2 text-[var(--muted)]">{b.description}</td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </div>
                  )}
                </div>
              )}
            </div>
          );
        })}

        {spec && filtered.length === 0 && (
          <div className="px-4 py-10 text-center text-sm text-[var(--muted)]">
            No operations matched "{query}".
          </div>
        )}
      </div>
    </div>
  );
};
