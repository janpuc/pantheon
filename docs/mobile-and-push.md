# Mobile PWA and Web Push

Pantheon embeds a responsive progressive web app directly inside `pantheond` with zero separate frontend deployment. On iOS and Android, it installs onto your Home Screen as a full-screen standalone app with native RFC 8291 Web Push notifications for completed builds and for changes that need you.

## Installing on iOS Home Screen

Safari on iOS 16.4+ supports full standalone PWA installation and native Web Push notifications once added to the Home Screen:

1. Open your Pantheon HTTPS URL (for example `https://pantheon.example.com`) in Safari on iPhone or iPad.
2. Sign in with your bearer token or OIDC provider.
3. Tap the **Share** button in Safari's toolbar and select **Add to Home Screen**.
4. Launch Pantheon from the new Home Screen icon (it opens edge-to-edge without browser chrome, honoring iOS safe-area insets automatically).
5. Open the menu (`≡`) and pick **Settings**, then **Enable Push** and approve the iOS notification prompt.

> **Important for iOS Web Push**: Apple requires the app to be launched from the Home Screen icon over valid HTTPS before `Notification.requestPermission()` and `PushManager.subscribe()` become available.

---

## Server Configuration for RFC 8291 Web Push

Pantheon requires zero third-party notification relays (no Firebase, no APNs developer certificate renewal, no Pushover account needed). It speaks standard RFC 8291 Web Push directly to Apple, Mozilla, and Google push endpoints using elliptic-curve VAPID keys.

### Auto-Generated Persistent VAPID Keys

In `values.yaml`, configure only two fields:

```yaml
notifications:
  publicUrl: https://pantheon.example.com
  webPush:
    subject: https://pantheon.example.com
```

On first boot, `pantheond` checks `PANTHEON_VAPID_PUBLIC_KEY` and `PANTHEON_VAPID_PRIVATE_KEY`. If unset, it automatically generates a P-256 VAPID keypair and stores it durably in the database (`pantheon_meta` table) so keys survive pod restarts and upgrades without invalidating subscribed phones.

Verify Web Push status from your terminal:

```bash
pantheon doctor
```

Look for:

```text
  [  OK] web-push       enabled=true devices=1
```

You can send a live test notification directly from the **Settings** drawer (**Send test**) or via API:

```bash
pantheon api notifications test
```

### Optional Pushover Fallback

If you also want Pushover delivery alongside Web Push, enable `notifications.pushover` in `values.yaml` with `tokenSecretRef` and `userSecretRef`.

---

## Mobile Navigation and Controls

The mobile layout is built around thumb-reachable controls and progressive disclosure so small screens stay calm and fast.

### One Pane

- **Stream** is the only surface: your conversation with live streaming, the Action Rail, file and camera attachments, the `?` side question button and the composer. Switch Spaces with the picker in the header.
- **Run cards**: work you ask for shows up in the conversation as a card. It says what happens now in plain words, lists every agent that joined, and ends with `Delivered #13, +117 -18, verified` or one sentence on why it could not finish. Tap a card to unfold the checks, the diff and the steps. A delivered card has an **Undo** button for as long as the change can be undone. In a Space set to review delivery a ready card has **Deliver** instead.
- **History** opens the change history over the Stream. A counter shows how many changes wait. Fork, freeze, export, restore and abandon live there. Close it with the `×` button or `Esc`.

The Spaces list, the Brain, Compare, Quotas, Settings and Shortcuts live in the menu sheet (`≡`). They open over the Stream too.

### Top Bar Quick Actions

- **Model chip**: tap to switch foreground models quickly via the Command Picker.
- **`+` button**: capture an idea and optionally start a build.
- **Menu (`≡`)**: opens the tools sheet (Spaces, Brain, Compare, Policy, Quotas, Settings, Shortcuts).

### Settings Drawer

All personal device preferences live in one consolidated **Settings** drawer rather than cluttering navigation:

- **Inline autocomplete**: toggle local ghost-text suggestions on or off per device.
- **Appearance**: switch between `Dark` and `Light` themes.
- **Notifications**: enable or disable Web Push on this device, inspect subscription status, and trigger a test notification.
- **Connection and Authentication**: view live SSE connectivity, update your API token, or sign out cleanly.

---

## Touch Ergonomics and Reviewing from Your Phone

### Accepting Inline Ghost-Text on Touchscreens

Mobile keyboards lack `Tab` and `Right Arrow` keys. Whenever a ghost-text suggestion is ready in the mobile Stream composer, Pantheon displays a compact `→` acceptance chip inside the input bar:

- Tap `→` to accept the full suggestion without dismissing the iOS keyboard.
- Continue typing to refine or replace the suggestion naturally.

### Reviewing a Decision and Live Previews on Mobile

When a background build completes overnight, tapping the iOS push notification opens Pantheon directly on the change that needs you in the change history:

1. Read the question of the decision and the cause of every failed attempt.
2. Check the deterministic sensor pass badges (`go test`, `npm build`, `helm lint`) on the change.
3. Tap any modified filename or **Inspect** to open the full syntax-colored unified diff inside a slide-up drawer.
4. If the worker produced a frontend or HTML preview, tap **Preview** to open the authenticated `/preview/{run_id}/` view right on your phone.
5. Answer the decision on the change itself: **Approve**, **Retry** or **Decline**. Land is offered once the change is ready, never while it waits for your decision.

Times in the change history and in the notifications are shown in the time zone of your device.

---

## Notification Events Delivered to Mobile

Pantheon sends high-signal push notifications strictly for actionable events and never spams routine chat turns or healthy background checks:

| Event | Notification Title | Click Action |
| --- | --- | --- |
| Build ready for review | `Ready for review: <space>` | Opens the change history focused on the change |
| Build blocked by a decision | `Needs you: <space>` | Opens the change that needs you |
| Wake condition fired | `Watch triggered: <space>` | Opens the woken Space in the change history |
| Best-of-2 race finished | `Race complete: <space>` | Opens the winning verified change |
| Manual test push | `Pantheon Web Push active` | Confirms end-to-end delivery |

## Verifying Push Subscriptions via API

Inspect registered devices or send a test push from your terminal:

```bash
# Check VAPID public key and Web Push enabled status
pantheon api notifications vapid

# Send a test notification to all registered devices
pantheon api notifications test
```

## Offline and Poor-Connectivity Behavior

Mobile networks drop frequently while commuting or switching between Wi-Fi and mobile data:

- **Automatic SSE reconnect**: when the app returns to the foreground on iOS, it immediately reconnects `GET /api/v1/events` and reconciles changes, running Step Rails, and Stream history via `GET /api/v1/status`.
- **Safe retries on form submits**: bearer tokens and OIDC cookies persist across app restarts, and active worker runs continue uninterrupted on your cluster even if your phone goes completely offline.
- **No accidental zooming**: composer inputs and drawer fields use `16px` font sizing on mobile viewports so Safari never auto-zooms when focusing an input.
