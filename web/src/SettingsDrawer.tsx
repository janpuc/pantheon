import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Bell, ChevronDown, ChevronRight, KeyRound, Lock, LogOut, Moon, Settings, ShieldCheck, Sparkles, Sun, Trash2 } from "lucide-react";
import { apiFetch, AuthInfo, deletePasskey, formatApiError, getSavedToken, listPasskeys, PasskeyCredential, setSavedToken, StatusResponse, VAPIDInfo } from "./api";
import { getArtifactE2EEPreference, hasActiveE2EEKey, isPasskeySupported, registerPasskey, setArtifactE2EEPreference } from "./auth/passkey";
import { Button, NoticeBanner, SegmentedTabs, shortModelName, SlideDrawer, Switch } from "./ui";
import { formatRelativeTime } from "./utils";

function urlBase64ToUint8Array(b64: string): Uint8Array<ArrayBuffer> {
  const raw = window.atob((b64 + "=".repeat((4 - (b64.length % 4)) % 4)).replace(/-/g, "+").replace(/_/g, "/"));
  const out = new Uint8Array(new ArrayBuffer(raw.length));
  for (let i = 0; i < raw.length; ++i) out[i] = raw.charCodeAt(i);
  return out;
}

interface SettingsDrawerProps {
  views: Array<{ label: string; icon: ReactNode; badge?: number; run: () => void }>;
  open: boolean; onClose: () => void; dark: boolean; onSetDark: (dark: boolean) => void;
  autocompleteEnabled: boolean; onSetAutocomplete: (enabled: boolean) => void;
  sseConnected: boolean; status: StatusResponse | null; auth: AuthInfo | null;
  onSignOut: () => void; onTokenSaved: () => void; closeOnEscape?: boolean;
}

export default function SettingsDrawer({
  views, open, onClose, dark, onSetDark, autocompleteEnabled, onSetAutocomplete, sseConnected, status, auth, onSignOut, onTokenSaved, closeOnEscape = true,
}: SettingsDrawerProps) {
  const [vapid, setVapid] = useState<VAPIDInfo | null>(null);
  const [pushSubscribed, setPushSubscribed] = useState(false);
  const [pushBusy, setPushBusy] = useState(false);
  const [notice, setNotice] = useState("");
  const [tokenDraft, setTokenDraft] = useState("");
  const [hasSavedToken, setHasSavedToken] = useState(false);
  const [tokenOverrideOpen, setTokenOverrideOpen] = useState(false);
  const [passkeys, setPasskeys] = useState<PasskeyCredential[]>([]);
  const [passkeyLabel, setPasskeyLabel] = useState("");
  const [passkeyBusy, setPasskeyBusy] = useState(false);
  const [deletingPasskeyId, setDeletingPasskeyId] = useState("");
  const [confirmDeletePasskeyId, setConfirmDeletePasskeyId] = useState("");
  const [artifactE2EE, setArtifactE2EE] = useState(() => getArtifactE2EEPreference());
  const passkeySupported = isPasskeySupported();
  const e2eeKeyActive = hasActiveE2EEKey();

  async function loadPushState() {
    setVapid(await apiFetch<VAPIDInfo>("/api/v1/push/vapid-public-key").catch(() => null));
    if ("serviceWorker" in navigator && "PushManager" in window) {
      try { setPushSubscribed(Boolean(await (await navigator.serviceWorker.ready).pushManager.getSubscription())); }
      catch { setPushSubscribed(false); }
    }
  }

  async function loadPasskeys() {
    try {
      setPasskeys(await listPasskeys());
    } catch {
      setPasskeys([]);
    }
  }

  useEffect(() => {
    if (!open) return;
    setNotice(""); setTokenDraft(""); setHasSavedToken(Boolean(getSavedToken())); setTokenOverrideOpen(false);
    setPasskeyLabel(""); setConfirmDeletePasskeyId(""); setArtifactE2EE(getArtifactE2EEPreference());
    void loadPushState();
    void loadPasskeys();
  }, [open]);

  async function handleRegisterPasskey(e: FormEvent) {
    e.preventDefault();
    if (passkeyBusy) return;
    setPasskeyBusy(true);
    setNotice("");
    try {
      const res = await registerPasskey(passkeyLabel.trim() || "This device");
      setPasskeyLabel("");
      await loadPasskeys();
      setNotice(
        res.prf_supported
          ? `Registered passkey "${res.credential.name}" with PRF E2EE support.`
          : `Registered passkey "${res.credential.name}".`
      );
    } catch (err) {
      setNotice(`Passkey registration error: ${formatApiError(err).message}`);
    } finally {
      setPasskeyBusy(false);
    }
  }

  async function handleDeletePasskey(id: string) {
    setDeletingPasskeyId(id);
    setNotice("");
    try {
      await deletePasskey(id);
      setConfirmDeletePasskeyId("");
      setPasskeys((prev) => prev.filter((c) => c.id !== id));
      setNotice("Removed passkey credential.");
    } catch (err) {
      setNotice(`Delete passkey error: ${formatApiError(err).message}`);
    } finally {
      setDeletingPasskeyId("");
    }
  }

  function handleToggleArtifactE2EE(enabled: boolean) {
    setArtifactE2EE(enabled);
    setArtifactE2EEPreference(enabled);
    setNotice(
      enabled
        ? e2eeKeyActive
          ? "Artifact E2EE enabled using active in-memory PRF key."
          : "Artifact E2EE enabled. Sign in with a PRF passkey to unlock the in-memory key."
        : "Artifact E2EE disabled and in-memory key cleared."
    );
  }

  async function runPush(fn: () => Promise<void>, errPrefix: string) {
    setPushBusy(true); setNotice("");
    try { await fn(); } catch (err) { setNotice(`${errPrefix}: ${formatApiError(err).message}`); } finally { setPushBusy(false); }
  }

  const handleTogglePush = () => {
    if (!("serviceWorker" in navigator) || !("PushManager" in window)) { setNotice("Web Push requires HTTPS and Add to Home Screen on iOS."); return; }
    void runPush(async () => {
      const reg = await navigator.serviceWorker.ready;
      const existing = await reg.pushManager.getSubscription();
      if (existing) {
        await apiFetch(`/api/v1/push/subscribe?endpoint=${encodeURIComponent(existing.endpoint)}`, { method: "DELETE" });
        await existing.unsubscribe();
        setPushSubscribed(false);
        setNotice("Disabled Web Push on this device.");
      } else {
        if (!vapid?.public_key) { setNotice("Push notifications are not enabled on this server."); return; }
        if ((await Notification.requestPermission()) !== "granted") { setNotice("Notification permission was not granted."); return; }
        const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: urlBase64ToUint8Array(vapid.public_key) });
        await apiFetch("/api/v1/push/subscribe", { method: "POST", json: sub.toJSON() });
        setPushSubscribed(true);
        setNotice("Enabled Web Push for this device.");
      }
      await loadPushState();
    }, "Web Push error");
  };

  const handleTestPush = () => void runPush(async () => { await apiFetch("/api/v1/push/test", { method: "POST", json: {} }); setNotice("Sent test notification."); }, "Test notification failed");

  function handleSaveToken(e: FormEvent) {
    e.preventDefault();
    if (!tokenDraft.trim()) return;
    setSavedToken(tokenDraft.trim()); setTokenDraft(""); setHasSavedToken(true); setNotice("Updated API token."); onTokenSaved();
  }

  const infoRows: Array<[string, string, string?]> = [
    ["Live stream", sseConnected ? "connected" : "reconnecting"],
    ...(status?.version ? [["Server", `${status.version}${status.namespace ? ` / ns/${status.namespace}` : ""}`] as [string, string]] : []),
    ...(status?.foreground_model ? [["Foreground voice", shortModelName(status.foreground_model), status.foreground_model] as [string, string, string]] : []),
    ...(auth ? [["Session", auth.identity?.email || auth.identity?.name || auth.mode] as [string, string]] : []),
  ];

  const tokenForm = (
    <form onSubmit={handleSaveToken} className="flex gap-2">
      <input type="password" value={tokenDraft} onChange={(e) => setTokenDraft(e.target.value)} placeholder="Paste bearer token" className="flex-1 border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2.5 py-1.5 text-xs focus:outline-none focus:border-[var(--oculus)]" />
      <Button type="submit" variant="secondary" size="sm" disabled={!tokenDraft.trim()}>Save</Button>
    </form>
  );

  return (
    <SlideDrawer open={open} onClose={onClose} closeOnEscape={closeOnEscape} title={<><Settings className="w-4 h-4 text-[var(--oculus)]" /><span>Settings</span></>}>
      <NoticeBanner message={notice} />

      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">Views</h4>
        <div className="grid grid-cols-2 gap-2">
          {views.map((v) => (
            <Button key={v.label} variant="secondary" size="sm" onClick={v.run} className="min-h-[40px]">
              {v.icon} {v.label}
              {v.badge ? <span className="font-mono text-[10px] tabular-nums px-1 border border-[var(--oculus)]/35 bg-[var(--oculus-dim)] text-[var(--oculus)]">{v.badge}</span> : null}
            </Button>
          ))}
        </div>
      </section>

      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5"><Sparkles className="w-3.5 h-3.5" /> Composer</h4>
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-4 flex items-center justify-between gap-4">
          <div className="space-y-1">
            <div className="text-xs font-medium text-[var(--ink-primary)]">Inline autocomplete</div>
            <p className="text-[11px] text-[var(--ink-secondary)]">Show muted ghost-text completions powered by your configured micro-task model.</p>
          </div>
          <Switch checked={autocompleteEnabled} onChange={onSetAutocomplete} size="md" ariaLabel="Inline autocomplete" />
        </div>
      </section>

      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">Appearance</h4>
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-4 flex items-center justify-between gap-4">
          <div className="space-y-1">
            <div className="text-xs font-medium text-[var(--ink-primary)]">Color theme</div>
            <p className="text-[11px] text-[var(--ink-secondary)]">Basalt dark obsidian or architectural stone light surface.</p>
          </div>
          <SegmentedTabs value={dark ? "dark" : "light"} onChange={(v) => onSetDark(v === "dark")} options={[{ value: "dark", label: "Dark", icon: <Moon className="w-3 h-3" /> }, { value: "light", label: "Light", icon: <Sun className="w-3 h-3" /> }]} ariaLabel="Color theme" />
        </div>
      </section>

      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5"><Bell className="w-3.5 h-3.5" /> Web Push notifications</h4>
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-4 space-y-3 text-xs">
          <div className="flex items-center justify-between gap-2">
            <span className="font-medium text-[var(--ink-primary)]">{pushSubscribed ? "Subscribed on this device" : "Human Gate alerts"}</span>
            {vapid && vapid.subscriptions > 0 && <span className="font-mono text-[10px] px-1.5 py-0.5 border border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--ink-secondary)]">{vapid.subscriptions} device{vapid.subscriptions === 1 ? "" : "s"}</span>}
          </div>
          <p className="text-[11px] text-[var(--ink-secondary)] leading-relaxed">Receive native alerts only when a verified build or a decision is waiting for you.</p>
          <div className="flex items-center gap-2">
            <Button variant={pushSubscribed ? "secondary" : "primary"} size="sm" loading={pushBusy} onClick={handleTogglePush}>{pushSubscribed ? "Disable Push" : "Enable Push"}</Button>
            {vapid && vapid.subscriptions > 0 && <Button variant="secondary" size="sm" disabled={pushBusy} onClick={handleTestPush}>Test Push</Button>}
          </div>
        </div>
      </section>

      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5"><KeyRound className="w-3.5 h-3.5" /> Passkeys and E2EE</h4>
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] divide-y divide-[var(--hairline)] text-xs">
          <div className="p-4 flex items-center justify-between gap-4">
            <div className="space-y-1">
              <div className="flex items-center gap-2">
                <Lock className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
                <span className="font-medium text-[var(--ink-primary)]">Artifact E2EE (WebAuthn PRF)</span>
                {e2eeKeyActive && (
                  <span className="font-mono text-[10px] px-1.5 py-0.5 border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)] uppercase">
                    Key active
                  </span>
                )}
              </div>
              <p className="text-[11px] text-[var(--ink-secondary)] leading-relaxed">
                Derive an in-memory AES-256-GCM key from your passkey PRF output. Key material never touches disk or localStorage.
              </p>
            </div>
            <Switch checked={artifactE2EE} onChange={handleToggleArtifactE2EE} size="md" ariaLabel="Artifact E2EE (WebAuthn PRF)" />
          </div>

          <div className="p-4 space-y-2.5">
            <div className="text-[11px] font-medium text-[var(--ink-secondary)]">Register Passkey</div>
            {passkeySupported ? (
              <form onSubmit={(e) => void handleRegisterPasskey(e)} className="flex gap-2">
                <input
                  type="text"
                  value={passkeyLabel}
                  onChange={(e) => setPasskeyLabel(e.target.value)}
                  placeholder="Device label (MacBook, YubiKey)"
                  className="flex-1 border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2.5 py-1.5 text-xs text-[var(--ink-primary)] focus:outline-none focus:border-[var(--oculus)]"
                />
                <Button type="submit" variant="primary" size="sm" loading={passkeyBusy}>
                  Register Passkey
                </Button>
              </form>
            ) : (
              <p className="text-[11px] text-[var(--ink-muted)]">
                WebAuthn passkeys are not supported in this browser.
              </p>
            )}
          </div>

          <div className="p-4 space-y-2">
            <div className="flex items-center justify-between">
              <span className="text-[11px] font-medium text-[var(--ink-secondary)]">Registered passkeys</span>
              <span className="font-mono text-[10px] text-[var(--ink-muted)] tabular-nums">{passkeys.length}</span>
            </div>
            {passkeys.length === 0 ? (
              <p className="text-[11px] text-[var(--ink-muted)]">No passkeys registered yet.</p>
            ) : (
              <div className="divide-y divide-[var(--hairline)] border border-[var(--hairline)] bg-[var(--stone-1)]">
                {passkeys.map((cred) => (
                  <div key={cred.id} className="px-3 py-2 flex items-center justify-between gap-2">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex items-center gap-1.5 min-w-0">
                        <span className="font-medium text-[var(--ink-primary)] truncate">
                          {cred.name || "Passkey"}
                        </span>
                        {cred.prf_supported && (
                          <span className="font-mono text-[10px] px-1.5 py-0.5 border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)] uppercase shrink-0">
                            PRF
                          </span>
                        )}
                      </div>
                      <div className="font-mono text-[10px] text-[var(--ink-muted)] tabular-nums">
                        {cred.last_used_at
                          ? `Used ${formatRelativeTime(cred.last_used_at)}`
                          : `Added ${formatRelativeTime(cred.created_at)}`}
                      </div>
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0">
                      {confirmDeletePasskeyId === cred.id ? (
                        <>
                          <Button
                            variant="danger"
                            size="sm"
                            loading={deletingPasskeyId === cred.id}
                            onClick={() => void handleDeletePasskey(cred.id)}
                          >
                            Confirm
                          </Button>
                          <Button variant="ghost" size="sm" onClick={() => setConfirmDeletePasskeyId("")}>
                            Keep
                          </Button>
                        </>
                      ) : (
                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={Boolean(deletingPasskeyId)}
                          onClick={() => setConfirmDeletePasskeyId(cred.id)}
                        >
                          <Trash2 className="w-3.5 h-3.5" /> Delete
                        </Button>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      </section>

      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5"><ShieldCheck className="w-3.5 h-3.5" /> Connection &amp; authentication</h4>
        <div className="divide-y divide-[var(--hairline)] border border-[var(--hairline)] bg-[var(--stone-0)] text-xs">
          {infoRows.map(([k, v, title]) => (
            <div key={k} className="px-4 py-2.5 flex items-center justify-between gap-2">
              <span className="text-[var(--ink-secondary)]">{k}</span>
              <span className="font-mono text-[var(--ink-primary)] truncate" title={title}>{v}</span>
            </div>
          ))}
          {auth?.mode === "oidc" && !hasSavedToken ? (
            <div className="p-4 space-y-2.5">
              <button type="button" onClick={() => setTokenOverrideOpen((v) => !v)} className="inline-flex items-center gap-1.5 text-[11px] font-medium text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] transition-colors cursor-pointer">
                {tokenOverrideOpen ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}<span>API token override</span>
              </button>
              {tokenOverrideOpen && <div className="pt-1">{tokenForm}</div>}
            </div>
          ) : (
            <div className="p-4 space-y-2.5">
              <div className="text-[11px] font-medium text-[var(--ink-secondary)]">{hasSavedToken ? "Replace saved API token" : "Save API token in browser"}</div>
              {tokenForm}
            </div>
          )}
          <div className="p-4 flex items-center justify-between gap-2">
            <span className="text-[11px] text-[var(--ink-secondary)]">Clear stored API token and sign out of this browser.</span>
            <Button variant="danger" size="sm" onClick={onSignOut}><LogOut className="w-3.5 h-3.5" /> Sign out</Button>
          </div>
        </div>
      </section>
    </SlideDrawer>
  );
}
