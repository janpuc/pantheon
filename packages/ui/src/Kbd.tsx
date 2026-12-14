import React from "react";

export interface KbdProps {
  children: React.ReactNode;
  className?: string;
}

export function Kbd({ children, className = "" }: KbdProps) {
  return (
    <kbd
      className={`inline-flex items-center justify-center font-mono text-[10px] leading-none min-w-[22px] px-1.5 py-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-2)] text-[var(--ink-primary)] ${className}`}
    >
      {children}
    </kbd>
  );
}
