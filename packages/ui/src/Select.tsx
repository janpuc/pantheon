import React, { useEffect, useId, useMemo, useRef, useState } from "react";
import { Check, ChevronDown } from "lucide-react";

export interface SelectOption {
  value: string;
  label: string;
  sublabel?: string;
  group?: string;
  tier?: string;
  title?: string;
}

export interface SelectProps {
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
    const short = value.split("/").pop() || value;
    return [{ value, label: short, title: value }, ...options];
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
    const onPointerDown = (e: PointerEvent) => {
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
    window.addEventListener("pointerdown", onPointerDown);
    window.addEventListener("keydown", onKeyDown, true);
    return () => {
      window.removeEventListener("pointerdown", onPointerDown);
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

  const sizeClasses = size === "sm" ? "h-8 px-2.5 text-xs gap-1.5" : "h-9 px-3 text-xs gap-2";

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
        className={`w-full inline-flex items-center justify-between rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] text-[var(--ink-primary)] hover:border-[var(--oculus)]/60 focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] transition-colors duration-120 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed ${sizeClasses}`}
      >
        <span className="flex items-center gap-1.5 min-w-0 truncate">
          {prefix && <span className="text-[var(--ink-secondary)] font-sans shrink-0">{prefix}</span>}
          <span className="font-mono truncate">{selected ? selected.label : placeholder}</span>
        </span>
        <ChevronDown
          className={`w-3.5 h-3.5 text-[var(--ink-secondary)] shrink-0 transition-transform duration-120 ${
            open ? "rotate-180 text-[var(--oculus)]" : ""
          }`}
        />
      </button>

      {open && (
        <div
          id={listId}
          ref={listRef}
          role="listbox"
          className={`basalt-popover basalt-rim absolute z-50 mt-1 min-w-full w-max max-w-[min(22rem,calc(100vw-2rem))] max-h-72 overflow-y-auto rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-2)] shadow-2xl p-1 space-y-1 ${
            align === "right" ? "right-0" : "left-0"
          } ${popoverClassName}`}
        >
          {grouped.map((g, gi) => (
            <div key={g.label || gi} className={gi > 0 ? "pt-1 border-t border-[var(--hairline)]" : ""}>
              {g.label && (
                <div className="px-2.5 py-1 text-[10px] font-medium text-[var(--ink-muted)] select-none">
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
                    className={`w-full flex items-center justify-between gap-2.5 rounded-[2px] px-2.5 py-1.5 text-left transition-colors duration-100 cursor-pointer ${
                      isActive
                        ? "bg-[var(--stone-3)] text-[var(--ink-primary)]"
                        : "text-[var(--ink-primary)]/90 hover:bg-[var(--stone-3)]"
                    }`}
                  >
                    <span className="min-w-0 flex items-center gap-2">
                      <span className="w-3.5 h-3.5 inline-flex items-center justify-center shrink-0">
                        {isSelected && <Check className="w-3.5 h-3.5 text-[var(--oculus)]" />}
                      </span>
                      <span className="min-w-0">
                        <span className="block font-mono text-xs truncate">{opt.label}</span>
                        {opt.sublabel && (
                          <span className="block font-mono text-[10px] text-[var(--ink-muted)] truncate">
                            {opt.sublabel}
                          </span>
                        )}
                      </span>
                    </span>
                    {opt.tier && (
                      <span className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] bg-[var(--stone-0)] border border-[var(--hairline)] text-[var(--ink-secondary)] shrink-0">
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
