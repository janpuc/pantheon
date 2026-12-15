import React, { useEffect, useState } from "react";
import { Bell, ChevronDown, ChevronRight, LogOut, Moon, Settings, ShieldCheck, Sparkles, Sun } from "lucide-react";
import { apiFetch, AuthInfo, formatApiError, getSavedToken, setSavedToken, StatusResponse, VAPIDInfo } from "./api";
import { Button, SegmentedTabs, shortModelName, SlideDrawer, Switch } from "./ui";

function urlBase64ToUint8Array(base64String: string): Uint8Array<ArrayBuffer> {
  const padding = "=".repeat((4 - (base64String.length % 4)) % 4);
  const base64 = (base64String + padding).replace(/-/g, "+").replace(/_/g, "/");
  const rawData = window.atob(base64);
  const buf = new ArrayBuffer(rawData.length);
  const outputArray = new Uint8Array(buf);
  for (let i = 0; i < rawData.length; ++i) {
    outputArray[i] = rawData.charCodeAt(i);
  }
  return outputArray;
}

interface SettingsDrawerProps {
  open: boolean;
  onClose: () => void;
  dark: boolean;
  onSetDark: (dark: boolean) => void;
  autocompleteEnabled: boolean;
  onSetAutocomplete: (enabled: boolean) => void;
  sseConnected: boolean;
  status: StatusResponse | null;
  auth: AuthInfo | null;
  onSignOut: () => void;
  onTokenSaved: () => void;
  closeOnEscape?: boolean;
}

export function SettingsDrawer({
  open,
  onClose,
  dark,
  onSetDark,
  autocompleteEnabled,
  onSetAutocomplete,
  sseConnected,
  status,
  auth,
  onSignOut,
  onTokenSaved,
  closeOnEscape = true,
}: SettingsDrawerProps) {
  const [vapid, setVapid] = useState<VAPIDInfo | null>(null);
  const [pushSubscribed, setPushSubscribed] = useState(false);
  const [pushBusy, setPushBusy] = useState(false);
  const [notice, setNotice] = useState("");
  const [tokenDraft, setTokenDraft] = useState("");
  const [hasSavedToken, setHasSavedToken] = useState(false);
  const [tokenOverrideOpen, setTokenOverrideOpen] = useState(false);

  async function loadPushState() {
    const vapidRes = await apiFetch<VAPIDInfo>("/api/v1/push/vapid-public-key").catch(() => null);
    setVapid(vapidRes);
    if ("serviceWorker" in navigator && "PushManager" in window) {
      try {
        const reg = await navigator.serviceWorker.ready;
        const sub = await reg.pushManager.getSubscription();
        setPushSubscribed(!!sub);
      } catch {
        setPushSubscribed(false);
      }
    }
  }

  useEffect(() => {
    if (!open) return;
    setNotice("");
    setTokenDraft("");
    setHasSavedToken(Boolean(getSavedToken()));
    setTokenOverrideOpen(false);
    void loadPushState();
  }, [open]);

  async function handleTogglePush() {
    if (!("serviceWorker" in navigator) || !("PushManager" in window)) {
      setNotice("Web Push requires HTTPS and Add to Home Screen on iOS.");
      return;
    }
    setPushBusy(true);
    setNotice("");
    try {
      const reg = await navigator.serviceWorker.ready;
      const existing = await reg.pushManager.getSubscription();
      if (existing) {
        await apiFetch(`/api/v1/push/subscribe?endpoint=${encodeURIComponent(existing.endpoint)}`, {
          method: "DELETE",
        });
        await existing.unsubscribe();
        setPushSubscribed(false);
        setNotice("Disabled Web Push on this device.");
      } else {
        if (!vapid?.public_key) {
          setNotice("Push notifications are not enabled on this server.");
          return;
        }
        const perm = await Notification.requestPermission();
        if (perm !== "granted") {
          setNotice("Notification permission was not granted.");
          return;
        }
        const sub = await reg.pushManager.subscribe({
          userVisibleOnly: true,
          applicationServerKey: urlBase64ToUint8Array(vapid.public_key),
        });
        await apiFetch("/api/v1/push/subscribe", {
          method: "POST",
          body: JSON.stringify(sub.toJSON()),
        });
        setPushSubscribed(true);
        setNotice("Enabled Web Push for this device.");
      }
      await loadPushState();
    } catch (err) {
      setNotice(`Web Push error: ${formatApiError(err).message}`);
    } finally {
      setPushBusy(false);
    }
  }

  async function handleTestPush() {
    setPushBusy(true);
    setNotice("");
    try {
      await apiFetch("/api/v1/push/test", { method: "POST", body: JSON.stringify({}) });
      setNotice("Sent test notification.");
    } catch (err) {
      setNotice(`Test notification failed: ${formatApiError(err).message}`);
    } finally {
      setPushBusy(false);
    }
  }

  function handleSaveToken(e: React.FormEvent) {
    e.preventDefault();
    if (!tokenDraft.trim()) return;
    setSavedToken(tokenDraft.trim());
    setTokenDraft("");
    setHasSavedToken(true);
    setNotice("Updated API token.");
    onTokenSaved();
  }

  return (
    <SlideDrawer
      open={open}
      onClose={onClose}
      closeOnEscape={closeOnEscape}
      title={
        <>
          <Settings className="w-4 h-4 text-[var(--oculus)]" />
          <span>Settings</span>
        </>
      }
    >
      {notice && (
        <div className="border-l-2 border-[var(--oculus)] bg-[var(--stone-0)] px-3 py-2 text-xs font-mono text-[var(--oculus)]">
          {notice}
        </div>
      )}

      {/* Composer */}
      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5">
          <Sparkles className="w-3.5 h-3.5" /> Composer
        </h4>
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-4 flex items-center justify-between gap-4">
          <div className="space-y-1">
            <div className="text-xs font-medium text-[var(--ink-primary)]">Inline autocomplete</div>
            <p className="text-[11px] text-[var(--ink-secondary)]">
              Show muted ghost-text completions powered by your configured micro-task model.
            </p>
          </div>
          <Switch
            checked={autocompleteEnabled}
            onChange={onSetAutocomplete}
            size="md"
            ariaLabel="Inline autocomplete"
          />
        </div>
      </section>

      {/* Appearance */}
      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">Appearance</h4>
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-4 flex items-center justify-between gap-4">
          <div className="space-y-1">
            <div className="text-xs font-medium text-[var(--ink-primary)]">Color theme</div>
            <p className="text-[11px] text-[var(--ink-secondary)]">
              Basalt dark obsidian or architectural stone light surface.
            </p>
          </div>
          <SegmentedTabs
            value={dark ? "dark" : "light"}
            onChange={(val) => onSetDark(val === "dark")}
            options={[
              { value: "dark", label: "Dark", icon: <Moon className="w-3 h-3" /> },
              { value: "light", label: "Light", icon: <Sun className="w-3 h-3" /> },
            ]}
            ariaLabel="Color theme"
          />
        </div>
      </section>

      {/* Notifications */}
      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5">
          <Bell className="w-3.5 h-3.5" /> Web Push notifications
        </h4>
        <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-4 space-y-3 text-xs">
          <div className="flex items-center justify-between gap-2">
            <span className="font-medium text-[var(--ink-primary)]">
              {pushSubscribed ? "Subscribed on this device" : "Human Gate alerts"}
            </span>
            {vapid && vapid.subscriptions > 0 && (
              <span className="font-mono text-[10px] px-1.5 py-0.5 rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--ink-secondary)]">
                {vapid.subscriptions} device{vapid.subscriptions === 1 ? "" : "s"}
              </span>
            )}
          </div>
          <p className="text-[11px] text-[var(--ink-secondary)] leading-relaxed">
            Receive native alerts only when a verified build or Inbox decision is waiting for you.
          </p>
          <div className="flex items-center gap-2">
            <Button
              variant={pushSubscribed ? "secondary" : "primary"}
              size="sm"
              loading={pushBusy}
              onClick={() => void handleTogglePush()}
            >
              {pushSubscribed ? "Disable Push" : "Enable Push"}
            </Button>
            {vapid && vapid.subscriptions > 0 && (
              <Button variant="secondary" size="sm" disabled={pushBusy} onClick={() => void handleTestPush()}>
                Test Push
              </Button>
            )}
          </div>
        </div>
      </section>

      {/* Connection & Auth */}
      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--ink-secondary)] flex items-center gap-1.5">
          <ShieldCheck className="w-3.5 h-3.5" /> Connection &amp; authentication
        </h4>
        <div className="divide-y divide-[var(--hairline)] border border-[var(--hairline)] bg-[var(--stone-0)] text-xs">
          <div className="px-4 py-2.5 flex items-center justify-between gap-2">
            <span className="text-[var(--ink-secondary)]">Live stream</span>
            <span className="font-mono text-[var(--ink-primary)]">
              {sseConnected ? "connected" : "reconnecting"}
            </span>
          </div>
          {status?.version && (
            <div className="px-4 py-2.5 flex items-center justify-between gap-2">
              <span className="text-[var(--ink-secondary)]">Server</span>
              <span className="font-mono text-[var(--ink-primary)]">
                {status.version}
                {status.namespace ? ` / ns/${status.namespace}` : ""}
              </span>
            </div>
          )}
          {status?.foreground_model && (
            <div className="px-4 py-2.5 flex items-center justify-between gap-2">
              <span className="text-[var(--ink-secondary)]">Foreground voice</span>
              <span className="font-mono text-[var(--ink-primary)] truncate" title={status.foreground_model}>
                {shortModelName(status.foreground_model)}
              </span>
            </div>
          )}
          {auth && (
            <div className="px-4 py-2.5 flex items-center justify-between gap-2">
              <span className="text-[var(--ink-secondary)]">Session</span>
              <span className="font-mono text-[var(--ink-primary)] truncate">
                {auth.identity?.email || auth.identity?.name || auth.mode}
              </span>
            </div>
          )}
          {auth?.mode === "oidc" && !hasSavedToken ? (
            <div className="p-4 space-y-2.5">
              <button
                type="button"
                onClick={() => setTokenOverrideOpen((v) => !v)}
                className="inline-flex items-center gap-1.5 text-[11px] font-medium text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] transition-colors cursor-pointer"
              >
                {tokenOverrideOpen ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}
                <span>API token override</span>
              </button>
              {tokenOverrideOpen && (
                <form onSubmit={handleSaveToken} className="space-y-2 pt-1">
                  <div className="flex gap-2">
                    <input
                      type="password"
                      value={tokenDraft}
                      onChange={(e) => setTokenDraft(e.target.value)}
                      placeholder="Paste bearer token"
                      className="flex-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2.5 py-1.5 text-xs focus:outline-none focus:border-[var(--oculus)]"
                    />
                    <Button type="submit" variant="secondary" size="sm" disabled={!tokenDraft.trim()}>
                      Save
                    </Button>
                  </div>
                </form>
              )}
            </div>
          ) : (
            <form onSubmit={handleSaveToken} className="p-4 space-y-2.5">
              <div className="text-[11px] font-medium text-[var(--ink-secondary)]">
                {hasSavedToken ? "Replace saved API token" : "Save API token in browser"}
              </div>
              <div className="flex gap-2">
                <input
                  type="password"
                  value={tokenDraft}
                  onChange={(e) => setTokenDraft(e.target.value)}
                  placeholder="Paste bearer token"
                  className="flex-1 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2.5 py-1.5 text-xs focus:outline-none focus:border-[var(--oculus)]"
                />
                <Button type="submit" variant="secondary" size="sm" disabled={!tokenDraft.trim()}>
                  Save
                </Button>
              </div>
            </form>
          )}
          <div className="p-4 flex items-center justify-between gap-2">
            <span className="text-[11px] text-[var(--ink-secondary)]">
              Clear stored API token and sign out of this browser.
            </span>
            <Button variant="danger" size="sm" onClick={onSignOut}>
              <LogOut className="w-3.5 h-3.5" /> Sign out
            </Button>
          </div>
        </div>
      </section>
    </SlideDrawer>
  );
}
