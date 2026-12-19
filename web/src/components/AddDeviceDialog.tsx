import { useEffect, useRef, useState, type FormEvent } from 'react';
import { createDevice } from '../lib/api';
import { formatOsLabel } from '../lib/format';
import type { CreateDeviceResponse, DeviceKind } from '../lib/types';
import { IconCheck, IconClose, IconCopy, IconPlus } from './Icons';

interface AddDeviceDialogProps {
  open: boolean;
  onClose: () => void;
  onCreated: (deviceId: string) => void;
}

const KIND_OPTIONS: Array<{ id: DeviceKind; label: string; hint: string }> = [
  { id: 'workstation', label: 'Workstation', hint: 'Offline alert default: OFF' },
  { id: 'server', label: 'Server', hint: 'Offline alert default: ON' },
  { id: 'standby', label: 'Standby', hint: 'Offline alert default: ON' },
];

const OS_OPTIONS: Array<{ id: string; label: string }> = [
  { id: 'windows', label: 'Windows' },
  { id: 'linux', label: 'Linux' },
  { id: 'darwin', label: 'macOS' },
  { id: 'android', label: 'Android' },
];

function defaultOfflineForKind(kind: DeviceKind): boolean {
  return kind === 'server' || kind === 'standby';
}

function formatExpiry(iso: string): string {
  const ts = Date.parse(iso);
  if (!Number.isFinite(ts)) return 'in 15 minutes';
  const mins = Math.max(1, Math.round((ts - Date.now()) / 60000));
  return `${new Date(ts).toLocaleTimeString()} (~${mins}m)`;
}

export function AddDeviceDialog({ open, onClose, onCreated }: AddDeviceDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);

  const [name, setName] = useState('');
  const [customId, setCustomId] = useState('');
  const [kind, setKind] = useState<DeviceKind>('workstation');
  const [os, setOs] = useState<string>('windows');
  const [alertOffline, setAlertOffline] = useState<boolean>(false);
  const [alertTouched, setAlertTouched] = useState<boolean>(false);
  const [diskThresholdGb, setDiskThresholdGb] = useState<string>('5');

  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [created, setCreated] = useState<CreateDeviceResponse | null>(null);
  const [includeTightVnc, setIncludeTightVnc] = useState(false);
  const [copied, setCopied] = useState(false);

  const createdRef = useRef<CreateDeviceResponse | null>(null);
  createdRef.current = created;

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    if (open) {
      setName('');
      setCustomId('');
      setKind('workstation');
      setOs('windows');
      setAlertOffline(false);
      setAlertTouched(false);
      setDiskThresholdGb('5');
      setError(null);
      setCreated(null);
      setIncludeTightVnc(false);
      setCopied(false);
      if (!el.open) el.showModal();
    } else if (el.open) {
      el.close();
    }
  }, [open]);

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
    const handleClose = () => {
      if (createdRef.current) {
        onCreated(createdRef.current.device.id);
      }
      onClose();
    };

    el.addEventListener('pointerdown', onPointerDown);
    el.addEventListener('pointerup', onPointerUp);
    el.addEventListener('close', handleClose);
    return () => {
      el.removeEventListener('pointerdown', onPointerDown);
      el.removeEventListener('pointerup', onPointerUp);
      el.removeEventListener('close', handleClose);
    };
  }, [onClose, onCreated]);

  function handleKindChange(nextKind: DeviceKind) {
    setKind(nextKind);
    if (!alertTouched) {
      setAlertOffline(defaultOfflineForKind(nextKind));
    }
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    const trimmedName = name.trim();
    if (!trimmedName) {
      setError('Device name is required.');
      return;
    }

    const parsedDisk = Number.parseFloat(diskThresholdGb);
    if (!Number.isFinite(parsedDisk) || parsedDisk < 0) {
      setError('Disk alert threshold must be 0 or greater (in GB).');
      return;
    }

    setSubmitting(true);
    setError(null);
    try {
      const res = await createDevice({
        name: trimmedName,
        ...(customId.trim() ? { id: customId.trim() } : {}),
        kind,
        os,
        alertOffline,
        diskThresholdGb: parsedDisk,
      });
      setCreated(res);
      setCopied(false);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to create device.');
    } finally {
      setSubmitting(false);
    }
  }

  const installCommand = created
    ? os === 'windows'
      ? includeTightVnc
        ? created.install.windowsPowershellVnc || created.install.windowsPowershell || ''
        : created.install.windowsPowershell || ''
      : created.install.unixShell || ''
    : '';

  async function handleCopy() {
    if (!installCommand) return;
    try {
      await navigator.clipboard.writeText(installCommand);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    } catch {
      // Clipboard blocked in non-HTTPS contexts
    }
  }

  function closeDialog() {
    if (dialogRef.current?.open) {
      dialogRef.current.close();
    } else {
      if (createdRef.current) {
        onCreated(createdRef.current.device.id);
      }
      onClose();
    }
  }

  return (
    <dialog
      ref={dialogRef}
      {...({ closedby: 'any' } as Record<string, string>)}
      aria-labelledby="add-device-title"
      className="ops-dialog-wide max-w-[min(94vw,600px)]"
    >
      <div className="flex flex-col max-h-[86dvh]">
        <header className="flex items-start justify-between gap-3 border-b border-[#23252a] px-5 py-4">
          <div className="flex items-center gap-2.5 min-w-0">
            <span className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0]">
              <IconPlus className="size-4" />
            </span>
            <div className="min-w-0">
              <h2 id="add-device-title" className="text-base font-semibold text-[#f7f8f8] truncate">
                {created ? `Enroll ${created.device.name}` : 'Add Device'}
              </h2>
              <p className="text-xs text-[#8a8f98]">
                {created
                  ? `${formatOsLabel(created.device.os)} · ${created.device.id}`
                  : 'Register a workstation, server, or standby node and generate an install command.'}
              </p>
            </div>
          </div>
          <button
            type="button"
            onClick={closeDialog}
            aria-label="Close add device dialog"
            className="inline-flex size-10 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconClose className="size-4" />
          </button>
        </header>

        <div className="flex-1 overflow-y-auto p-5">
          {!created ? (
            <form onSubmit={(e) => void handleSubmit(e)} className="space-y-4">
              <div>
                <label htmlFor="add-device-name" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                  Device Name
                </label>
                <input
                  id="add-device-name"
                  type="text"
                  autoFocus
                  required
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder="Office PC, Build Server, or Standby Phone"
                  className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-base sm:text-sm text-[#f7f8f8] placeholder:text-[#62666d]"
                />
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div>
                  <span className="block text-xs font-medium text-[#d0d6e0] mb-1.5">Device Kind</span>
                  <div className="grid grid-cols-3 gap-1.5" role="group" aria-label="Device kind">
                    {KIND_OPTIONS.map((opt) => {
                      const active = kind === opt.id;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          aria-pressed={active}
                          onClick={() => handleKindChange(opt.id)}
                          className={`min-h-[44px] rounded-md border px-2 text-xs font-medium transition-colors ${
                            active
                              ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                              : 'border-[#23252a] bg-[#141516] text-[#8a8f98] hover:text-[#d0d6e0]'
                          }`}
                        >
                          {opt.label}
                        </button>
                      );
                    })}
                  </div>
                  <p className="mt-1 font-mono text-[11px] text-[#8a8f98]">
                    {KIND_OPTIONS.find((k) => k.id === kind)?.hint}
                  </p>
                </div>

                <div>
                  <label htmlFor="add-device-os" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                    Operating System
                  </label>
                  <select
                    id="add-device-os"
                    value={os}
                    onChange={(e) => setOs(e.target.value)}
                    className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3 text-base sm:text-sm text-[#f7f8f8]"
                  >
                    {OS_OPTIONS.map((opt) => (
                      <option key={opt.id} value={opt.id}>
                        {opt.label}
                      </option>
                    ))}
                  </select>
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div>
                  <label htmlFor="add-device-id" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                    Custom Slug (optional)
                  </label>
                  <input
                    id="add-device-id"
                    type="text"
                    value={customId}
                    onChange={(e) => setCustomId(e.target.value)}
                    placeholder="Auto-generated from name"
                    className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-base sm:text-sm font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
                  />
                  <p className="mt-1 text-[11px] text-[#8a8f98]">Lowercase letters, digits, hyphens, underscores.</p>
                </div>

                <div>
                  <label htmlFor="add-device-disk" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                    Low Disk Threshold (GB)
                  </label>
                  <input
                    id="add-device-disk"
                    type="number"
                    min={0}
                    step={0.5}
                    value={diskThresholdGb}
                    onChange={(e) => setDiskThresholdGb(e.target.value)}
                    className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-base sm:text-sm font-mono text-[#f7f8f8] tabular-nums"
                  />
                  <p className="mt-1 text-[11px] text-[#8a8f98]">Default: 5 GB. Set 0 to disable disk alerts.</p>
                </div>
              </div>

              <label className="flex items-start gap-2.5 rounded-lg border border-[#23252a] bg-[#141516] px-3.5 py-3 cursor-pointer">
                <input
                  type="checkbox"
                  checked={alertOffline}
                  onChange={(e) => {
                    setAlertOffline(e.target.checked);
                    setAlertTouched(true);
                  }}
                  className="mt-0.5 size-4 accent-[#5e6ad2]"
                />
                <span className="text-xs text-[#d0d6e0]">
                  <span className="block font-medium text-[#f7f8f8]">Alert when device goes offline</span>
                  <span className="block mt-0.5 text-[#8a8f98]">
                    Recommended ON for always-on servers and standby nodes, OFF for laptops and desktops.
                  </span>
                </span>
              </label>

              {error && (
                <div
                  role="alert"
                  className="rounded-md border border-[#eb5757]/40 bg-[#eb5757]/10 px-3.5 py-2.5 text-xs text-[#f7f8f8]"
                >
                  {error}
                </div>
              )}

              <div className="flex flex-col-reverse sm:flex-row sm:justify-end gap-2 pt-2">
                <button
                  type="button"
                  onClick={closeDialog}
                  className="tap-target rounded-full border border-[#23252a] bg-[#141516] px-4 py-2 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f]"
                >
                  Cancel
                </button>
                <button type="submit" disabled={submitting} className="btn-primary text-xs">
                  {submitting ? 'Creating...' : 'Create & Generate Command'}
                </button>
              </div>
            </form>
          ) : (
            <div className="space-y-4">
              <div className="rounded-lg border border-[#27a644]/40 bg-[#27a644]/10 px-3.5 py-2.5 text-xs text-[#d0d6e0]">
                Device registered. Run the command below on <span className="font-semibold text-[#f7f8f8]">{created.device.name}</span> to enroll and start the agent.
              </div>

              {os === 'windows' && (
                <label className="flex items-start gap-2.5 rounded-lg border border-[#23252a] bg-[#141516] px-3.5 py-3 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={includeTightVnc}
                    onChange={(e) => setIncludeTightVnc(e.target.checked)}
                    className="mt-0.5 size-4 accent-[#5e6ad2]"
                  />
                  <span className="text-xs text-[#d0d6e0]">
                    <span className="block font-medium text-[#f7f8f8]">
                      Include TightVNC for Remote Desktop (localhost-only via winget)
                    </span>
                    <span className="block mt-0.5 text-[#8a8f98]">
                      Installs TightVNC Server bound to 127.0.0.1:5900 so noVNC Remote Desktop works through the OpsDeck tunnel.
                    </span>
                  </span>
                </label>
              )}

              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-[#d0d6e0]">
                    {os === 'windows' ? 'PowerShell Install Command' : 'Shell Install Command'}
                  </span>
                  <button
                    type="button"
                    onClick={() => void handleCopy()}
                    disabled={!installCommand}
                    className="inline-flex min-h-[36px] items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f] disabled:opacity-50"
                  >
                    {copied ? <IconCheck className="size-3.5 text-[#27a644]" /> : <IconCopy className="size-3.5" />}
                    <span>{copied ? 'Copied' : 'Copy Command'}</span>
                  </button>
                </div>

                <pre className="rounded-lg border border-[#23252a] bg-[#08090a] p-3.5 font-mono text-xs text-[#f7f8f8] whitespace-pre-wrap break-all select-all">
                  {installCommand || 'Install command unavailable from server.'}
                </pre>
              </div>

              <div className="rounded-lg border border-[#23252a] bg-[#141516] px-3.5 py-2.5 text-xs text-[#8a8f98] space-y-1">
                <p>
                  Single-use enrollment token expires at{' '}
                  <span className="font-mono text-[#d0d6e0]">{formatExpiry(created.expiresAt)}</span>.
                </p>
                <p>
                  Once exchanged, the agent stores a persistent per-device token locally and connects over WebSocket automatically.
                </p>
              </div>

              <div className="flex justify-end pt-1">
                <button type="button" onClick={closeDialog} className="btn-primary text-xs">
                  Done / Refresh Devices
                </button>
              </div>
            </div>
          )}
        </div>
      </div>
    </dialog>
  );
}
