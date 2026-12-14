import React from "react";

export interface SwitchProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  label?: React.ReactNode;
  size?: "sm" | "md";
  ariaLabel?: string;
}

export function Switch({
  checked,
  onChange,
  disabled = false,
  label,
  size = "sm",
  ariaLabel,
}: SwitchProps) {
  const track = size === "md" ? "h-5 w-10" : "h-4 w-8";
  const thumb = size === "md" ? "h-3.5 w-4" : "h-2.5 w-3";
  const shift =
    size === "md"
      ? checked
        ? "translate-x-[20px]"
        : "translate-x-[2px]"
      : checked
      ? "translate-x-[16px]"
      : "translate-x-[2px]";

  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={ariaLabel}
      disabled={disabled}
      onClick={() => !disabled && onChange(!checked)}
      className="inline-flex items-center gap-2.5 text-xs text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] transition-colors duration-120 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] rounded-[2px] cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
    >
      <span
        className={`relative inline-flex ${track} shrink-0 items-center rounded-[2px] border transition-colors duration-120 ${
          checked
            ? "bg-[var(--oculus-dim)] border-[var(--oculus)]"
            : "bg-[var(--stone-0)] border-[var(--hairline-strong)]"
        }`}
      >
        <span
          className={`inline-block ${thumb} rounded-[1px] transition-transform duration-120 ${
            checked ? "bg-[var(--oculus)]" : "bg-[var(--ink-muted)]"
          } ${shift}`}
        />
      </span>
      {label && <span>{label}</span>}
    </button>
  );
}
