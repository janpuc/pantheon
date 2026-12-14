import React, { useEffect, useId, useMemo, useRef, useState } from "react";
import { Check, ChevronDown, X } from "lucide-react";
import { Tank } from "./api";

export function shortModelName(model?: string): string {
  if (!model) return "";
  const parts = model.split("/");
  return parts[parts.length - 1] || model;
}

export function formatTTFT(ms?: number): string {
  if (!ms || ms <= 0) return "-";
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)}s`;
  return `${Math.round(ms)}ms`;
}

export interface SelectOption {
  value: string;
  label: string;
  sublabel?: string;
  group?: string;
  tier?: string;
  title?: string;
}

export function buildGroupedModelOptions(models: string[], tanks?: Tank[]): SelectOption[] {
  const tankByModel = new Map<string, Tank>();
  for (const t of tanks || []) {
    if (!tankByModel.has(t.logical_model)) {
      tankByModel.set(t.logical_model, t);
    }
  }

  const groupOrder: Record<string, number> = {
    "Included Subscriptions": 0,
    "Gateway API": 1,
    Local: 2,
  };

  const items: SelectOption[] = models.map((m) => {
    const tank = tankByModel.get(m);
    const tier = tank?.cost_tier || (m.startsWith("sub/") ? "included" : m.startsWith("local/") ? "local" : "gateway");
    let group = "Gateway API";
    if (m.startsWith("sub/") || tier === "included") {
      group = "Included Subscriptions";
    } else if (m.startsWith("local/") || tier === "local") {
      group = "Local";
    }
    const parts = m.split("/");
    const provider = parts.length > 1 ? parts.slice(0, -1).join("/") : "";
    return {
      value: m,
      label: shortModelName(m),
      sublabel: provider || undefined,
      group,
      tier: tier === "included" ? "included" : tier === "flat" ? "flat" : tier === "local" ? "local" : undefined,
      title: m,
    };
  });

  items.sort((a, b) => {
    const ga = groupOrder[a.group || "Gateway API"] ?? 9;
    const gb = groupOrder[b.group || "Gateway API"] ?? 9;
    if (ga !== gb) return ga - gb;
    return a.value.localeCompare(b.value);
  });
  return items;
}

interface SelectProps {
  value: string;
  onChange: (value: string) => void;
  options: SelectOption[];
  placeholder?: string;
  prefix?: string;
  disabled?: boolean;
  className?: string;
  popoverClassName?: string;
  align?: "left" | "right";
  size?: "sm" | "md";
  ariaLabel?: string;
  title?: string;
}

export function Select({
  value,
  onChange,
  options,
  placeholder = "Select",
  prefix,
  disabled = false,
  className = "",
  popoverClassName = "",
  align = "left",
  size = "md",
  ariaLabel,
  title,
}: SelectProps) {
  const [open, setOpen] = useState(false);
  const [activeIndex, setActiveIndex] = useState(-1);
  const rootRef = useRef<HTMLDivElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);
  const listId = useId();

  const normalizedOptions = useMemo(() => {
    if (!value) return options;
    if (options.some((o) => o.value === value)) return options;
    return [{ value, label: shortModelName(value) || value, title: value }, ...options];
  }, [options, value]);

  const selected = useMemo(
    () => normalizedOptions.find((o) => o.value === value),
    [normalizedOptions, value]
  );

  const grouped = useMemo(() => {
    const groups: Array<{ label: string; items: Array<{ opt: SelectOption; idx: number }> }> = [];
    const seen = new Map<string, number>();
    normalizedOptions.forEach((opt, idx) => {
      const g = opt.group || "";
      const pos = seen.get(g);
      if (pos === undefined) {
        seen.set(g, groups.length);
        groups.push({ label: g, items: [{ opt, idx }] });
      } else {
        groups[pos].items.push({ opt, idx });
      }
    });
    return groups;
  }, [normalizedOptions]);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        setOpen(false);
      }
    };
    window.addEventListener("mousedown", onPointerDown);
    window.addEventListener("keydown", onKeyDown, true);
    return () => {
      window.removeEventListener("mousedown", onPointerDown);
      window.removeEventListener("keydown", onKeyDown, true);
    };
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const idx = normalizedOptions.findIndex((o) => o.value === value);
    setActiveIndex(idx >= 0 ? idx : 0);
  }, [open, normalizedOptions, value]);

  useEffect(() => {
    if (!open || activeIndex < 0 || !listRef.current) return;
    const el = listRef.current.querySelector<HTMLElement>(`[data-opt-idx="${activeIndex}"]`);
    el?.scrollIntoView({ block: "nearest" });
  }, [open, activeIndex]);

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (disabled) return;
    if (!open) {
      if (e.key === "Enter" || e.key === " " || e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        setOpen(true);
      }
      return;
    }
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setActiveIndex((i) => (i + 1) % Math.max(1, normalizedOptions.length));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setActiveIndex((i) => (i <= 0 ? normalizedOptions.length - 1 : i - 1));
    } else if (e.key === "Home") {
      e.preventDefault();
      setActiveIndex(0);
    } else if (e.key === "End") {
      e.preventDefault();
      setActiveIndex(Math.max(0, normalizedOptions.length - 1));
    } else if (e.key === "Enter") {
      e.preventDefault();
      const target = normalizedOptions[activeIndex];
      if (target) {
        onChange(target.value);
        setOpen(false);
      }
    } else if (e.key === "Escape" || e.key === "Tab") {
      setOpen(false);
    }
  };

  const sizeClasses =
    size === "sm"
      ? "h-8 px-2.5 text-xs gap-1.5"
      : "h-9 px-3 text-xs gap-2";

  return (
    <div ref={rootRef} className={`relative ${className}`}>
      <button
        type="button"
        role="combobox"
        aria-expanded={open}
        aria-controls={listId}
        aria-label={ariaLabel}
        title={title || selected?.title || selected?.label}
        disabled={disabled}
        onClick={() => !disabled && setOpen((o) => !o)}
        onKeyDown={handleKeyDown}
        className={`w-full inline-flex items-center justify-between rounded-md border border-[var(--cr-border)] bg-[var(--cr-bg)] text-[var(--cr-text)] hover:border-[var(--cr-border-accent)] focus:outline-none focus:border-[var(--cr-accent)] transition cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed ${sizeClasses}`}
      >
        <span className="flex items-center gap-1.5 min-w-0 truncate">
          {prefix && <span className="text-[var(--cr-muted)] font-sans shrink-0">{prefix}</span>}
          <span className="font-mono truncate">{selected ? selected.label : placeholder}</span>
        </span>
        <ChevronDown
          className={`w-3.5 h-3.5 text-[var(--cr-muted)] shrink-0 transition-transform duration-150 ${
            open ? "rotate-180 text-[var(--cr-accent)]" : ""
          }`}
        />
      </button>

      {open && (
        <div
          id={listId}
          ref={listRef}
          role="listbox"
          className={`cr-popover absolute z-50 mt-1.5 min-w-full w-max max-w-[min(22rem,calc(100vw-2rem))] max-h-72 overflow-y-auto rounded-lg border border-[var(--cr-border)] bg-[var(--cr-popover,var(--cr-surface))] shadow-2xl p-1.5 space-y-1 ${
            align === "right" ? "right-0" : "left-0"
          } ${popoverClassName}`}
        >
          {grouped.map((g, gi) => (
            <div key={g.label || gi} className={gi > 0 ? "pt-1 border-t border-[var(--cr-border)]" : ""}>
              {g.label && (
                <div className="px-2.5 py-1 text-[10px] font-medium text-[var(--cr-muted)] select-none">
                  {g.label}
                </div>
              )}
              {g.items.map(({ opt, idx }) => {
                const isSelected = opt.value === value;
                const isActive = idx === activeIndex;
                return (
                  <button
                    key={opt.value}
                    type="button"
                    role="option"
                    aria-selected={isSelected}
                    data-opt-idx={idx}
                    title={opt.title || opt.value}
                    onMouseEnter={() => setActiveIndex(idx)}
                    onClick={() => {
                      onChange(opt.value);
                      setOpen(false);
                    }}
                    className={`w-full flex items-center justify-between gap-2.5 rounded-md px-2.5 py-1.5 text-left transition cursor-pointer ${
                      isActive
                        ? "bg-[var(--cr-elevated)] text-[var(--cr-text)]"
                        : "text-[var(--cr-text)]/90 hover:bg-[var(--cr-elevated)]"
                    }`}
                  >
                    <span className="min-w-0 flex items-center gap-2">
                      <span className="w-3.5 h-3.5 inline-flex items-center justify-center shrink-0">
                        {isSelected && <Check className="w-3.5 h-3.5 text-[var(--cr-accent)]" />}
                      </span>
                      <span className="min-w-0">
                        <span className="block font-mono text-xs truncate">{opt.label}</span>
                        {opt.sublabel && (
                          <span className="block font-mono text-[10px] text-[var(--cr-muted)] truncate">
                            {opt.sublabel}
                          </span>
                        )}
                      </span>
                    </span>
                    {opt.tier && (
                      <span className="font-mono text-[10px] px-1.5 py-0.5 rounded bg-[var(--cr-bg)] border border-[var(--cr-border)] text-[var(--cr-muted)] shrink-0">
                        {opt.tier}
                      </span>
                    )}
                  </button>
                );
              })}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

interface SwitchProps {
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
  const track = size === "md" ? "h-5 w-9" : "h-4 w-7";
  const thumb = size === "md" ? "h-4 w-4" : "h-3 w-3";
  const shift = size === "md" ? (checked ? "translate-x-4" : "translate-x-0.5") : checked ? "translate-x-3.5" : "translate-x-0.5";

  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={ariaLabel}
      disabled={disabled}
      onClick={() => !disabled && onChange(!checked)}
      className="inline-flex items-center gap-2 text-xs text-[var(--cr-muted)] hover:text-[var(--cr-text)] transition cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
    >
      <span
        className={`relative inline-flex ${track} shrink-0 items-center rounded-full border transition-colors ${
          checked
            ? "bg-[var(--cr-accent)] border-transparent"
            : "bg-[var(--cr-elevated)] border-[var(--cr-border)]"
        }`}
      >
        <span
          className={`inline-block ${thumb} rounded-full transition-transform ${
            checked ? "bg-white dark:bg-[#061318]" : "bg-[var(--cr-muted)]"
          } ${shift}`}
        />
      </span>
      {label && <span>{label}</span>}
    </button>
  );
}

type ButtonVariant = "primary" | "secondary" | "ghost" | "danger";
type ButtonSize = "sm" | "md";

interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
}

export function Button({
  variant = "secondary",
  size = "md",
  className = "",
  type = "button",
  ...rest
}: ButtonProps) {
  const base =
    "cr-press inline-flex items-center justify-center gap-1.5 rounded-md font-medium transition cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed";
  const sizes: Record<ButtonSize, string> = {
    sm: "h-8 px-2.5 text-xs",
    md: "h-9 px-3.5 text-xs",
  };
  const variants: Record<ButtonVariant, string> = {
    primary: "bg-[#0891b2] dark:bg-[#22d3ee] text-white dark:text-[#061318] font-semibold hover:opacity-90",
    secondary:
      "border border-[var(--cr-border)] bg-[var(--cr-bg)] text-[var(--cr-text)] hover:bg-[var(--cr-elevated)]",
    ghost: "text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)]",
    danger:
      "border border-red-500/35 bg-red-500/8 text-[#dc2626] dark:text-[#ef4444] hover:bg-red-500/15",
  };
  return <button type={type} className={`${base} ${sizes[size]} ${variants[variant]} ${className}`} {...rest} />;
}

export interface SegmentedTabOption<T extends string> {
  value: T;
  label: string;
  icon?: React.ReactNode;
}

interface SegmentedTabsProps<T extends string> {
  value: T;
  onChange: (value: T) => void;
  options: Array<SegmentedTabOption<T>>;
}

export function SegmentedTabs<T extends string>({ value, onChange, options }: SegmentedTabsProps<T>) {
  return (
    <div
      role="tablist"
      className="inline-flex items-center gap-1 rounded-lg bg-[var(--cr-bg)] border border-[var(--cr-border)] p-1"
    >
      {options.map((opt) => {
        const active = opt.value === value;
        return (
          <button
            key={opt.value}
            type="button"
            role="tab"
            aria-selected={active}
            onClick={() => onChange(opt.value)}
            className={`inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-xs font-medium transition cursor-pointer ${
              active
                ? "bg-[var(--cr-pill-active,var(--cr-surface))] text-[var(--cr-text)] shadow-sm ring-1 ring-black/5 dark:ring-white/8"
                : "text-[var(--cr-muted)] hover:text-[var(--cr-text)]"
            }`}
          >
            {opt.icon}
            <span>{opt.label}</span>
          </button>
        );
      })}
    </div>
  );
}

interface SlideDrawerProps {
  open: boolean;
  onClose: () => void;
  title?: React.ReactNode;
  subtitle?: React.ReactNode;
  headerLeft?: React.ReactNode;
  headerActions?: React.ReactNode;
  footer?: React.ReactNode;
  children: React.ReactNode;
  zIndexClass?: string;
}

export function SlideDrawer({
  open,
  onClose,
  title,
  subtitle,
  headerLeft,
  headerActions,
  footer,
  children,
  zIndexClass = "z-50",
}: SlideDrawerProps) {
  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, onClose]);

  if (!open) return null;

  return (
    <div
      onClick={onClose}
      className={`cr-backdrop fixed inset-0 ${zIndexClass} bg-black/55 flex items-end md:items-stretch md:justify-end`}
    >
      <div
        onClick={(e) => e.stopPropagation()}
        className="cr-drawer cr-safe-bottom w-full max-h-[90dvh] md:max-h-none md:max-w-2xl md:h-full bg-[var(--cr-surface)] border-t md:border-t-0 md:border-l border-[var(--cr-border)] rounded-t-2xl md:rounded-none shadow-2xl flex flex-col overflow-hidden"
      >
        <div className="md:hidden flex justify-center pt-2.5 pb-1 shrink-0">
          <div className="w-10 h-1 rounded-full bg-[var(--cr-border)]" />
        </div>
        <div className="h-14 shrink-0 px-6 border-b border-[var(--cr-border)] flex items-center justify-between gap-3">
          <div className="min-w-0 flex items-center gap-2.5">
            {headerLeft ? (
              headerLeft
            ) : (
              <div className="min-w-0">
                <div className="text-sm font-semibold tracking-tight flex items-center gap-2 truncate">
                  {title}
                </div>
                {subtitle && (
                  <div className="text-[11px] font-mono text-[var(--cr-muted)] truncate mt-0.5">
                    {subtitle}
                  </div>
                )}
              </div>
            )}
          </div>
          <div className="flex items-center gap-2 shrink-0">
            {headerActions}
            <button
              type="button"
              onClick={onClose}
              aria-label="Close drawer"
              className="p-1.5 rounded-md text-[var(--cr-muted)] hover:text-[var(--cr-text)] hover:bg-[var(--cr-elevated)] transition cursor-pointer"
            >
              <X className="w-4 h-4" />
            </button>
          </div>
        </div>
        <div className="flex-1 overflow-y-auto px-6 py-5 space-y-5">{children}</div>
        {footer && (
          <div className="shrink-0 px-6 py-3.5 border-t border-[var(--cr-border)] bg-[var(--cr-surface)]">
            {footer}
          </div>
        )}
      </div>
    </div>
  );
}
