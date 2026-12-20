import { useState, type FormEvent } from "react";
import { ChevronDown, ChevronRight } from "lucide-react";
import { formatApiError, type BlockedItemV2 } from "../api";
import { isTouchPrimary } from "../hooks/useVisualViewport";

const optionButton = "cr-press flex min-h-11 w-full items-center justify-between gap-2 rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-2 text-left text-sm text-[var(--ink-primary)] cursor-pointer active:scale-[0.99] hover:border-[var(--amber)]/45 disabled:opacity-50";

export function QuestionDock({ item, open, onOpen, onClose, onAnswer }: {
  item: BlockedItemV2; open: boolean; onOpen: () => void; onClose: () => void; onAnswer: (item: BlockedItemV2, value: string) => Promise<void>;
}) {
  const [text, setText] = useState("");
  const [writing, setWriting] = useState(!item.options?.length);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const approve = item.kind === "irreversible";
  const autoFocus = !isTouchPrimary();
  async function submit(value: string) {
    if (!value.trim() || pending) return;
    setPending(true);
    setError("");
    try {
      await onAnswer(item, value.trim());
      onClose();
    } catch (err) {
      setError(formatApiError(err, "Could not send your answer").message);
    } finally { setPending(false); }
  }
  return <section data-question-dock aria-label={item.options?.length ? "Question" : "Blocked item"} className="shrink-0 min-w-0" onKeyDown={(e) => {
    if (e.key === "Escape" && writing && item.options?.length) {
      e.preventDefault();
      setWriting(false);
    }
  }}>
    {open ? <div className="min-w-0 max-h-[55vh] space-y-2.5 overflow-y-auto overscroll-contain rounded-xl border border-[var(--amber)]/45 bg-[var(--amber)]/[0.07] p-3">
      <div className="flex min-w-0 items-start justify-between gap-2">
        <p className="min-w-0 break-words text-sm font-medium text-[var(--amber)] [overflow-wrap:anywhere]">{item.title}</p>
        <button className="cr-press inline-flex min-h-11 shrink-0 items-center justify-center rounded-lg border border-transparent px-2.5 text-xs text-[var(--ink-secondary)] cursor-pointer hover:bg-[var(--stone-2)]" type="button" onClick={onClose}>Later</button>
      </div>
      {item.body && <p className="min-w-0 break-words text-xs text-[var(--ink-secondary)] [overflow-wrap:anywhere]">{item.body}</p>}
      {(approve && item.command) && (
        <div className="min-w-0 space-y-1">
          <pre className="max-w-full overflow-x-auto overscroll-x-contain rounded-lg border border-[var(--hairline)] bg-[var(--stone-0)] p-2.5 font-mono text-xs text-[var(--ink-primary)]">{item.command}</pre>
          {item.rule && <span className="inline-flex items-center rounded border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 px-2 py-1 font-mono text-[11px] text-[var(--crimson)]">{item.rule}</span>}
        </div>
      )}
      {writing ? <form onSubmit={(e: FormEvent) => { e.preventDefault(); void submit(text); }} className="flex min-w-0 items-center gap-2">
        <input autoFocus={autoFocus} value={text} onChange={(e) => setText(e.target.value)} aria-label={approve ? "Reason" : "Your answer"} placeholder={approve ? "Reason to approve once" : "Your answer"} className="min-h-11 min-w-0 flex-1 rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 py-2 text-[16px] focus:outline-none sm:text-sm" />
        <button className="cr-press inline-flex min-h-11 shrink-0 items-center justify-center rounded-lg border border-[var(--amber)]/45 bg-[var(--stone-1)] px-3 text-sm font-semibold text-[var(--amber)] cursor-pointer active:scale-[0.99] disabled:opacity-50" type="submit" disabled={pending || !text.trim()}>{approve ? "Approve once" : "Send"}</button>
      </form> : <div className="grid min-w-0 gap-1.5">
        {item.options?.map((option, i) => <button key={option} autoFocus={autoFocus && i === 0} className={optionButton} type="button" disabled={pending} onClick={() => void submit(option)}>
          <span className="min-w-0 break-words [overflow-wrap:anywhere]">{option}</span>
          {option === item.default && <span className="shrink-0 rounded border border-[var(--hairline)] bg-[var(--stone-2)] px-1.5 py-0.5 text-[11px] text-[var(--ink-secondary)]">Default</span>}
        </button>)}
        <button className={optionButton} type="button" onClick={() => setWriting(true)}>
          <span className="text-[var(--ink-secondary)]">Write an answer</span>
          <ChevronRight className="h-4 w-4 shrink-0 text-[var(--ink-secondary)]" />
        </button>
      </div>}
      {error && <p role="alert" className="min-w-0 break-words text-sm text-[var(--crimson)] [overflow-wrap:anywhere]">{error}</p>}
    </div> : <button className="cr-press flex min-h-11 w-full min-w-0 items-center gap-2 rounded-lg border border-[var(--amber)]/40 bg-[var(--amber)]/[0.07] px-3 py-2 text-left text-sm text-[var(--amber)] cursor-pointer active:scale-[0.99]" type="button" onClick={onOpen}>
      <span className="h-2 w-2 shrink-0 rounded-full bg-[var(--amber)]" aria-hidden="true" />
      <span className="min-w-0 flex-1 truncate">{item.title}</span>
      <ChevronDown className="h-4 w-4 shrink-0" />
    </button>}
  </section>;
}
