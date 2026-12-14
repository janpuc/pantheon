import React, { useState } from "react";
import { Check, Copy } from "lucide-react";

export interface CodeBlockProps {
  label?: string;
  code: string;
  children?: React.ReactNode;
  className?: string;
}

export function CodeBlock({ label, code, children, className = "" }: CodeBlockProps) {
  const [copied, setCopied] = useState(false);

  const handleCopy = async () => {
    try {
      await navigator.clipboard?.writeText(code);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1600);
    } catch {
      // Ignore clipboard failures
    }
  };

  return (
    <div
      className={`my-3 rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] text-[var(--ink-primary)] overflow-hidden ${className}`}
    >
      <div className="flex items-center justify-between px-3.5 py-1.5 border-b border-[var(--hairline)] bg-[var(--stone-1)] text-[11px] font-mono text-[var(--ink-secondary)]">
        <span>{label || "code"}</span>
        <button
          type="button"
          onClick={() => void handleCopy()}
          aria-label="Copy code"
          className="inline-flex items-center gap-1 rounded-[2px] px-1.5 py-0.5 text-[11px] hover:text-[var(--oculus)] hover:bg-[var(--stone-2)] focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] transition-colors duration-120 cursor-pointer"
        >
          {copied ? <Check className="w-3 h-3 text-[var(--oculus)]" /> : <Copy className="w-3 h-3" />}
          <span>{copied ? "Copied" : "Copy"}</span>
        </button>
      </div>
      <pre className="p-3.5 overflow-x-auto text-xs font-mono leading-relaxed">
        {children ?? <code>{code}</code>}
      </pre>
    </div>
  );
}
