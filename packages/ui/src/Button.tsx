import React from "react";

export type ButtonVariant = "primary" | "secondary" | "ghost" | "danger";
export type ButtonSize = "sm" | "md";

export interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  loading?: boolean;
}

export function Button({
  variant = "secondary",
  size = "md",
  loading = false,
  className = "",
  type = "button",
  disabled,
  children,
  ...rest
}: ButtonProps) {
  const base =
    "relative inline-flex items-center justify-center gap-1.5 rounded-[2px] font-medium transition-[background-color,border-color,color,opacity,transform] duration-120 active:translate-y-[0.5px] focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed disabled:active:translate-y-0";

  const sizes: Record<ButtonSize, string> = {
    sm: "h-8 px-2.5 text-xs",
    md: "h-9 px-3.5 text-xs",
  };

  const variants: Record<ButtonVariant, string> = {
    primary:
      "bg-[var(--oculus)] text-[var(--oculus-ink)] font-semibold hover:opacity-92",
    secondary:
      "border border-[var(--hairline-strong)] bg-[var(--stone-2)] text-[var(--ink-primary)] hover:bg-[var(--stone-3)] hover:border-[var(--hairline-strong)]",
    ghost:
      "text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)]",
    danger:
      "border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 text-[var(--crimson)] hover:bg-[var(--crimson)]/18",
  };

  return (
    <button
      type={type}
      disabled={disabled || loading}
      className={`${base} ${sizes[size]} ${variants[variant]} ${loading ? "oculus-loading-bar" : ""} ${className}`}
      {...rest}
    >
      {children}
    </button>
  );
}
