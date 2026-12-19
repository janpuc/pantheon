import { useState, type FormEvent } from "react";
import { formatApiError, type BlockedItemV2 } from "../api";

const button = "text-left min-h-9 px-2 py-1 hover:bg-[var(--stone-2)] cursor-pointer disabled:opacity-50";

export function QuestionDock({ item, open, onOpen, onClose, onAnswer }: {
  item: BlockedItemV2; open: boolean; onOpen: () => void; onClose: () => void; onAnswer: (item: BlockedItemV2, value: string) => Promise<void>;
}) {
  const [text, setText] = useState("");
  const [writing, setWriting] = useState(!item.options?.length);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const approve = item.kind === "irreversible";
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
  return <section data-question-dock aria-label={item.options?.length ? "Question" : "Blocked item"} className="shrink-0 border border-[var(--amber)]/35 px-2" onKeyDown={(e) => {
    if (e.key === "Escape" && writing && item.options?.length) {
      e.preventDefault();
      setWriting(false);
    }
  }}>
    {open ? <div className="py-2 space-y-1">
      <div className="flex items-start justify-between gap-2"><p className="min-w-0 text-sm text-[var(--amber)]">{item.title}</p><button className="shrink-0 text-xs min-h-8 px-2 cursor-pointer" type="button" onClick={onClose}>Later</button></div>
      {(approve && item.command) && <p className="break-all text-xs">{item.command}</p>}
      {writing ? <form onSubmit={(e: FormEvent) => { e.preventDefault(); void submit(text); }} className="flex gap-2">
        <input autoFocus value={text} onChange={(e) => setText(e.target.value)} aria-label={approve ? "Reason" : "Your answer"} placeholder={approve ? "Reason to approve once" : "Your answer"} className="flex-1 min-w-0 px-2 bg-[var(--stone-1)] border border-[var(--hairline)]" />
        <button className={button} type="submit" disabled={pending || !text.trim()}>{approve ? "Approve once" : "Send"}</button>
      </form> : <div className="grid">
        {item.options?.map((option, i) => <button key={option} autoFocus={i === 0} className={button} type="button" disabled={pending} onClick={() => void submit(option)}>
          {option}{option === item.default && <span className="ml-2 text-xs text-[var(--ink-secondary)]">Default</span>}
        </button>)}
        <button className={button} type="button" onClick={() => setWriting(true)}>Write an answer</button>
      </div>}
      {error && <p role="alert" className="text-sm text-[var(--crimson)]">{error}</p>}
    </div> : <button className={`${button} w-full truncate text-sm text-[var(--amber)]`} type="button" onClick={onOpen}>◆ {item.title}</button>}
  </section>;
}
