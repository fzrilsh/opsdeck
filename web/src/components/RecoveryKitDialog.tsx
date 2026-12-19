import { useEffect, useRef, useState, type FormEvent } from 'react';
import { UnauthorizedError, downloadRecoveryKit } from '../lib/api';
import { IconClose, IconDownload, IconShield } from './Icons';

interface RecoveryKitDialogProps {
  open: boolean;
  keyFingerprint?: string;
  onClose: () => void;
  onDownloaded: () => void;
  onSessionExpired?: () => void;
}

function triggerTextDownload(filename: string, content: string) {
  const blob = new Blob([content], { type: 'text/plain;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = filename || 'opsdeck-recovery-kit.txt';
  link.rel = 'noopener';
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function RecoveryKitDialog({
  open,
  keyFingerprint,
  onClose,
  onDownloaded,
  onSessionExpired,
}: RecoveryKitDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [pin, setPin] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    if (open) {
      if (!el.open) el.showModal();
      setPin('');
      setError(null);
      setNotice(null);
    } else if (el.open) {
      el.close();
    }
  }, [open]);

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

  function elCloseSafe() {
    if (dialogRef.current?.open) {
      dialogRef.current.close();
    } else {
      onClose();
    }
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;

    const trimmed = pin.trim();
    if (!trimmed) {
      setError('Enter your OpsDeck access PIN to authorize this download.');
      return;
    }

    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const result = await downloadRecoveryKit(trimmed);
      triggerTextDownload(result.filename, result.content);
      setPin('');
      setNotice(`Downloaded ${result.filename}. Store it in your password manager or offline vault.`);
      onDownloaded();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        elCloseSafe();
        onSessionExpired?.();
        return;
      }
      setError(err instanceof Error ? err.message : 'Failed to download recovery kit.');
    } finally {
      setBusy(false);
    }
  }

  return (
    <dialog ref={dialogRef} closedby="any" aria-labelledby="recovery-kit-title" className="ops-dialog">
      <div className="p-6 space-y-4">
        <header className="flex items-start justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <span className="inline-flex size-8 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0]">
              <IconShield className="size-4" />
            </span>
            <div>
              <h2 id="recovery-kit-title" className="text-base font-semibold text-[#f7f8f8]">
                Download Recovery Kit
              </h2>
              <p className="font-mono text-xs text-[#8a8f98]">
                PIN re-authentication required · logged to audit trail
              </p>
            </div>
          </div>

          <button
            type="button"
            onClick={elCloseSafe}
            aria-label="Close recovery kit dialog"
            title="Close"
            className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconClose className="size-4" />
          </button>
        </header>

        <div className="rounded-lg border border-[#23252a] bg-[#141516] p-3.5 space-y-2 text-xs text-[#d0d6e0]">
          <p>
            This file contains your <span className="font-mono text-[#f7f8f8]">RESTIC_PASSWORD</span>, repository
            URL, and ready-to-run restore commands for macOS and Linux. Without it, encrypted snapshots on Google Drive
            cannot be decrypted.
          </p>
          {keyFingerprint && (
            <p className="font-mono text-[11px] text-[#8a8f98]">
              Key fingerprint: <span className="text-[#f7f8f8]">{keyFingerprint}</span>
            </p>
          )}
        </div>

        <form onSubmit={(e) => void handleSubmit(e)} className="space-y-3.5">
          <div>
            <label htmlFor="recovery-kit-pin" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
              OpsDeck Access PIN
            </label>
            <input
              id="recovery-kit-pin"
              type="password"
              inputMode="numeric"
              pattern="[0-9]*"
              autoComplete="current-password"
              autoFocus
              value={pin}
              onChange={(e) => setPin(e.target.value)}
              placeholder="Re-enter your access PIN"
              className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3.5 text-base font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
            />
          </div>

          {error && (
            <div
              role="alert"
              className="rounded-md border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2 text-xs text-[#f7f8f8]"
            >
              {error}
            </div>
          )}

          {notice && (
            <div
              role="status"
              className="rounded-md border border-[#27a644]/40 bg-[#27a644]/10 px-3 py-2 text-xs text-[#f7f8f8]"
            >
              {notice}
            </div>
          )}

          <div className="flex items-center justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={elCloseSafe}
              className="tap-target rounded-full border border-[#23252a] bg-[#141516] px-4 py-2 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f]"
            >
              Close
            </button>
            <button
              type="submit"
              disabled={busy}
              className="btn-primary inline-flex items-center justify-center gap-1.5 text-xs"
            >
              <IconDownload className="size-3.5" />
              <span>{busy ? 'Downloading...' : 'Download Kit'}</span>
            </button>
          </div>
        </form>
      </div>
    </dialog>
  );
}
