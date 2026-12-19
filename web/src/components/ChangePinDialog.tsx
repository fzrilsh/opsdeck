import { useEffect, useRef, useState, type FormEvent } from 'react';
import { UnauthorizedError, changePin } from '../lib/api';
import { IconClose, IconKey } from './Icons';

interface ChangePinDialogProps {
  open: boolean;
  onClose: () => void;
  onSessionExpired?: () => void;
}

export function ChangePinDialog({ open, onClose, onSessionExpired }: ChangePinDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [currentPin, setCurrentPin] = useState('');
  const [newPin, setNewPin] = useState('');
  const [confirmPin, setConfirmPin] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    if (open) {
      if (!el.open) el.showModal();
      setCurrentPin('');
      setNewPin('');
      setConfirmPin('');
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

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;

    const cur = currentPin.trim();
    const nxt = newPin.trim();
    const cfm = confirmPin.trim();

    if (!cur) {
      setError('Enter your current access PIN.');
      return;
    }
    if (!/^[0-9]{4,12}$/.test(nxt)) {
      setError('New PIN must be 4 to 12 digits.');
      return;
    }
    if (nxt === cur) {
      setError('New PIN must be different from current PIN.');
      return;
    }
    if (nxt !== cfm) {
      setError('New PIN and confirmation do not match.');
      return;
    }

    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const res = await changePin(cur, nxt, cfm);
      setCurrentPin('');
      setNewPin('');
      setConfirmPin('');
      setNotice(res.message || 'PIN updated. Other active sessions were signed out.');
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        elCloseSafe();
        onSessionExpired?.();
        return;
      }
      setError(err instanceof Error ? err.message : 'Failed to update PIN.');
    } finally {
      setBusy(false);
    }
  }

  function elCloseSafe() {
    if (dialogRef.current?.open) {
      dialogRef.current.close();
    } else {
      onClose();
    }
  }

  return (
    <dialog ref={dialogRef} closedby="any" aria-labelledby="change-pin-title" className="ops-dialog">
      <div className="p-6 space-y-4">
        <header className="flex items-start justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <span className="inline-flex size-8 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0]">
              <IconKey className="size-4" />
            </span>
            <div>
              <h2 id="change-pin-title" className="text-base font-semibold text-[#f7f8f8]">
                Change Access PIN
              </h2>
              <p className="font-mono text-xs text-[#8a8f98]">
                4-12 numeric digits · signs out other sessions
              </p>
            </div>
          </div>

          <button
            type="button"
            onClick={elCloseSafe}
            aria-label="Close change PIN dialog"
            title="Close"
            className="inline-flex size-9 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconClose className="size-4" />
          </button>
        </header>

        <form onSubmit={(e) => void handleSubmit(e)} className="space-y-3.5">
          <div>
            <label htmlFor="pin-current" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
              Current PIN
            </label>
            <input
              id="pin-current"
              type="password"
              inputMode="numeric"
              pattern="[0-9]*"
              autoComplete="current-password"
              autoFocus
              value={currentPin}
              onChange={(e) => setCurrentPin(e.target.value)}
              placeholder="Enter current PIN"
              className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3.5 text-base font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
            />
          </div>

          <div>
            <label htmlFor="pin-new" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
              New PIN
            </label>
            <input
              id="pin-new"
              type="password"
              inputMode="numeric"
              pattern="[0-9]*"
              autoComplete="new-password"
              value={newPin}
              onChange={(e) => setNewPin(e.target.value)}
              placeholder="4 to 12 digits"
              className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3.5 text-base font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
            />
          </div>

          <div>
            <label htmlFor="pin-confirm" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
              Confirm New PIN
            </label>
            <input
              id="pin-confirm"
              type="password"
              inputMode="numeric"
              pattern="[0-9]*"
              autoComplete="new-password"
              value={confirmPin}
              onChange={(e) => setConfirmPin(e.target.value)}
              placeholder="Re-enter new PIN"
              className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3.5 text-base font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
            />
          </div>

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

          <div className="flex items-center justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={elCloseSafe}
              className="tap-target rounded-full border border-[#23252a] bg-[#141516] px-4 py-2 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f]"
            >
              Cancel
            </button>
            <button type="submit" disabled={busy} className="btn-primary text-xs">
              {busy ? 'Updating...' : 'Update PIN'}
            </button>
          </div>
        </form>
      </div>
    </dialog>
  );
}
