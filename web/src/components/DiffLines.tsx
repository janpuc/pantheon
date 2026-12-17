import { useMemo } from "react";

// DiffLines renders a unified diff with one coloured row per line.
export function DiffLines({ content }: { content: string }) {
  const lines = useMemo(() => content.split("\n"), [content]);

  return (
    <div className="border border-[var(--hairline)] bg-[var(--stone-0)] overflow-x-auto">
      <div className="min-w-max py-2 font-mono text-xs leading-5">
        {lines.map((line, i) => {
          const isAdd = line.startsWith("+") && !line.startsWith("+++");
          const isDel = line.startsWith("-") && !line.startsWith("---");
          const isHunk =
            line.startsWith("@@") ||
            line.startsWith("diff ") ||
            line.startsWith("+++") ||
            line.startsWith("---") ||
            line.startsWith("===");

          const rowTone = isAdd
            ? "bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
            : isDel
              ? "bg-[var(--crimson)]/10 text-[var(--crimson)]"
              : isHunk
                ? "bg-[var(--oculus-dim)] text-[var(--oculus)] font-medium"
                : "text-[var(--ink-primary)]/85";

          return (
            <div key={i} className={`flex px-3 ${rowTone}`}>
              <span className="w-10 pr-3 shrink-0 select-none text-right text-[10px] text-[var(--ink-muted)] tabular-nums">
                {i + 1}
              </span>
              <span className="whitespace-pre">{line || " "}</span>
            </div>
          );
        })}
      </div>
    </div>
  );
}
