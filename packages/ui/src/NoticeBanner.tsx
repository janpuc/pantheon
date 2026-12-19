export interface NoticeBannerProps {
  message: string;
  detail?: string;
  tone?: "info" | "error";
  onRetry?: () => void;
  className?: string;
}

export function NoticeBanner({ message, detail, tone = "info", onRetry, className = "" }: NoticeBannerProps) {
  if (!message) return null;
  const isError = tone === "error";
  return (
    <div
      className={`border-l-2 bg-[var(--stone-0)] px-3 py-2 text-xs tabular-nums space-y-1.5 ${
        isError ? "border-[var(--crimson)] text-[var(--crimson)]" : "border-[var(--oculus)] text-[var(--oculus)]"
      } ${className}`}
    >
      <div className="flex items-center justify-between gap-2">
        <span>{message}</span>
        {isError && onRetry && (
          <button
            type="button"
            onClick={onRetry}
            className="shrink-0 underline underline-offset-2 text-xs hover:opacity-80 cursor-pointer"
          >
            Retry
          </button>
        )}
      </div>
      {isError && detail && (
        <details className="text-xs text-[var(--ink-secondary)]">
          <summary className="cursor-pointer select-none hover:text-[var(--ink-primary)]">Technical details</summary>
          <pre className="font-mono mt-1.5 max-h-36 overflow-auto bg-[var(--stone-1)] border border-[var(--hairline)] p-2 whitespace-pre-wrap break-all">
            {detail}
          </pre>
        </details>
      )}
    </div>
  );
}
