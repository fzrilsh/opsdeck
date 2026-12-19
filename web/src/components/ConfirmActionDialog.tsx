import { useEffect, useRef, useState } from 'react';
import type { ContainerAction } from '../lib/types';
import { IconClose } from './Icons';

export type PendingConfirmAction =
  | {
      kind: 'container';
      target: 'local' | 'remote';
      deviceId?: string;
      deviceName?: string;
      containerName: string;
      action: ContainerAction;
    }
  | {
      kind: 'prbot';
      runner: 'bot' | 'surf';
      action: ContainerAction;
      accountId?: string;
      accountLabel?: string;
    };

interface ConfirmActionDialogProps {
  pending: PendingConfirmAction | null;
  onCancel: () => void;
  onConfirm: (pending: PendingConfirmAction) => Promise<void>;
}

export function ConfirmActionDialog({ pending, onCancel, onConfirm }: ConfirmActionDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    if (pending) {
      setError(null);
      setBusy(false);
      if (!el.open) {
        el.showModal();
      }
    } else if (el.open) {
      el.close();
    }
  }, [pending]);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    const handleClose = () => {
      onCancel();
    };
    el.addEventListener('close', handleClose);
    return () => el.removeEventListener('close', handleClose);
  }, [onCancel]);

  async function handleConfirmClick() {
    if (!pending || busy) return;
    setBusy(true);
    setError(null);
    try {
      await onConfirm(pending);
      dialogRef.current?.close();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Action failed.');
    } finally {
      setBusy(false);
    }
  }

  const actionLabel = pending ? pending.action.charAt(0).toUpperCase() + pending.action.slice(1) : '';
  const isDestructive = pending?.action === 'stop' || pending?.action === 'restart';

  const contextLabel = !pending
    ? ''
    : pending.kind === 'prbot'
      ? `PR Automation · ${pending.runner === 'surf' ? 'Surfing Runner' : 'Main Bot'}`
      : pending.deviceName || (pending.target === 'remote' ? 'Server Host' : 'Managed Device');

  const headingLabel = !pending
    ? ''
    : pending.kind === 'prbot'
      ? `${actionLabel} ${pending.runner === 'surf' ? 'surfing runner' : 'PR bot'}?`
      : `${actionLabel} container?`;

  return (
    <dialog ref={dialogRef} aria-labelledby="confirm-action-title" className="ops-dialog">
      <div className="p-6 space-y-4">
        <div className="flex items-start justify-between gap-3">
          <div>
            <p className="text-xs font-mono text-[#8a8f98]">{contextLabel}</p>
            <h2 id="confirm-action-title" className="mt-1 text-lg font-semibold text-[#f7f8f8]">
              {headingLabel}
            </h2>
          </div>

          <button
            type="button"
            disabled={busy}
            onClick={() => dialogRef.current?.close()}
            aria-label="Close confirmation dialog"
            title="Close"
            className="inline-flex size-9 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconClose className="size-4" />
          </button>
        </div>

        {pending && pending.kind === 'container' && (
          <p className="text-sm text-[#d0d6e0]">
            This will run <code className="font-mono text-[#f7f8f8]">docker {pending.action}</code> on{' '}
            <code className="font-mono text-[#f7f8f8]">{pending.containerName}</code> in{' '}
            <span className="text-[#f7f8f8] font-medium">{contextLabel}</span>.
          </p>
        )}

        {pending && pending.kind === 'prbot' && (
          <p className="text-sm text-[#d0d6e0]">
            This will {pending.action} the{' '}
            <span className="text-[#f7f8f8] font-medium">
              {pending.runner === 'surf' ? 'Surfing Runner' : 'Main Bot'}
            </span>
            {pending.accountLabel ? (
              <>
                {' '}for account <code className="font-mono text-[#f7f8f8]">{pending.accountLabel}</code>
              </>
            ) : (
              ' across configured accounts'
            )}
            .
          </p>
        )}

        {error && (
          <div
            role="alert"
            className="rounded-md border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2 text-xs font-mono text-[#f7f8f8]"
          >
            {error}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-end gap-3 pt-2">
          <button
            type="button"
            autoFocus
            disabled={busy}
            onClick={() => dialogRef.current?.close()}
            className="tap-target rounded-full border border-[#34343a] bg-[#141516] px-4 py-2 text-sm font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={handleConfirmClick}
            className={`tap-target rounded-full px-5 py-2 text-sm font-medium ${
              isDestructive
                ? 'bg-[#eb5757] text-[#ffffff] hover:bg-[#f06b6b]'
                : 'bg-[#e5e5e6] text-[#08090a] hover:bg-[#ffffff]'
            }`}
          >
            {busy ? `${actionLabel}ing...` : `Confirm ${actionLabel}`}
          </button>
        </div>
      </div>
    </dialog>
  );
}
