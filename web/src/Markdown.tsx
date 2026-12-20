import { memo, type ReactNode } from "react";
import { CodeBlock } from "./ui";

interface MarkdownProps {
  content: string;
  streaming?: boolean;
}

const SAFE_HREF_PREFIXES = ["https://", "http://", "artifact://", "/preview/", "/api/v1/artifacts/"];
const isSafeHref = (href: string) => SAFE_HREF_PREFIXES.some((p) => href.trim().toLowerCase().startsWith(p));
const resolveHref = (href: string) => {
  const s = href.trim();
  return s.startsWith("artifact://") ? `/api/v1/artifacts/${encodeURIComponent(s.slice(11))}/download` : s;
};

function renderInline(text: string, keyPrefix: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  const tokenRe = /(`[^`\n]+`|\*\*[^*\n]+\*\*|\*[^*\n]+\*|\[[^\]\n]+\]\(([^)\s]+)\))/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null;
  let idx = 0;

  while ((match = tokenRe.exec(text)) !== null) {
    if (match.index > lastIndex) nodes.push(text.slice(lastIndex, match.index));
    const raw = match[0];
    const key = `${keyPrefix}-${idx++}`;
    if (raw.startsWith("`") && raw.endsWith("`")) {
      nodes.push(
        <code key={key} className="break-all rounded bg-[var(--oculus-dim)] px-1.5 py-0.5 font-mono text-[12px] text-[var(--oculus)] [overflow-wrap:anywhere]">
          {raw.slice(1, -1)}
        </code>
      );
    } else if (raw.startsWith("**") && raw.endsWith("**")) {
      nodes.push(<strong key={key} className="font-semibold text-[var(--ink-primary)]">{renderInline(raw.slice(2, -2), key)}</strong>);
    } else if (raw.startsWith("*") && raw.endsWith("*")) {
      nodes.push(<em key={key} className="italic">{renderInline(raw.slice(1, -1), key)}</em>);
    } else if (raw.startsWith("[")) {
      const m = /^\[([^\]]+)\]\(([^)]+)\)$/.exec(raw);
      if (m && isSafeHref(m[2])) {
        nodes.push(
          <a key={key} href={resolveHref(m[2])} target="_blank" rel="noopener noreferrer" className="text-[var(--oculus)] underline decoration-[var(--oculus)]/40 hover:decoration-current">
            {m[1]}
          </a>
        );
      } else {
        nodes.push(raw);
      }
    }
    lastIndex = tokenRe.lastIndex;
  }
  if (lastIndex < text.length) nodes.push(text.slice(lastIndex));
  return nodes;
}

const parseTableRow = (line: string) => line.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
const isTableSep = (line: string) => {
  const t = line.trim();
  return t.includes("|") && /^\|?[\s:-]+(\|[\s:-]+)+\|?$/.test(t);
};

const HEADING_CLS = [
  "",
  "text-base font-semibold tracking-tight mt-3 mb-1.5 text-[var(--ink-primary)]",
  "text-sm font-semibold tracking-tight mt-3 mb-1 text-[var(--ink-primary)]",
  "text-xs font-semibold mt-2.5 mb-1 text-[var(--ink-primary)]",
];

export const Markdown = memo(function Markdown({ content, streaming }: MarkdownProps) {
  const lines = (content || "").replace(/\r\n/g, "\n").split("\n");
  const blocks: ReactNode[] = [];
  let i = 0;
  let blockIdx = 0;

  while (i < lines.length) {
    const line = lines[i];
    const trimmed = line.trim();

    if (trimmed.startsWith("```")) {
      const lang = trimmed.slice(3).trim();
      const codeLines: string[] = [];
      i++;
      while (i < lines.length && !lines[i].trim().startsWith("```")) codeLines.push(lines[i++]);
      if (i < lines.length) i++;
      blocks.push(<div key={`b-${blockIdx++}`} className="min-w-0 max-w-full"><CodeBlock label={lang} code={codeLines.join("\n")} className="min-w-0 max-w-full" /></div>);
      continue;
    }

    if (trimmed === "") { i++; continue; }

    const hMatch = /^(#{1,3})\s+(.+)$/.exec(trimmed);
    if (hMatch) {
      const key = `b-${blockIdx++}`;
      blocks.push(<div key={key} className={HEADING_CLS[hMatch[1].length]}>{renderInline(hMatch[2], key)}</div>);
      i++;
      continue;
    }

    if (line.includes("|") && i + 1 < lines.length && isTableSep(lines[i + 1])) {
      const headers = parseTableRow(line);
      const rows: string[][] = [];
      i += 2;
      while (i < lines.length && lines[i].includes("|") && lines[i].trim() !== "") rows.push(parseTableRow(lines[i++]));
      const key = `t-${blockIdx++}`;
      blocks.push(
        <div key={key} className="my-2.5 min-w-0 max-w-full overflow-x-auto overscroll-x-contain rounded-lg border border-[var(--hairline)]">
          <table className="min-w-full text-left text-xs">
            <thead className="bg-[var(--stone-0)] border-b border-[var(--hairline)] text-[var(--ink-secondary)]">
              <tr>{headers.map((h, hi) => <th key={hi} className="px-2.5 py-1.5 font-medium">{renderInline(h, `${key}-h-${hi}`)}</th>)}</tr>
            </thead>
            <tbody className="divide-y divide-[var(--hairline)]">
              {rows.map((r, ri) => (
                <tr key={ri}>{r.map((cell, ci) => <td key={ci} className="px-2.5 py-1.5">{renderInline(cell, `${key}-r-${ri}-${ci}`)}</td>)}</tr>
              ))}
            </tbody>
          </table>
        </div>
      );
      continue;
    }

    if (trimmed.startsWith("> ")) {
      const quoteLines: string[] = [];
      while (i < lines.length && lines[i].trim().startsWith("> ")) quoteLines.push(lines[i++].trim().slice(2));
      const key = `q-${blockIdx++}`;
      blocks.push(
        <blockquote key={key} className="my-2 border-l-2 border-[var(--oculus)]/40 pl-3 text-[var(--ink-secondary)] space-y-1">
          {quoteLines.map((ql, qi) => <p key={qi}>{renderInline(ql, `${key}-${qi}`)}</p>)}
        </blockquote>
      );
      continue;
    }

    const isUl = /^\s*[-*]\s+/.test(line);
    const isOl = !isUl && /^\s*\d+\.\s+/.test(line);
    if (isUl || isOl) {
      const re = isUl ? /^\s*[-*]\s+/ : /^\s*\d+\.\s+/;
      const items: string[] = [];
      while (i < lines.length && re.test(lines[i])) items.push(lines[i++].replace(re, ""));
      const key = `l-${blockIdx++}`;
      const Tag = isUl ? "ul" : "ol";
      blocks.push(
        <Tag key={key} className={`my-1.5 ${isUl ? "list-disc" : "list-decimal"} pl-5 space-y-1`}>
          {items.map((it, ii) => <li key={ii}>{renderInline(it, `${key}-${ii}`)}</li>)}
        </Tag>
      );
      continue;
    }

    const paraLines: string[] = [];
    while (
      i < lines.length &&
      lines[i].trim() !== "" &&
      !lines[i].trim().startsWith("```") &&
      !/^(#{1,3})\s+/.test(lines[i].trim()) &&
      !/^\s*([-*]|\d+\.)\s+/.test(lines[i]) &&
      !lines[i].trim().startsWith("> ")
    ) {
      paraLines.push(lines[i++]);
    }
    const key = `p-${blockIdx++}`;
    blocks.push(
      <p key={key} className="my-1.5 whitespace-pre-wrap">
        {renderInline(paraLines.join("\n"), key)}
        {streaming && i >= lines.length && <span className="cr-cursor" />}
      </p>
    );
  }

  if (blocks.length === 0 && streaming) return <div className="min-w-0 max-w-full py-0.5"><span className="cr-cursor" /></div>;
  return <div className="min-w-0 max-w-full space-y-1 break-words [overflow-wrap:anywhere]">{blocks}</div>;
});
