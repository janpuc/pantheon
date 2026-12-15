import { Fragment, useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { ChevronRight, Search, Sparkles } from "lucide-react";
import { apiFetch } from "../api";
import { Button, Dialog, Kbd, Switch } from "../ui";
import { runWithToast } from "../utils";

export function SparkDialog({
  open,
  onClose,
  onCreated,
  showToast,
}: {
  open: boolean;
  onClose: () => void;
  onCreated: () => Promise<void>;
  showToast: (msg: string) => void;
}) {
  const [title, setTitle] = useState("");
  const [idea, setIdea] = useState("");
  const [autoBuild, setAutoBuild] = useState(false);
  const [busy, setBusy] = useState(false);

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (!idea.trim() || busy) return;
    setBusy(true);
    await runWithToast(
      async () => {
        await apiFetch("/api/v1/sparks", { method: "POST", json: { title: title.trim(), idea: idea.trim(), auto_build: autoBuild } });
        setTitle("");
        setIdea("");
        setAutoBuild(false);
        onClose();
        await onCreated();
      },
      "Spark failed",
      showToast
    );
    setBusy(false);
  };

  return (
    <Dialog open={open} onClose={onClose} zIndexClass="z-[60]" closeOnEscape={false} title={<><Sparkles className="w-4 h-4 text-[var(--oculus)]" /><span>Capture Spark</span></>}>
      <form onSubmit={handleSubmit} className="p-6 space-y-3">
        <input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="Short project name (optional)" className="w-full rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-3 py-2 text-base sm:text-sm focus:outline-none focus:border-[var(--oculus)]" />
        <textarea rows={4} required value={idea} onChange={(e) => setIdea(e.target.value)} placeholder="Describe the idea, constraints, and what done looks like" className="w-full rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-3 py-2 text-base sm:text-sm focus:outline-none focus:border-[var(--oculus)]" />
        <div className="pt-0.5"><Switch checked={autoBuild} onChange={setAutoBuild} label="Start build immediately" /></div>
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="secondary" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={busy}>{busy ? "Capturing" : "Create Spark"}</Button>
        </div>
      </form>
    </Dialog>
  );
}

export function CommandPalette({
  open,
  onClose,
  actions,
}: {
  open: boolean;
  onClose: () => void;
  actions: Array<{ label: string; group: string; run: () => void }>;
}) {
  const [query, setQuery] = useState("");
  const inputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (open) window.setTimeout(() => inputRef.current?.focus(), 20);
  }, [open]);

  const q = query.trim().toLowerCase();
  const filtered = q ? actions.filter((a) => a.label.toLowerCase().includes(q) || a.group.toLowerCase().includes(q)) : actions;

  return (
    <Dialog open={open} onClose={onClose} zIndexClass="z-[70]" closeOnEscape={false} alignTop>
      <div className="flex items-center gap-2.5 px-4 py-3 border-b border-[var(--hairline)]">
        <Search className="w-4 h-4 text-[var(--ink-secondary)]" />
        <input ref={inputRef} value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Jump to view, switch model, or run action" className="flex-1 bg-transparent text-sm focus:outline-none" />
        <Kbd>ESC</Kbd>
      </div>
      <div className="max-h-72 overflow-y-auto p-1.5 space-y-0.5">
        {filtered.map((act, i) => (
          <button
            key={i}
            type="button"
            onClick={() => { act.run(); onClose(); setQuery(""); }}
            className="w-full flex items-center justify-between px-3 py-2 rounded-[2px] text-xs hover:bg-[var(--stone-2)] text-left cursor-pointer"
          >
            <span className="font-medium">{act.label}</span>
            <span className="text-[10px] font-mono text-[var(--ink-muted)]">{act.group}</span>
          </button>
        ))}
      </div>
    </Dialog>
  );
}

const SHORTCUT_SECTIONS: Array<{ category: string; items: Array<[string, string[][]]> }> = [
  { category: "Navigation", items: [["Switch to Stream", [["1"], ["G", "S"]]], ["Switch to Forge", [["2"], ["G", "F"]]], ["Manage Spaces", [["3"], ["G", "P"]]], ["Open Inbox", [["4"], ["G", "I"]]]] },
  { category: "Global", items: [["Command and model picker", [["Cmd", "K"], ["Ctrl", "K"]]], ["Toggle keyboard shortcuts", [["Cmd", "/"], ["Ctrl", "/"]]], ["Shortcuts on Forge and Spaces", [["?"]]], ["Capture new Spark", [["N"]]], ["Close active panel", [["Esc"]]]] },
  { category: "Stream & Inbox", items: [["Focus Stream composer", [["/"]]], ["Accept next suggested word", [["Tab"]]], ["Accept full inline suggestion", [["→"], ["Shift", "Tab"]]], ["Dismiss inline suggestion", [["Esc"]]], ["Undo last turn into composer", [["Alt", "Z"]]], ["Undo and retry last turn", [["Alt", "R"]]], ["Open Side-Peek quick question", [["F"]]], ["Move selection in Inbox", [["J"], ["K"]]]] },
];

export function ShortcutsDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  return (
    <Dialog open={open} onClose={onClose} zIndexClass="z-[60]" closeOnEscape={false} title="Keyboard Shortcuts">
      <div className="px-6 py-5 overflow-y-auto space-y-4 text-xs">
        {SHORTCUT_SECTIONS.map((sec) => (
          <div key={sec.category} className="space-y-1.5">
            <div className="text-[11px] font-medium text-[var(--ink-secondary)]">{sec.category}</div>
            <div className="divide-y divide-[var(--hairline)] border border-[var(--hairline)] bg-[var(--stone-0)]">
              {sec.items.map(([desc, chords]) => (
                <div key={desc} className="flex items-center justify-between px-3.5 py-2 gap-3">
                  <span className="text-[var(--ink-primary)]">{desc}</span>
                  <span className="inline-flex items-center gap-1.5 shrink-0">
                    {chords.map((chord, ci) => (
                      <Fragment key={ci}>
                        {ci > 0 && <span className="text-[10px] text-[var(--ink-muted)]">or</span>}
                        <span className="inline-flex items-center gap-0.5">{chord.map((k, ki) => <Kbd key={ki}>{k}</Kbd>)}</span>
                      </Fragment>
                    ))}
                  </span>
                </div>
              ))}
            </div>
          </div>
        ))}
      </div>
    </Dialog>
  );
}

export function MobileMenuDialog({
  open,
  onClose,
  items,
}: {
  open: boolean;
  onClose: () => void;
  items: Array<{ label: string; icon: ReactNode; run: () => void }>;
}) {
  return (
    <Dialog open={open} onClose={onClose} closeOnEscape={false} title="Menu" maxWidthClass="md:max-w-sm">
      <div className="divide-y divide-[var(--hairline)] text-sm">
        {items.map((item) => (
          <button
            key={item.label}
            type="button"
            onClick={() => { onClose(); item.run(); }}
            className="cr-press w-full min-h-[48px] px-6 py-3 flex items-center justify-between text-left hover:bg-[var(--stone-2)] cursor-pointer"
          >
            <span className="flex items-center gap-3 font-medium">{item.icon}{item.label}</span>
            <ChevronRight className="w-4 h-4 text-[var(--ink-secondary)]" />
          </button>
        ))}
      </div>
    </Dialog>
  );
}
