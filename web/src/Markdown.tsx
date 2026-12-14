import React, { useState } from "react";
import { Check, Copy } from "lucide-react";

interface MarkdownProps {
  content: string;
  streaming?: boolean;
}

function isSafeHref(href: string): boolean {
  const s = href.trim().toLowerCase();
  return (
    s.startsWith("https://") ||
    s.startsWith("http://") ||
    s.startsWith("artifact://") ||
    s.startsWith("/preview/") ||
    s.startsWith("/api/v1/artifacts/")
  );
}

function resolveHref(href: string): string {
  const s = href.trim();
  if (s.startsWith("artifact://")) {
    const id = s.replace("artifact://", "");
    return `/api/v1/artifacts/${encodeURIComponent(id)}/download`;
  }
  return s;
}

function renderInline(text: string, keyPrefix: string): React.ReactNode[] {
  const nodes: React.ReactNode[] = [];
  const tokenRe = /(`[^`\n]+`|\*\*[^*\n]+\*\*|\*[^*\n]+\*|\[[^\]\n]+\]\(([^)\s]+)\))/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null;
  let idx = 0;

  while ((match = tokenRe.exec(text)) !== null) {
    if (match.index > lastIndex) {
      nodes.push(text.slice(lastIndex, match.index));
    }
    const raw = match[0];
    const key = `${keyPrefix}-${idx++}`;
    if (raw.startsWith("`") && raw.endsWith("`")) {
      nodes.push(
        <code
          key={key}
          className="font-mono text-[12px] px-1.5 py-0.5 bg-[#0891b2]/10 dark:bg-[#22d3ee]/12 text-[#0891b2] dark:text-[#22d3ee]"
        >
          {raw.slice(1, -1)}
        </code>
      );
    } else if (raw.startsWith("**") && raw.endsWith("**")) {
      nodes.push(
        <strong key={key} className="font-semibold text-[var(--cr-text)]">
          {raw.slice(2, -2)}
        </strong>
      );
    } else if (raw.startsWith("*") && raw.endsWith("*")) {
      nodes.push(
        <em key={key} className="italic">
          {raw.slice(1, -1)}
        </em>
      );
    } else if (raw.startsWith("[")) {
      const m = /^\[([^\]]+)\]\(([^)]+)\)$/.exec(raw);
      if (m && isSafeHref(m[2])) {
        nodes.push(
          <a
            key={key}
            href={resolveHref(m[2])}
            target="_blank"
            rel="noopener noreferrer"
            className="text-[#0891b2] dark:text-[#22d3ee] underline decoration-[#0891b2]/40 dark:decoration-[#22d3ee]/40 hover:decoration-current"
          >
            {m[1]}
          </a>
        );
      } else {
        nodes.push(raw);
      }
    }
    lastIndex = tokenRe.lastIndex;
  }

  if (lastIndex < text.length) {
    nodes.push(text.slice(lastIndex));
  }
  return nodes;
}

function CodeBlock({ lang, code }: { lang: string; code: string }) {
  const [copied, setCopied] = useState(false);

  const handleCopy = () => {
    void navigator.clipboard?.writeText(code);
    setCopied(true);
    setTimeout(() => setCopied(false), 1500);
  };

  return (
    <div className="my-2.5 border border-[var(--cr-border)] bg-[var(--cr-bg)] overflow-hidden">
      <div className="flex items-center justify-between px-3 py-1.5 border-b border-[var(--cr-border)] text-[11px] font-mono text-[var(--cr-muted)]">
        <span>{lang || "code"}</span>
        <button
          type="button"
          onClick={handleCopy}
          className="cr-press inline-flex items-center gap-1 text-[11px] hover:text-[var(--cr-text)] cursor-pointer"
        >
          {copied ? <Check className="w-3 h-3 text-[#059669] dark:text-[#34d399]" /> : <Copy className="w-3 h-3" />}
          <span>{copied ? "Copied" : "Copy"}</span>
        </button>
      </div>
      <pre className="p-3 overflow-x-auto text-xs font-mono leading-relaxed text-[var(--cr-text)]">
        <code>{code}</code>
      </pre>
    </div>
  );
}

function parseTableRow(line: string): string[] {
  return line
    .trim()
    .replace(/^\|/, "")
    .replace(/\|$/, "")
    .split("|")
    .map((c) => c.trim());
}

function isTableSeparator(line: string): boolean {
  const t = line.trim();
  return t.includes("|") && /^\|?[\s:-]+(\|[\s:-]+)+\|?$/.test(t);
}

export function Markdown({ content, streaming }: MarkdownProps) {
  const lines = (content || "").replace(/\r\n/g, "\n").split("\n");
  const blocks: React.ReactNode[] = [];

  let i = 0;
  let blockIdx = 0;

  while (i < lines.length) {
    const line = lines[i];

    // Fenced code block
    if (line.trim().startsWith("```")) {
      const lang = line.trim().slice(3).trim();
      const codeLines: string[] = [];
      i++;
      while (i < lines.length && !lines[i].trim().startsWith("```")) {
        codeLines.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      blocks.push(<CodeBlock key={`b-${blockIdx++}`} lang={lang} code={codeLines.join("\n")} />);
      continue;
    }

    // Blank line
    if (line.trim() === "") {
      i++;
      continue;
    }

    // Headings
    const hMatch = /^(#{1,3})\s+(.+)$/.exec(line.trim());
    if (hMatch) {
      const level = hMatch[1].length;
      const cls =
        level === 1
          ? "text-base font-semibold tracking-tight mt-3 mb-1.5 text-[var(--cr-text)]"
          : level === 2
          ? "text-sm font-semibold tracking-tight mt-3 mb-1 text-[var(--cr-text)]"
          : "text-xs font-semibold mt-2.5 mb-1 text-[var(--cr-text)]";
      blocks.push(
        <div key={`b-${blockIdx++}`} className={cls}>
          {renderInline(hMatch[2], `h-${blockIdx}`)}
        </div>
      );
      i++;
      continue;
    }

    // Pipe Markdown table
    if (line.includes("|") && i + 1 < lines.length && isTableSeparator(lines[i + 1])) {
      const headers = parseTableRow(line);
      const rows: string[][] = [];
      i += 2;
      while (i < lines.length && lines[i].includes("|") && lines[i].trim() !== "") {
        rows.push(parseTableRow(lines[i]));
        i++;
      }
      const key = `t-${blockIdx++}`;
      blocks.push(
        <div key={key} className="my-2.5 overflow-x-auto border border-[var(--cr-border)]">
          <table className="w-full text-left text-xs">
            <thead className="bg-[var(--cr-bg)] border-b border-[var(--cr-border)] text-[var(--cr-muted)]">
              <tr>
                {headers.map((h, hi) => (
                  <th key={hi} className="px-2.5 py-1.5 font-medium">
                    {renderInline(h, `${key}-h-${hi}`)}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--cr-border)]">
              {rows.map((r, ri) => (
                <tr key={ri}>
                  {r.map((cell, ci) => (
                    <td key={ci} className="px-2.5 py-1.5">
                      {renderInline(cell, `${key}-r-${ri}-${ci}`)}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
      continue;
    }

    // Blockquote
    if (line.trim().startsWith("> ")) {
      const quoteLines: string[] = [];
      while (i < lines.length && lines[i].trim().startsWith("> ")) {
        quoteLines.push(lines[i].trim().slice(2));
        i++;
      }
      const key = `q-${blockIdx++}`;
      blocks.push(
        <blockquote key={key} className="my-2 border-l-2 border-[var(--cr-border-accent)] pl-3 text-[var(--cr-muted)] space-y-1">
          {quoteLines.map((ql, qi) => (
            <p key={qi}>{renderInline(ql, `${key}-${qi}`)}</p>
          ))}
        </blockquote>
      );
      continue;
    }

    // Unordered list
    if (/^\s*[-*]\s+/.test(line)) {
      const items: string[] = [];
      while (i < lines.length && /^\s*[-*]\s+/.test(lines[i])) {
        items.push(lines[i].replace(/^\s*[-*]\s+/, ""));
        i++;
      }
      const key = `ul-${blockIdx++}`;
      blocks.push(
        <ul key={key} className="my-1.5 list-disc pl-5 space-y-1">
          {items.map((it, ii) => (
            <li key={ii}>{renderInline(it, `${key}-${ii}`)}</li>
          ))}
        </ul>
      );
      continue;
    }

    // Ordered list
    if (/^\s*\d+\.\s+/.test(line)) {
      const items: string[] = [];
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
        items.push(lines[i].replace(/^\s*\d+\.\s+/, ""));
        i++;
      }
      const key = `ol-${blockIdx++}`;
      blocks.push(
        <ol key={key} className="my-1.5 list-decimal pl-5 space-y-1">
          {items.map((it, ii) => (
            <li key={ii}>{renderInline(it, `${key}-${ii}`)}</li>
          ))}
        </ol>
      );
      continue;
    }

    // Paragraph
    const paraLines: string[] = [];
    while (
      i < lines.length &&
      lines[i].trim() !== "" &&
      !lines[i].trim().startsWith("```") &&
      !/^(#{1,3})\s+/.test(lines[i].trim()) &&
      !/^\s*[-*]\s+/.test(lines[i]) &&
      !/^\s*\d+\.\s+/.test(lines[i]) &&
      !lines[i].trim().startsWith("> ")
    ) {
      paraLines.push(lines[i]);
      i++;
    }
    const key = `p-${blockIdx++}`;
    const isLast = i >= lines.length;
    blocks.push(
      <p key={key} className="my-1.5 whitespace-pre-wrap">
        {renderInline(paraLines.join("\n"), key)}
        {streaming && isLast && <span className="cr-cursor" />}
      </p>
    );
  }

  if (blocks.length === 0 && streaming) {
    return (
      <div className="py-0.5">
        <span className="cr-cursor" />
      </div>
    );
  }

  return <div className="space-y-1">{blocks}</div>;
}
