import { useEffect, useRef, useState } from 'react';
import {
  getPushConfig,
  sendTestPush,
  subscribeWebPush,
  unsubscribeWebPush,
} from '../lib/api';
import { IconBell, IconCheck, IconClose, IconCopy } from './Icons';

interface PushNotificationsDialogProps {
  open: boolean;
  onClose: () => void;
  onSubscriptionChange: (subscribed: boolean) => void;
}

function urlBase64ToUint8Array(base64String: string): Uint8Array {
  const padding = '='.repeat((4 - (base64String.length % 4)) % 4);
  const base64 = (base64String + padding).replace(/-/g, '+').replace(/_/g, '/');
  const rawData = window.atob(base64);
  const outputArray = new Uint8Array(rawData.length);
  for (let i = 0; i < rawData.length; i += 1) {
    outputArray[i] = rawData.charCodeAt(i);
  }
  return outputArray;
}

export function PushNotificationsDialog({
  open,
  onClose,
  onSubscriptionChange,
}: PushNotificationsDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [busy, setBusy] = useState(false);
  const [testing, setTesting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [subCount, setSubCount] = useState<number>(0);
  const [isSubscribed, setIsSubscribed] = useState(false);
  const [copiedCmd, setCopiedCmd] = useState(false);

  const isSecure = typeof window !== 'undefined' && window.isSecureContext;
  const pushSupported =
    typeof window !== 'undefined' &&
    isSecure &&
    'serviceWorker' in navigator &&
    'PushManager' in window &&
    'Notification' in window;

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    if (open) {
      if (!el.open) el.showModal();
      setError(null);
      setNotice(null);
      void (async () => {
        try {
          const cfg = await getPushConfig();
          setSubCount(cfg.subscriptionCount);
          if (pushSupported) {
            const reg = await navigator.serviceWorker.getRegistration('/sw.js');
            const existing = reg ? await reg.pushManager.getSubscription() : null;
            const active = Boolean(existing);
            setIsSubscribed(active);
            onSubscriptionChange(active);
          }
        } catch (err) {
          setError(err instanceof Error ? err.message : 'Unable to load push configuration.');
        }
      })();
    } else if (el.open) {
      el.close();
    }
  }, [open, pushSupported, onSubscriptionChange]);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    let pressedOutside = false;
    const isOutside = (e: PointerEvent) => {
      const r = el.getBoundingClientRect();
      return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
    };
    const onPointerDown = (e: PointerEvent) => {
      pressedOutside = isOutside(e);
    };
    const onPointerUp = (e: PointerEvent) => {
      if (pressedOutside && isOutside(e)) el.close();
    };
    const handleClose = () => onClose();

    el.addEventListener('pointerdown', onPointerDown);
    el.addEventListener('pointerup', onPointerUp);
    el.addEventListener('close', handleClose);
    return () => {
      el.removeEventListener('pointerdown', onPointerDown);
      el.removeEventListener('pointerup', onPointerUp);
      el.removeEventListener('close', handleClose);
    };
  }, [onClose]);

  async function handleEnable() {
    if (!pushSupported || busy) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const permission = await Notification.requestPermission();
      if (permission !== 'granted') {
        throw new Error('Notification permission was not granted.');
      }
      const cfg = await getPushConfig();
      const reg = await navigator.serviceWorker.register('/sw.js');
      await navigator.serviceWorker.ready;
      const existing = await reg.pushManager.getSubscription();
      const applicationServerKey = urlBase64ToUint8Array(cfg.publicKey) as unknown as BufferSource;
      const subscription =
        existing ??
        (await reg.pushManager.subscribe({
          userVisibleOnly: true,
          applicationServerKey,
        }));
      const res = await subscribeWebPush(subscription.toJSON());
      setSubCount(res.subscriptionCount);
      setIsSubscribed(true);
      onSubscriptionChange(true);
      setNotice('Web Push enabled for this browser.');
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to enable Web Push.');
    } finally {
      setBusy(false);
    }
  }

  async function handleDisable() {
    if (!pushSupported || busy) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const reg = await navigator.serviceWorker.getRegistration('/sw.js');
      const existing = reg ? await reg.pushManager.getSubscription() : null;
      if (existing) {
        const res = await unsubscribeWebPush(existing.endpoint);
        setSubCount(res.subscriptionCount);
        await existing.unsubscribe();
      }
      setIsSubscribed(false);
      onSubscriptionChange(false);
      setNotice('Web Push disabled on this device.');
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to unsubscribe.');
    } finally {
      setBusy(false);
    }
  }

  async function handleSendTest() {
    if (testing) return;
    setTesting(true);
    setError(null);
    setNotice(null);
    try {
      const res = await sendTestPush();
      if (res.sent > 0) {
        setNotice(
          res.failed > 0
            ? `Test push delivered to ${res.sent} device(s) (${res.failed} failed).`
            : `Test push delivered to ${res.sent} device(s).`,
        );
      } else if (res.failed > 0) {
        setError(`Push delivery failed: ${res.errors?.[0] || 'Push service rejected request.'}`);
      } else if (res.removed && res.removed > 0) {
        setSubCount((prev) => Math.max(0, prev - res.removed!));
        setIsSubscribed(false);
        onSubscriptionChange(false);
        setError('Stored subscription expired and was removed. Tap Enable Push Notifications again.');
      } else {
        setNotice('No subscribed devices found yet. Enable push on at least one device first.');
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to send test notification.');
    } finally {
      setTesting(false);
    }
  }

  const publicDashboardUrl = typeof window !== 'undefined' ? window.location.origin : '';

  async function handleCopyUrl() {
    try {
      await navigator.clipboard.writeText(publicDashboardUrl);
      setCopiedCmd(true);
      setTimeout(() => setCopiedCmd(false), 1600);
    } catch {
      // ignore
    }
  }

  return (
    <dialog ref={dialogRef} closedby="any" aria-labelledby="push-dialog-title" className="ops-dialog">
      <div className="p-6 space-y-4">
        <header className="flex items-start justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <span className="inline-flex size-8 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0]">
              <IconBell className="size-4" />
            </span>
            <div>
              <h2 id="push-dialog-title" className="text-base font-semibold text-[#f7f8f8]">
                Push Notifications
              </h2>
              <p className="font-mono text-xs text-[#8a8f98] tabular-nums">
                {subCount} active device{subCount === 1 ? '' : 's'}
              </p>
            </div>
          </div>

          <button
            type="button"
            autoFocus
            onClick={() => dialogRef.current?.close()}
            aria-label="Close notifications dialog"
            title="Close"
            className="inline-flex size-9 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconClose className="size-4" />
          </button>
        </header>

        <p className="text-xs leading-relaxed text-[#d0d6e0]">
          OpsDeck monitors your infrastructure in the background and sends browser push alerts for
          device offline events, low disk thresholds, Docker alerts, GitHub updates, and enabled integrations.
        </p>

        {!isSecure ? (
          <div className="rounded-lg border border-[#f0bf00]/40 bg-[#141516] p-3.5 space-y-2.5">
            <p className="text-xs font-medium text-[#f7f8f8]">Open over HTTPS for mobile Web Push</p>
            <p className="text-xs text-[#8a8f98]">
              Browsers disable Push API on plain <code className="font-mono text-[#d0d6e0]">http://</code> origins.
              Open OpsDeck via an HTTPS URL (such as your reverse proxy or Cloudflare Tunnel) to enable Web Push.
            </p>
            {publicDashboardUrl && (
              <div className="flex items-center justify-between gap-2 rounded border border-[#23252a] bg-[#08090a] px-2.5 py-2">
                <span className="font-mono text-xs text-[#d0d6e0] truncate">{publicDashboardUrl}</span>
                <button
                  type="button"
                  onClick={() => void handleCopyUrl()}
                  aria-label="Copy current dashboard URL"
                  title="Copy URL"
                  className="inline-flex size-8 shrink-0 items-center justify-center rounded border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f]"
                >
                  {copiedCmd ? <IconCheck className="size-3.5 text-[#27a644]" /> : <IconCopy className="size-3.5" />}
                </button>
              </div>
            )}
          </div>
        ) : !pushSupported ? (
          <div className="rounded-lg border border-[#23252a] bg-[#141516] p-3.5 text-xs text-[#d0d6e0]">
            This browser does not support Web Push notifications. On iPhone/iPad, add OpsDeck to your
            Home Screen first (Safari Share menu).
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2.5">
            {isSubscribed ? (
              <button
                type="button"
                disabled={busy}
                onClick={() => void handleDisable()}
                className="tap-target rounded-full border border-[#34343a] bg-[#141516] px-4 py-2 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
              >
                {busy ? 'Updating...' : 'Disable on This Device'}
              </button>
            ) : (
              <button
                type="button"
                disabled={busy}
                onClick={() => void handleEnable()}
                className="btn-primary text-xs"
              >
                {busy ? 'Enabling...' : 'Enable Push Notifications'}
              </button>
            )}

            <button
              type="button"
              disabled={testing || subCount === 0}
              onClick={() => void handleSendTest()}
              className="tap-target rounded-full border border-[#23252a] bg-[#141516] px-4 py-2 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f]"
            >
              {testing ? 'Sending...' : 'Send Test Push'}
            </button>
          </div>
        )}

        {error && (
          <div role="alert" className="rounded-md border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2 text-xs text-[#f7f8f8]">
            {error}
          </div>
        )}

        {notice && (
          <div role="status" className="rounded-md border border-[#27a644]/40 bg-[#27a644]/10 px-3 py-2 text-xs text-[#f7f8f8]">
            {notice}
          </div>
        )}
      </div>
    </dialog>
  );
}
