import { useState } from "react";
import { Check, ChevronDown, ChevronRight, Terminal, X } from "lucide-react";
import type { ToolTrace } from "../api";

function parseArgsObject(raw: unknown): Record<string, unknown> | null {
  if (!raw) return null;
  if (typeof raw === "object" && !Array.isArray(raw)) return raw as Record<string, unknown>;
  if (typeof raw === "string") {
    const trimmed = raw.trim();
    if (trimmed.startsWith("{")) {
      try {
        const parsed = JSON.parse(trimmed) as unknown;
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
          return parsed as Record<string, unknown>;
        }
      } catch {
        return null;
      }
    }
  }
  return null;
}

function summarizeCodeScript(code: string): { verb: string; detail: string } {
  const cleaned = code
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line && !line.startsWith("//"));
  const joined = cleaned.join(" ");
  if (/pantheon\.startRun\s*\(/.test(joined)) return { verb: "dispatch", detail: extractQuotedArg(joined, "startRun") || "agent run" };
  if (/pantheon\.syncSpace\s*\(/.test(joined)) return { verb: "sync", detail: extractQuotedArg(joined, "syncSpace") || "space" };
  if (/pantheon\.pushSpace\s*\(/.test(joined)) return { verb: "push", detail: extractQuotedArg(joined, "pushSpace") || "space" };
  if (/pantheon\.tagSpace\s*\(/.test(joined)) return { verb: "tag", detail: extractQuotedArg(joined, "tagSpace") || "release" };
  if (/pantheon\.landChange\s*\(/.test(joined)) return { verb: "land", detail: extractQuotedArg(joined, "landChange") || "change" };
  if (/pantheon\.undoChange\s*\(/.test(joined)) return { verb: "undo", detail: extractQuotedArg(joined, "undoChange") || "change" };
  if (/pantheon\.rescueRun\s*\(/.test(joined)) return { verb: "rescue", detail: extractQuotedArg(joined, "rescueRun") || "change" };
  if (/mcp\.call\s*\(/.test(joined)) return { verb: "mcp", detail: extractQuotedArg(joined, "call") || "tool" };
  if (/pantheon\.gitRead\s*\(/.test(joined)) return { verb: "read", detail: extractQuotedArg(joined, "gitRead") || "file" };
  if (/pantheon\.gitLog\s*\(/.test(joined)) return { verb: "git", detail: "log" };
  if (/pantheon\.searchSymbols\s*\(/.test(joined)) return { verb: "search", detail: extractQuotedArg(joined, "searchSymbols") || "symbols" };
  if (/pantheon\.webSearch\s*\(/.test(joined)) return { verb: "web", detail: extractQuotedArg(joined, "webSearch") || "search" };
  if (/pantheon\.webFetch\s*\(/.test(joined)) return { verb: "fetch", detail: extractQuotedArg(joined, "webFetch") || "url" };
  if (/pantheon\.get\s*\(/.test(joined)) return { verb: "get", detail: extractQuotedArg(joined, "get") || "api" };
  const first = cleaned[0] || "";
  return { verb: "code", detail: first.slice(0, 72) };
}

function extractQuotedArg(src: string, fnName: string): string {
  const re = new RegExp(`${fnName}\\s*\\(\\s*["'\`]([^"'\`]{1,64})["'\`]`);
  const m = re.exec(src);
  return m ? m[1] : "";
}

export function formatToolHeader(trace: ToolTrace): { verb: string; detail: string } {
  const rawName = (trace.name || "tool").trim();
  const obj = parseArgsObject(trace.arguments);
  const strArg = (key: string) => (obj && typeof obj[key] === "string" ? (obj[key] as string).trim() : "");

  if (rawName === "execute_code" || rawName === "code") {
    const code = strArg("code") || (typeof trace.arguments === "string" ? trace.arguments : "");
    if (code) return summarizeCodeScript(code);
    return { verb: "code", detail: "" };
  }
  if (rawName === "discover_apis" || rawName === "tools") {
    const q = strArg("query") || strArg("q");
    return { verb: "tools", detail: q || "discover" };
  }
  if (rawName === "use") {
    return { verb: "use", detail: strArg("tool") || strArg("name") || "" };
  }
  if (rawName === "read_file" || rawName === "repo.read_file") {
    return { verb: "read", detail: strArg("path") || "" };
  }
  if (rawName === "edit_file" || rawName === "write_file") {
    return { verb: rawName === "write_file" ? "write" : "edit", detail: strArg("path") || "" };
  }
  if (rawName === "search" || rawName === "repo.search") {
    return { verb: "search", detail: strArg("pattern") || strArg("query") || "" };
  }
  if (rawName === "run" || rawName === "bash" || rawName === "shell") {
    return { verb: "run", detail: strArg("command") || strArg("cmd") || "" };
  }
  const detail = strArg("path") || strArg("query") || strArg("command") || strArg("url") || strArg("space_id") || "";
  return { verb: rawName.replace(/^repo\./, ""), detail: detail.slice(0, 72) };
}

function isToolError(trace: ToolTrace): boolean {
  if (trace.is_error) return true;
  const out = (trace.output || "").trim();
  return /^(error|failed|fatal|panic|referenceerror|typeerror|syntaxerror):/i.test(out);
}

function formatDuration(ms?: number): string {
  if (!ms || ms <= 0) return "";
  return ms >= 1000 ? `${(ms / 1000).toFixed(1)}s` : `${Math.round(ms)}ms`;
}

function formatArgsDisplay(raw: unknown): string {
  if (raw === undefined || raw === null || raw === "") return "";
  if (typeof raw === "string") {
    const trimmed = raw.trim();
    if (trimmed.startsWith("{") || trimmed.startsWith("[")) {
      try {
        const parsed = JSON.parse(trimmed) as Record<string, unknown>;
        if (parsed && typeof parsed === "object" && typeof parsed.code === "string" && Object.keys(parsed).length === 1) {
          return parsed.code;
        }
        return JSON.stringify(parsed, null, 2);
      } catch {
        return trimmed;
      }
    }
    return trimmed;
  }
  if (typeof raw === "object" && !Array.isArray(raw)) {
    const rec = raw as Record<string, unknown>;
    if (typeof rec.code === "string" && Object.keys(rec).length === 1) return rec.code;
  }
  try {
    return JSON.stringify(raw, null, 2);
  } catch {
    return String(raw);
  }
}

function errorPreview(output: string): string {
  const first = output
    .split("\n")
    .map((line) => line.trim())
    .find(Boolean) || "";
  return first.slice(0, 140);
}

interface ToolTraceBlockProps {
  traces?: ToolTrace[];
  streaming?: boolean;
}

export function ToolTraceBlock({ traces, streaming }: ToolTraceBlockProps) {
  const [openMap, setOpenMap] = useState<Record<number, boolean>>({});
  if (!traces || traces.length === 0) return null;

  return (
    <div className="my-2 space-y-1.5 min-w-0" data-tool-traces>
      {traces.map((trace, idx) => {
        const running = Boolean(streaming && !trace.output && idx === traces.length - 1);
        const failed = !running && isToolError(trace);
        const { verb, detail } = formatToolHeader(trace);
        const dur = formatDuration(trace.duration_ms);
        const open = Boolean(openMap[idx]);
        const argsText = formatArgsDisplay(trace.arguments);
        const outputText = (trace.output || "").trim();
        const hasBody = Boolean(argsText || outputText);

        return (
          <div
            key={`${idx}-${trace.name}`}
            data-tool-row={running ? "running" : failed ? "error" : "done"}
            className={`min-w-0 overflow-hidden rounded-xl border text-xs transition-colors ${
              failed
                ? "border-[var(--crimson)]/35 bg-[var(--crimson)]/[0.05]"
                : running
                  ? "border-[var(--oculus)]/40 bg-[var(--oculus-dim)]/55"
                  : "border-[var(--hairline)] bg-[var(--stone-1)]"
            }`}
          >
            <button
              type="button"
              disabled={!hasBody}
              onClick={() => hasBody && setOpenMap((prev) => ({ ...prev, [idx]: !prev[idx] }))}
              aria-expanded={open}
              className="flex min-h-9 w-full min-w-0 items-center gap-2 px-2.5 py-1.5 text-left hover:bg-[var(--stone-2)]/60 disabled:cursor-default cursor-pointer"
            >
              <span className="shrink-0 grid h-4 w-4 place-items-center" aria-hidden="true">
                {running ? (
                  <span className="h-2 w-2 animate-pulse rounded-full bg-[var(--oculus)]" />
                ) : failed ? (
                  <X className="h-3.5 w-3.5 text-[var(--crimson)]" />
                ) : (
                  <Check className="h-3.5 w-3.5 text-emerald-600 dark:text-emerald-400" />
                )}
              </span>

              <span className="shrink-0 inline-flex items-center gap-1 rounded-md bg-[var(--stone-2)] px-1.5 py-0.5 font-mono text-[11px] font-semibold text-[var(--ink-primary)]">
                <Terminal className="h-2.5 w-2.5 text-[var(--ink-muted)]" aria-hidden="true" />
                <span>{verb}</span>
              </span>

              {detail && (
                <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-[var(--ink-secondary)]">
                  {detail}
                </span>
              )}
              {!detail && <span className="flex-1" />}

              {dur && (
                <span className="shrink-0 font-mono text-[10px] tabular-nums text-[var(--ink-muted)]">
                  {dur}
                </span>
              )}

              {hasBody && (
                <span className="shrink-0 text-[var(--ink-muted)]" aria-hidden="true">
                  {open ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                </span>
              )}
            </button>

            {failed && !open && outputText && (
              <div className="border-t border-[var(--crimson)]/20 px-3 py-1.5 font-mono text-[11px] text-[var(--crimson)] break-words [overflow-wrap:anywhere]">
                {errorPreview(outputText)}
              </div>
            )}

            {open && hasBody && (
              <div className="border-t border-[var(--hairline)] bg-[var(--stone-0)]/70 px-3 py-2 space-y-2 min-w-0">
                {argsText && (
                  <div className="space-y-1 min-w-0">
                    <div className="text-[10px] font-semibold uppercase tracking-wide text-[var(--ink-muted)]">Input</div>
                    <pre className="max-h-48 overflow-auto rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)] p-2 font-mono text-[11px] leading-relaxed text-[var(--ink-primary)] whitespace-pre-wrap break-words [overflow-wrap:anywhere]">
                      {argsText}
                    </pre>
                  </div>
                )}
                {outputText && (
                  <div className="space-y-1 min-w-0">
                    <div className="text-[10px] font-semibold uppercase tracking-wide text-[var(--ink-muted)]">Output</div>
                    <pre className={`max-h-60 overflow-auto rounded-lg border p-2 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-words [overflow-wrap:anywhere] ${
                      failed
                        ? "border-[var(--crimson)]/30 bg-[var(--crimson)]/[0.04] text-[var(--crimson)]"
                        : "border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--ink-secondary)]"
                    }`}>
                      {outputText}
                    </pre>
                  </div>
                )}
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
