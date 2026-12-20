import { useEffect, useState, type FormEvent } from "react";
import { KeyRound, ShieldCheck } from "lucide-react";
import { AuthInfo, formatApiError } from "../api";
import { isPasskeySupported, loginWithPasskey } from "../auth/passkey";

const SIGN_IN_MOTIF_PHRASES = [
  "every mind, one roof.",
  "notes that endure.",
  "hands that outlast the night.",
  "one voice, nothing hidden.",
  "yours, on your metal.",
  "for you.",
];

function SignInMotif() {
  const reducedMotion = typeof window !== "undefined" && window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
  const [index, setIndex] = useState(reducedMotion ? SIGN_IN_MOTIF_PHRASES.length - 1 : 0);
  const [visible, setVisible] = useState(true);

  useEffect(() => {
    if (reducedMotion || index >= SIGN_IN_MOTIF_PHRASES.length - 1) return;
    const fadeTimer = window.setTimeout(() => setVisible(false), 1850);
    const nextTimer = window.setTimeout(() => {
      setIndex((i) => Math.min(i + 1, SIGN_IN_MOTIF_PHRASES.length - 1));
      setVisible(true);
    }, 2300);
    return () => { window.clearTimeout(fadeTimer); window.clearTimeout(nextTimer); };
  }, [index, reducedMotion]);

  const settled = index === SIGN_IN_MOTIF_PHRASES.length - 1;
  return (
    <p className="text-xs text-zinc-400 mt-0.5 min-h-[1.125rem]">
      Pantheon is{" "}
      <span className={`cr-motif inline-block ${visible ? "opacity-100" : "opacity-0"} ${settled ? "text-[#f4f4f6] font-medium" : "text-zinc-300"}`}>
        {SIGN_IN_MOTIF_PHRASES[index]}
      </span>
    </p>
  );
}

interface SignInScreenProps {
  auth: AuthInfo;
  tokenInput: string;
  authError: string;
  onTokenChange: (v: string) => void;
  onSubmit: (e: FormEvent) => void;
  onPasskeySuccess?: () => Promise<void> | void;
}

export function SignInScreen({ auth, tokenInput, authError, onTokenChange, onSubmit, onPasskeySuccess }: SignInScreenProps) {
  const passkeySupported = isPasskeySupported();
  const [passkeyBusy, setPasskeyBusy] = useState(false);
  const [passkeyError, setPasskeyError] = useState("");

  async function handlePasskeySignIn() {
    if (passkeyBusy) return;
    setPasskeyBusy(true);
    setPasskeyError("");
    try {
      const res = await loginWithPasskey();
      if (res.authenticated) {
        await onPasskeySuccess?.();
      } else {
        setPasskeyError("Passkey authentication was rejected by server.");
      }
    } catch (err) {
      setPasskeyError(formatApiError(err, "Passkey sign in failed").message);
    } finally {
      setPasskeyBusy(false);
    }
  }

  return (
    <div className="cr-app-shell cr-scroll cr-safe-top cr-safe-bottom-kb relative bg-[#07080b] text-[#f4f4f6]">
      <img src="/hero-backdrop.jpg" alt="" aria-hidden="true" className="absolute inset-0 w-full h-full object-cover object-center opacity-55 select-none pointer-events-none" />
      <div aria-hidden="true" className="absolute inset-0 bg-gradient-to-b from-[#07080b]/80 via-[#07080b]/60 to-[#07080b]/92 pointer-events-none" />
      <div className="relative z-10 flex min-h-full items-center justify-center p-4 sm:p-6">
        <div className="w-full max-w-sm basalt-rim border border-white/12 bg-[#0d0f15]/92 backdrop-blur-md p-6 sm:p-7 shadow-2xl">
          <div className="flex items-center gap-3 mb-6">
            <img src="/icon.svg" alt="Pantheon" className="w-9 h-9" />
            <div>
              <h1 className="font-display text-lg font-semibold tracking-tight text-[#f2f4f8]">Pantheon</h1>
              <SignInMotif />
            </div>
          </div>

          {auth.mode === "oidc" && (
            <a href={auth.login_url} className="w-full min-h-11 mb-3 flex items-center justify-center gap-2 bg-[#22d3ee] text-[#061318] cr-chamfer text-sm font-semibold py-2.5 px-4 hover:opacity-90 transition">
              <ShieldCheck className="w-4 h-4" /> Continue with SSO
            </a>
          )}

          {passkeySupported && (
            <div className="mb-5 space-y-2">
              <button
                type="button"
                disabled={passkeyBusy}
                onClick={() => void handlePasskeySignIn()}
                className={
                  auth.mode === "oidc"
                    ? "w-full min-h-11 flex items-center justify-center gap-2 border border-white/14 bg-[#07080b]/80 py-2.5 px-4 text-sm font-medium text-[#f2f4f8] hover:border-[#22d3ee]/60 hover:bg-white/6 transition cursor-pointer disabled:opacity-50"
                    : "w-full min-h-11 flex items-center justify-center gap-2 bg-[#22d3ee] text-[#061318] cr-chamfer text-sm font-semibold py-2.5 px-4 hover:opacity-90 transition cursor-pointer disabled:opacity-50"
                }
              >
                <KeyRound className="w-4 h-4" />
                <span>{passkeyBusy ? "Verifying passkey" : "Sign in with Passkey"}</span>
              </button>
              {passkeyError && <p className="text-xs text-[#ef4444] break-words [overflow-wrap:anywhere]">{passkeyError}</p>}
            </div>
          )}

          <form onSubmit={onSubmit} className="space-y-3">
            <label className="block text-xs font-medium text-[#9ba3b4]">
              {auth.mode === "oidc" || passkeySupported ? "Or sign in with an API token" : "API token"}
            </label>
            <input
              type="password"
              value={tokenInput}
              onChange={(e) => onTokenChange(e.target.value)}
              placeholder="Paste token"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className="w-full min-h-11 border border-white/14 bg-[#07080b]/90 px-3 py-2 text-[16px] sm:text-sm text-[#f2f4f8] placeholder:text-[#636b7c] focus:outline-none focus:border-[#22d3ee]"
            />
            {authError && <p className="text-xs text-[#ef4444] break-words [overflow-wrap:anywhere]">{authError}</p>}
            <button
              type="submit"
              className={
                auth.mode === "oidc" || passkeySupported
                  ? "w-full min-h-11 border border-white/14 py-2 text-sm font-medium text-[#f2f4f8] hover:bg-white/6 transition cursor-pointer"
                  : "w-full min-h-11 bg-[#22d3ee] text-[#061318] cr-chamfer text-sm font-semibold py-2.5 px-4 hover:opacity-90 transition cursor-pointer"
              }
            >
              Sign in with token
            </button>
          </form>
        </div>
      </div>
    </div>
  );
}
