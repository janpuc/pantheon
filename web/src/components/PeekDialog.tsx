import { useCallback, useEffect, useRef, useState } from "react";
import { ArrowUp } from "lucide-react";
import { apiFetch, authHeaders, formatApiError, parseApiErrorResponse, readSSEStream } from "../api";
import { Markdown } from "../Markdown";
import { Button, Dialog, OculusBeamText } from "../ui";
import { runWithToast } from "../utils";
import { isTouchPrimary } from "../hooks/useVisualViewport";

interface PeekTurn {
  id: string;
  question: string;
  answer: string;
  model?: string;
  work_role?: string;
  streaming?: boolean;
}

interface PeekDialogProps {
  open: boolean;
  initialQuestion: string;
  onInitialConsumed: () => void;
  mountedProject: string;
  foregroundModel?: string;
  onClose: () => void;
  onPromoted: () => Promise<void>;
  showToast: (msg: string) => void;
}

export default function PeekDialog({
  open,
  initialQuestion,
  onInitialConsumed,
  mountedProject,
  foregroundModel,
  onClose,
  onPromoted,
  showToast,
}: PeekDialogProps) {
  const [input, setInput] = useState("");
  const [sending, setSending] = useState(false);
  const [turns, setTurns] = useState<PeekTurn[]>([]);
  const abortRef = useRef<AbortController | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);

  const resetAndClose = useCallback(() => {
    abortRef.current?.abort();
    abortRef.current = null;
    setTurns([]);
    setInput("");
    setSending(false);
    onClose();
  }, [onClose]);

  const ask = useCallback(
    async (rawQuestion: string) => {
      const cleanQ = rawQuestion.replace(/^\?\s*/, "").trim();
      if (!cleanQ || sending) return;
      setInput("");
      const turnId = `peek-${Date.now()}`;
      const prior = turns
        .filter((t) => t.question.trim() && t.answer.trim())
        .map((t) => `User: ${t.question}\nAssistant: ${t.answer.slice(0, 600)}`)
        .join("\n\n");
      const message = prior ? `Ephemeral side-question context:\n${prior}\n\nFollow-up question: ${cleanQ}` : cleanQ;

      setTurns((prev) => [...prev, { id: turnId, question: cleanQ, answer: "", model: foregroundModel, work_role: "chat", streaming: true }]);
      setSending(true);
      const ac = new AbortController();
      abortRef.current = ac;

      const patchTurn = (fn: (t: PeekTurn) => PeekTurn) => setTurns((prev) => prev.map((t) => (t.id === turnId ? fn(t) : t)));

      try {
        const resp = await fetch("/api/v1/stream/chat", {
          method: "POST",
          signal: ac.signal,
          headers: authHeaders({ "Content-Type": "application/json", Accept: "text/event-stream" }),
          credentials: "same-origin",
          body: JSON.stringify({ project_id: mountedProject, message, fork: true, stream: true }),
        });
        if (!resp.ok || !resp.body) throw parseApiErrorResponse(resp.status, await resp.text());
        await readSSEStream(resp.body, (ev, p) => {
          if (ev === "start") {
            patchTurn((t) => ({ ...t, model: String(p.model || t.model || ""), work_role: String(p.role || t.work_role || "chat") }));
          } else if (ev === "delta") {
            patchTurn((t) => ({ ...t, answer: t.answer + String(p.text || "") }));
          } else if (ev === "done") {
            patchTurn((t) => ({ ...t, answer: String(p.text || t.answer), model: String(p.model || t.model || ""), work_role: String(p.role || t.work_role || "chat"), streaming: false }));
          } else if (ev === "error") {
            patchTurn((t) => ({ ...t, answer: `Error: ${String(p.error || "unknown error")}`, streaming: false }));
          }
        });
      } catch (err) {
        if (!ac.signal.aborted) patchTurn((t) => ({ ...t, answer: `Error: ${formatApiError(err, "Side question failed").message}`, streaming: false }));
      } finally {
        if (abortRef.current === ac) abortRef.current = null;
        setSending(false);
        patchTurn((t) => ({ ...t, streaming: false }));
      }
    },
    [mountedProject, sending, turns, foregroundModel]
  );

  useEffect(() => {
    if (!open) {
      abortRef.current?.abort();
      abortRef.current = null;
      setTurns([]);
      setInput("");
      setSending(false);
      return;
    }
    if (initialQuestion) {
      onInitialConsumed();
      void ask(initialQuestion);
    } else {
      window.setTimeout(() => { if (!isTouchPrimary()) inputRef.current?.focus(); }, 30);
    }
  }, [open, initialQuestion]);

  const handlePromote = () => {
    const completed = turns.filter((t) => t.question.trim() || t.answer.trim());
    if (!completed.length || sending) return;
    void runWithToast(
      async () => {
        await apiFetch("/api/v1/stream/promote", {
          method: "POST",
          json: {
            session_id: "default",
            project_id: mountedProject,
            turns: completed.map((t) => ({ question: t.question, answer: t.answer, model: t.model, role: t.work_role })),
          },
        });
        resetAndClose();
        await onPromoted();
        showToast("Promoted to Stream");
      },
      "Promote failed",
      showToast
    );
  };

  const handleSaveToBrain = () => {
    const latest = [...turns].reverse().find((t) => t.answer.trim());
    if (!latest || sending) return;
    void runWithToast(
      async () => {
        const scope = mountedProject ? `project:${mountedProject}` : "global";
        const statement = latest.question ? `${latest.question} -> ${latest.answer.trim()}` : latest.answer.trim();
        await apiFetch("/api/v1/brain/retain", { method: "POST", json: { scope, statement, confidence: 0.9, author: "side question", source: "side-question" } });
        resetAndClose();
        showToast("Saved to notes");
      },
      "Save failed",
      showToast
    );
  };

  return (
    <Dialog
      open={open}
      onClose={resetAndClose}
      zIndexClass="z-[65]"
      closeOnEscape={false}
      maxWidthClass="md:max-w-2xl"
      loading={sending}
      loadingTone="amber"
      title={
        <span className="flex items-center gap-2 min-w-0">
          <span className="tabular-nums text-xs font-semibold text-[var(--amber)]">? Side question</span>
          <span className="text-xs font-normal text-[var(--ink-secondary)] truncate">
            {mountedProject ? `/in ${mountedProject} (ephemeral)` : "ephemeral, not saved to Stream"}
          </span>
        </span>
      }
    >
      <div className="flex-1 min-h-0 cr-scroll px-4 py-4 space-y-4 text-sm sm:px-6">
        {turns.length === 0 ? (
          <p className="text-xs text-[var(--ink-secondary)] py-6 text-center">
            Ask a quick side question without polluting your main Stream. Dismiss with Esc, promote to Stream, or save to Brain.
          </p>
        ) : (
          turns.map((t) => (
            <div key={t.id} className="space-y-2">
              <div className="text-xs font-medium text-[var(--ink-primary)] flex items-start gap-2">
                <span className="tabular-nums text-[var(--amber)] shrink-0">?</span>
                <span className="whitespace-pre-wrap">{t.question}</span>
              </div>
              <div className="pl-4 border-l border-[var(--hairline)] text-sm leading-relaxed text-[var(--ink-primary)]">
                {t.streaming && !t.answer ? <OculusBeamText tone="amber" className="text-xs tabular-nums">Quick answer</OculusBeamText> : <Markdown content={t.answer} streaming={t.streaming} />}
              </div>
            </div>
          ))
        )}
      </div>

      {turns.some((t) => t.answer.trim() && !t.streaming) && (
        <div className="px-6 py-2.5 border-t border-[var(--hairline)] bg-[var(--stone-0)] flex flex-wrap items-center justify-between gap-2 text-xs">
          <div className="flex items-center gap-2">
            <Button variant="primary" size="sm" onClick={handlePromote} disabled={sending}>Promote to Stream</Button>
            <Button variant="secondary" size="sm" onClick={handleSaveToBrain} disabled={sending}>Save to Brain</Button>
          </div>
          <button type="button" onClick={resetAndClose} className="text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] tabular-nums text-xs cursor-pointer">
            Esc dismiss
          </button>
        </div>
      )}

      <form onSubmit={(e) => { e.preventDefault(); void ask(input); }} className="flex items-center gap-2 border-t border-[var(--hairline)] bg-[var(--stone-1)] p-3">
        <input
          ref={inputRef}
          value={input}
          onChange={(e) => setInput(e.target.value)}
          placeholder={turns.length > 0 ? "Ask a follow-up" : "Ask a quick side question"}
          aria-label="Side question"
          className="min-h-11 min-w-0 flex-1 rounded-lg bg-transparent px-2 py-2 text-[16px] focus:outline-none sm:text-sm"
        />
        <Button type="submit" variant="primary" disabled={!input.trim() || sending} className="min-h-11 min-w-11 shrink-0 rounded-lg px-0">
          <ArrowUp className="w-4 h-4" />
        </Button>
      </form>
    </Dialog>
  );
}
