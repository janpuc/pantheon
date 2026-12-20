import { useCallback, useRef, useState, type KeyboardEvent, type RefObject } from "react";
import { authHeaders } from "../api";
import { localGhostMatch, nextWordFromSuffix } from "../suggest";

interface UseGhostOpts {
  enabled: boolean;
  sending: boolean;
  mountedProject: string;
  forkMode: boolean;
  setForkMode: (v: boolean) => void;
  composer: string;
  setComposer: (v: string) => void;
  composerInputRef: RefObject<HTMLInputElement | HTMLTextAreaElement | null>;
  composerHistory: string[];
  projectIds: string[];
}

async function fetchSuggest(project: string, mode: string, prefix: string, signal: AbortSignal): Promise<string> {
  const resp = await fetch("/api/v1/stream/suggest", {
    method: "POST",
    signal,
    headers: authHeaders({ "Content-Type": "application/json" }),
    credentials: "same-origin",
    body: JSON.stringify({ project_id: project, prefix: prefix.length > 2000 ? prefix.slice(-2000) : prefix, mode }),
  });
  return resp.ok ? (((await resp.json()) as { suffix?: string }).suffix || "") : "";
}

const wordCount = (s: string) => s.trim().split(/\s+/).filter(Boolean).length;

export function useGhostAutocomplete(opts: UseGhostOpts) {
  const { enabled, sending, mountedProject, forkMode, setForkMode, composer, setComposer, composerInputRef, composerHistory, projectIds } = opts;
  const [ghostSuffix, setGhostSuffix] = useState("");
  const abortRef = useRef<AbortController | null>(null);
  const prefetchRef = useRef<{ ac: AbortController | null; key: string }>({ ac: null, key: "" });
  const cacheRef = useRef<Map<string, { suffix: string; expiresAt: number }>>(new Map());
  const timerRef = useRef<number | null>(null);
  const seqRef = useRef(0);
  const prevRef = useRef("");

  const mode = forkMode ? "question" : "normal";
  const cacheKey = (prefix: string) => `${mountedProject}\0${mode}\0${prefix}`;

  const getCache = useCallback((prefix: string): string | null => {
    const key = cacheKey(prefix);
    const hit = cacheRef.current.get(key);
    if (!hit) return null;
    cacheRef.current.delete(key);
    if (Date.now() >= hit.expiresAt) return null;
    cacheRef.current.set(key, hit);
    return hit.suffix;
  }, [mountedProject, mode]);

  const putCache = useCallback((prefix: string, suffix: string) => {
    if (!suffix) return;
    const cache = cacheRef.current;
    const key = cacheKey(prefix);
    cache.delete(key);
    cache.set(key, { suffix, expiresAt: Date.now() + 60_000 });
    while (cache.size > 32) {
      const oldest = cache.keys().next().value;
      if (oldest === undefined) break;
      cache.delete(oldest);
    }
  }, [mountedProject, mode]);

  const cancelPending = useCallback(() => {
    if (timerRef.current !== null) { window.clearTimeout(timerRef.current); timerRef.current = null; }
    abortRef.current?.abort();
    abortRef.current = null;
  }, []);

  const dismissGhost = useCallback(() => {
    cancelPending();
    prefetchRef.current.ac?.abort();
    prefetchRef.current = { ac: null, key: "" };
    seqRef.current += 1;
    setGhostSuffix("");
  }, [cancelPending]);

  const canSuggest = (p: string) => enabled && !sending && Boolean(p.trim()) && !p.trim().startsWith("/");

  const prefetchTail = useCallback((target: string) => {
    if (!canSuggest(target)) return;
    const cached = getCache(target);
    if (cached) { setGhostSuffix((c) => ((composerInputRef.current?.value ?? "") + c === target ? c + cached : c)); return; }
    const key = cacheKey(target);
    if (prefetchRef.current.key === key) return;
    prefetchRef.current.ac?.abort();
    const ac = new AbortController();
    prefetchRef.current = { ac, key };
    void fetchSuggest(mountedProject, mode, target, ac.signal)
      .then((suffix) => {
        if (!suffix) return;
        putCache(target, suffix);
        setGhostSuffix((c) => ((composerInputRef.current?.value ?? "") + c === target ? c + suffix : c));
      })
      .catch(() => {})
      .finally(() => { if (prefetchRef.current.ac === ac) prefetchRef.current = { ac: null, key: "" }; });
  }, [enabled, sending, mountedProject, mode, getCache, putCache, composerInputRef]);

  const scheduleFetch = useCallback((prefix: string, delayMs = 160) => {
    cancelPending();
    if (!canSuggest(prefix)) return;
    const cached = getCache(prefix);
    if (cached) { setGhostSuffix(cached); return; }
    const seq = ++seqRef.current;
    timerRef.current = window.setTimeout(async () => {
      timerRef.current = null;
      if (seq !== seqRef.current) return;
      const ac = new AbortController();
      abortRef.current = ac;
      try {
        const suffix = await fetchSuggest(mountedProject, mode, prefix, ac.signal);
        if (suffix) putCache(prefix, suffix);
        if (seq === seqRef.current && (composerInputRef.current?.value ?? "") === prefix && suffix) setGhostSuffix(suffix);
      } catch { /* ignore */ } finally {
        if (abortRef.current === ac) abortRef.current = null;
      }
    }, delayMs);
  }, [enabled, sending, mountedProject, mode, cancelPending, getCache, putCache, composerInputRef]);

  const advanceRemaining = (nextVal: string, rest: string) => {
    if (!rest) {
      const cached = getCache(nextVal);
      if (cached) {
        setGhostSuffix(cached);
        if (wordCount(cached) <= 2) prefetchTail(nextVal + cached);
      } else {
        scheduleFetch(nextVal, 80);
      }
    } else if (wordCount(rest) <= 2) {
      prefetchTail(nextVal + rest);
    }
  };

  const applyAccept = (nextVal: string, rest: string) => {
    prevRef.current = nextVal;
    setComposer(nextVal);
    if (rest) setGhostSuffix(rest); else dismissGhost();
    requestAnimationFrame(() => { const el = composerInputRef.current; if (el) { el.focus(); el.setSelectionRange(nextVal.length, nextVal.length); } });
    advanceRemaining(nextVal, rest);
  };

  const handleChange = (nextVal: string) => {
    const prevVal = prevRef.current;
    if (!forkMode && prevVal === "" && nextVal === "?") { setForkMode(true); prevRef.current = ""; setComposer(""); dismissGhost(); return; }
    prevRef.current = nextVal;
    setComposer(nextVal);
    cancelPending();
    seqRef.current += 1;
    if (!enabled || !nextVal) { setGhostSuffix(""); return; }

    if (ghostSuffix && nextVal.startsWith(prevVal)) {
      const added = nextVal.slice(prevVal.length);
      if (added && ghostSuffix.startsWith(added)) {
        const remaining = ghostSuffix.slice(added.length);
        setGhostSuffix(remaining);
        advanceRemaining(nextVal, remaining);
        return;
      }
    }
    const cached = getCache(nextVal);
    if (cached) { setGhostSuffix(cached); return; }
    if (!forkMode) {
      const local = localGhostMatch(nextVal, composerHistory, projectIds);
      if (local) { setGhostSuffix(local); return; }
    }
    setGhostSuffix("");
    scheduleFetch(nextVal, 160);
  };

  const acceptFull = () => { if (ghostSuffix) applyAccept(composer + ghostSuffix, ""); };
  const acceptWord = () => {
    if (!ghostSuffix) return;
    const { accepted, rest } = nextWordFromSuffix(ghostSuffix);
    if (accepted) applyAccept(composer + accepted, rest);
  };

  const handleKeyDown = (e: KeyboardEvent<HTMLInputElement | HTMLTextAreaElement>) => {
    if (forkMode && (e.key === "Escape" || (e.key === "Backspace" && composer === ""))) { e.preventDefault(); e.stopPropagation(); setForkMode(false); return; }
    if (!ghostSuffix) return;
    if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); dismissGhost(); }
    else if (e.key === "Tab" && !e.shiftKey && !composer.trim().startsWith("/")) { e.preventDefault(); acceptWord(); }
    else if (e.key === "Tab" && e.shiftKey) { e.preventDefault(); acceptFull(); }
    else if (e.key === "ArrowRight" && e.currentTarget.selectionStart === e.currentTarget.value.length && e.currentTarget.selectionEnd === e.currentTarget.value.length) {
      e.preventDefault();
      acceptFull();
    }
  };

  const syncPrev = useCallback((val: string) => { prevRef.current = val; }, []);
  return { ghostSuffix, dismissGhost, handleChange, handleKeyDown, acceptFull, syncPrev };
}
