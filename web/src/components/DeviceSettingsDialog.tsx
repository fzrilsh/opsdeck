import { useEffect, useRef, useState, type FormEvent } from 'react';
import {
  deleteDevice,
  revokeDeviceToken,
  rotateDeviceToken,
  updateDevice,
} from '../lib/api';
import { deviceHasToken, formatKindLabel, formatOsLabel } from '../lib/format';
import type { ManagedDevice, RotateDeviceTokenResponse } from '../lib/types';
import { IconCheck, IconClose, IconCopy, IconKey, IconSettings, IconTrash } from './Icons';
import { StatusBadge } from './StatusBadge';

interface DeviceSettingsDialogProps {
  device: ManagedDevice | null;
  hubDeviceId?: string;
  onClose: () => void;
  onUpdated: () => void;
  onDeleted: (deletedId: string) => void;
}

export function DeviceSettingsDialog({
  device,
  hubDeviceId,
  onClose,
  onUpdated,
  onDeleted,
}: DeviceSettingsDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);

  const [name, setName] = useState('');
  const [alertOffline, setAlertOffline] = useState(false);
  const [diskThresholdGb, setDiskThresholdGb] = useState('5');
  const [enabled, setEnabled] = useState(true);

  const [saving, setSaving] = useState(false);
  const [tokenBusy, setTokenBusy] = useState(false);
  const [confirmRevoke, setConfirmRevoke] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [deleting, setDeleting] = useState(false);

  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [rotated, setRotated] = useState<RotateDeviceTokenResponse | null>(null);
  const [copiedRotate, setCopiedRotate] = useState(false);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    if (device) {
      setName(device.name);
      setAlertOffline(device.alertOffline);
      setDiskThresholdGb(String(device.diskThresholdGb ?? 5));
      setEnabled(device.enabled);
      setError(null);
      setNotice(null);
      setRotated(null);
      setConfirmRevoke(false);
      setConfirmDelete(false);
      setCopiedRotate(false);
      if (!el.open) el.showModal();
    } else if (el.open) {
      el.close();
    }
  }, [device]);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    let pressedOutside = false;
    const isOutside = (e: PointerEvent) => {
      if (e.target !== el) return false;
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

  const isLocalHub = Boolean(
    device && (device.transport === 'local' || (hubDeviceId && device.id === hubDeviceId)),
  );
  const hasDedicatedToken = device ? deviceHasToken(device) : false;

  async function handleSave(e: FormEvent) {
    e.preventDefault();
    if (!device || saving) return;

    const trimmedName = name.trim();
    if (!trimmedName) {
      setError('Device name cannot be empty.');
      return;
    }
    const parsedDisk = Number.parseFloat(diskThresholdGb);
    if (!Number.isFinite(parsedDisk) || parsedDisk < 0) {
      setError('Disk threshold must be 0 or greater.');
      return;
    }

    setSaving(true);
    setError(null);
    setNotice(null);
    try {
      await updateDevice(device.id, {
        name: trimmedName,
        alertOffline,
        diskThresholdGb: parsedDisk,
        enabled,
      });
      setNotice('Device settings saved.');
      onUpdated();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to save device settings.');
    } finally {
      setSaving(false);
    }
  }

  async function handleRotateToken() {
    if (!device || tokenBusy) return;
    setTokenBusy(true);
    setError(null);
    setNotice(null);
    setConfirmRevoke(false);
    try {
      const res = await rotateDeviceToken(device.id);
      setRotated(res);
      setNotice('New device token generated. Copy the updated command or token below.');
      onUpdated();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to rotate device token.');
    } finally {
      setTokenBusy(false);
    }
  }

  async function handleRevokeToken() {
    if (!device || tokenBusy) return;
    setTokenBusy(true);
    setError(null);
    setNotice(null);
    try {
      await revokeDeviceToken(device.id);
      setConfirmRevoke(false);
      setRotated(null);
      setNotice('Device token revoked. Active agent sessions were disconnected.');
      onUpdated();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to revoke device token.');
    } finally {
      setTokenBusy(false);
    }
  }

  async function handleDelete() {
    if (!device || isLocalHub || deleting) return;
    setDeleting(true);
    setError(null);
    try {
      await deleteDevice(device.id);
      const deletedId = device.id;
      dialogRef.current?.close();
      onDeleted(deletedId);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to delete device.');
    } finally {
      setDeleting(false);
    }
  }

  const rotatedSnippet = rotated
    ? device?.os === 'windows'
      ? rotated.install?.windowsPowershell || rotated.token || rotated.enrollmentToken || ''
      : rotated.install?.unixShell || rotated.token || rotated.enrollmentToken || ''
    : '';

  async function handleCopyRotated() {
    if (!rotatedSnippet) return;
    try {
      await navigator.clipboard.writeText(rotatedSnippet);
      setCopiedRotate(true);
      window.setTimeout(() => setCopiedRotate(false), 1800);
    } catch {
      // ignore clipboard errors
    }
  }

  return (
    <dialog
      ref={dialogRef}
      {...({ closedby: 'any' } as Record<string, string>)}
      aria-labelledby="device-settings-title"
      className="ops-dialog-wide max-w-[min(94vw,580px)]"
    >
      {device && (
        <div className="flex flex-col max-h-[86dvh]">
          <header className="flex items-start justify-between gap-3 border-b border-[#23252a] px-5 py-4">
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0]">
                <IconSettings className="size-4" />
              </span>
              <div className="min-w-0">
                <h2 id="device-settings-title" className="text-base font-semibold text-[#f7f8f8] truncate">
                  {device.name} Settings
                </h2>
                <p className="font-mono text-xs text-[#8a8f98] truncate">
                  {device.id} · {formatKindLabel(device.kind)} · {formatOsLabel(device.os)}
                  {isLocalHub ? ' · Hub' : ''}
                </p>
              </div>
            </div>

            <button
              type="button"
              onClick={() => dialogRef.current?.close()}
              aria-label="Close device settings"
              className="inline-flex size-10 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              <IconClose className="size-4" />
            </button>
          </header>

          <div className="flex-1 overflow-y-auto p-5 space-y-5">
            {error && (
              <div
                role="alert"
                className="rounded-md border border-[#eb5757]/40 bg-[#eb5757]/10 px-3.5 py-2.5 text-xs text-[#f7f8f8]"
              >
                {error}
              </div>
            )}

            {notice && (
              <div
                role="status"
                className="rounded-md border border-[#27a644]/40 bg-[#27a644]/10 px-3.5 py-2.5 text-xs text-[#d0d6e0]"
              >
                {notice}
              </div>
            )}

            <form onSubmit={(e) => void handleSave(e)} className="space-y-4">
              <div>
                <label htmlFor="dev-cfg-name" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                  Display Name
                </label>
                <input
                  id="dev-cfg-name"
                  type="text"
                  required
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-base sm:text-sm text-[#f7f8f8]"
                />
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div>
                  <label htmlFor="dev-cfg-disk" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                    Low Disk Alert Threshold (GB)
                  </label>
                  <input
                    id="dev-cfg-disk"
                    type="number"
                    min={0}
                    step={0.5}
                    value={diskThresholdGb}
                    onChange={(e) => setDiskThresholdGb(e.target.value)}
                    className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-base sm:text-sm font-mono text-[#f7f8f8] tabular-nums"
                  />
                  <p className="mt-1 text-[11px] text-[#8a8f98]">0 disables low-disk alerts for this device.</p>
                </div>

                <div className="space-y-2.5 pt-1">
                  <label className="flex items-center gap-2.5 text-xs text-[#f7f8f8] cursor-pointer">
                    <input
                      type="checkbox"
                      checked={alertOffline}
                      onChange={(e) => setAlertOffline(e.target.checked)}
                      className="size-4 accent-[#5e6ad2]"
                    />
                    <span>Alert when offline</span>
                  </label>
                  <label className="flex items-center gap-2.5 text-xs text-[#f7f8f8] cursor-pointer">
                    <input
                      type="checkbox"
                      checked={enabled}
                      disabled={isLocalHub}
                      onChange={(e) => setEnabled(e.target.checked)}
                      className="size-4 accent-[#5e6ad2] disabled:opacity-50"
                    />
                    <span>Device enabled</span>
                  </label>
                </div>
              </div>

              <div className="flex justify-end">
                <button type="submit" disabled={saving} className="btn-primary text-xs">
                  {saving ? 'Saving...' : 'Save Settings'}
                </button>
              </div>
            </form>

            {/* Security & Token Lifecycle */}
            <section className="border-t border-[#23252a] pt-4 space-y-3" aria-label="Device security">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <IconKey className="size-4 text-[#8a8f98]" />
                  <h3 className="text-sm font-semibold text-[#f7f8f8]">Authentication</h3>
                </div>
                {isLocalHub ? (
                  <StatusBadge label="Local Hub" tone="blue" />
                ) : (
                  <StatusBadge
                    label={
                      hasDedicatedToken
                        ? 'Dedicated Token'
                        : device.legacySecretAllowed
                          ? 'Legacy Shared Secret'
                          : 'No Active Token'
                    }
                    tone={hasDedicatedToken ? 'green' : device.legacySecretAllowed ? 'yellow' : 'red'}
                  />
                )}
              </div>

              {isLocalHub ? (
                <p className="text-xs text-[#8a8f98]">
                  This device runs the OpsDeck hub locally and does not use a WebSocket agent token.
                </p>
              ) : (
                <div className="space-y-3">
                  <p className="text-xs text-[#8a8f98]">
                    {hasDedicatedToken
                      ? 'This agent authenticates with its own scoped token.'
                      : device.legacySecretAllowed
                        ? 'This device still allows the legacy shared secret. Rotate token to issue an isolated credential.'
                        : 'No active token is stored. Rotate token to generate a new enrollment command.'}
                  </p>

                  <div className="flex flex-wrap items-center gap-2">
                    <button
                      type="button"
                      disabled={tokenBusy}
                      onClick={() => void handleRotateToken()}
                      className="tap-target rounded-md border border-[#34343a] bg-[#141516] px-3.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f] disabled:opacity-50"
                    >
                      {tokenBusy ? 'Working...' : 'Rotate Token'}
                    </button>

                    {!confirmRevoke ? (
                      <button
                        type="button"
                        disabled={tokenBusy}
                        onClick={() => setConfirmRevoke(true)}
                        className="tap-target rounded-md border border-[#eb5757]/50 bg-[#141516] px-3.5 text-xs font-medium text-[#eb5757] hover:bg-[#eb5757]/10 disabled:opacity-50"
                      >
                        Revoke Token
                      </button>
                    ) : (
                      <div className="flex items-center gap-2">
                        <button
                          type="button"
                          disabled={tokenBusy}
                          onClick={() => void handleRevokeToken()}
                          className="tap-target rounded-md bg-[#eb5757] px-3.5 text-xs font-medium text-white hover:bg-[#f06b6b] disabled:opacity-50"
                        >
                          Confirm Revoke &amp; Disconnect
                        </button>
                        <button
                          type="button"
                          disabled={tokenBusy}
                          onClick={() => setConfirmRevoke(false)}
                          className="tap-target rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs text-[#d0d6e0]"
                        >
                          Cancel
                        </button>
                      </div>
                    )}
                  </div>

                  {rotated && rotatedSnippet && (
                    <div className="space-y-2 rounded-lg border border-[#23252a] bg-[#141516] p-3">
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-xs font-medium text-[#f7f8f8]">Updated Re-enrollment Command / Token</span>
                        <button
                          type="button"
                          onClick={() => void handleCopyRotated()}
                          className="inline-flex min-h-[34px] items-center gap-1.5 rounded border border-[#23252a] bg-[#08090a] px-2.5 text-xs text-[#d0d6e0] hover:text-[#f7f8f8]"
                        >
                          {copiedRotate ? (
                            <IconCheck className="size-3.5 text-[#27a644]" />
                          ) : (
                            <IconCopy className="size-3.5" />
                          )}
                          <span>{copiedRotate ? 'Copied' : 'Copy'}</span>
                        </button>
                      </div>
                      <pre className="rounded border border-[#23252a] bg-[#08090a] p-2.5 font-mono text-[11px] text-[#f7f8f8] whitespace-pre-wrap break-all select-all">
                        {rotatedSnippet}
                      </pre>
                    </div>
                  )}
                </div>
              )}
            </section>

            {/* Danger Zone */}
            {!isLocalHub && (
              <section className="border-t border-[#23252a] pt-4 space-y-2.5" aria-label="Delete device">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div>
                    <h3 className="text-sm font-semibold text-[#f7f8f8]">Remove Device</h3>
                    <p className="text-xs text-[#8a8f98]">
                      Deletes this device record and revokes its tokens.
                    </p>
                  </div>

                  {!confirmDelete ? (
                    <button
                      type="button"
                      onClick={() => setConfirmDelete(true)}
                      className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#eb5757]/50 bg-[#141516] px-3.5 text-xs font-medium text-[#eb5757] hover:bg-[#eb5757]/10"
                    >
                      <IconTrash className="size-3.5" />
                      <span>Delete Device</span>
                    </button>
                  ) : (
                    <div className="flex items-center gap-2">
                      <button
                        type="button"
                        disabled={deleting}
                        onClick={() => void handleDelete()}
                        className="tap-target rounded-md bg-[#eb5757] px-3.5 text-xs font-medium text-white hover:bg-[#f06b6b] disabled:opacity-50"
                      >
                        {deleting ? 'Deleting...' : 'Confirm Delete'}
                      </button>
                      <button
                        type="button"
                        disabled={deleting}
                        onClick={() => setConfirmDelete(false)}
                        className="tap-target rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs text-[#d0d6e0]"
                      >
                        Cancel
                      </button>
                    </div>
                  )}
                </div>
              </section>
            )}
          </div>
        </div>
      )}
    </dialog>
  );
}
