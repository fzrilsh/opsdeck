import { useEffect, useRef } from 'react';
import type { AgentConfirmationRequest } from '../lib/types';
import { IconCheck, IconClose } from './Icons';

interface AgentConfirmDialogProps {
  pending: AgentConfirmationRequest | null;
  skipAgyPerms: boolean;
  onSkipAgyPermsChange: (next: boolean) => void;
  busy: boolean;
  onApprove: () => void;
  onDecline: () => void;
}

export function AgentConfirmDialog({
  pending,
  skipAgyPerms,
  onSkipAgyPermsChange,
  busy,
  onApprove,
  onDecline,
}: AgentConfirmDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);

  useEffect(() => {
    const dlg = dialogRef.current;
    if (!dlg) return;
    if (pending) {
      if (document.activeElement instanceof HTMLElement) {
        document.activeElement.blur();
      }
      if (!dlg.open) {
        dlg.showModal();
      }
    } else if (dlg.open) {
      dlg.close();
    }
  }, [pending]);

  useEffect(() => {
    const dlg = dialogRef.current;
    if (!dlg) return;
    const onCancel = (e: Event) => {
      e.preventDefault();
      if (!busy) onDecline();
    };
    dlg.addEventListener('cancel', onCancel);
    return () => dlg.removeEventListener('cancel', onCancel);
  }, [busy, onDecline]);

  return (
    <dialog
      ref={dialogRef}
      {...({ closedby: 'none' } as Record<string, string>)}
      aria-labelledby="agent-confirm-title"
      className="ops-dialog"
    >
      {pending && (
        <div className="p-4 sm:p-5 space-y-4">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0 space-y-1">
              <p className="text-[11px] font-semibold uppercase tracking-wide text-[#f0bf00]">
                Confirmation Required
              </p>
              <h2 id="agent-confirm-title" className="text-[15px] font-semibold text-[#f7f8f8] break-all">
                {pending.toolName}
                {pending.deviceId ? ` (${pending.deviceId})` : ''}
              </h2>
            </div>
            <button
              type="button"
              disabled={busy}
              onClick={onDecline}
              aria-label="Decline action"
              className="inline-flex size-10 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98] hover:text-[#f7f8f8]"
            >
              <IconClose className="size-4" />
            </button>
          </div>

          {pending.summary && (
            <p className="rounded-lg border border-[#f0bf00]/35 bg-[#f0bf00]/10 px-3 py-2 text-[13px] font-medium text-[#f7f8f8] leading-snug">
              {pending.summary}
            </p>
          )}

          <pre className="max-h-52 overflow-auto rounded-lg border border-[#23252a] bg-[#08090a] p-3 text-[12px] font-mono text-[#d0d6e0] whitespace-pre-wrap break-all">
            {JSON.stringify(pending.args, null, 2)}
          </pre>

          {pending.toolName === 'antigravity_send_prompt' && (
            <label className="flex items-start gap-2.5 text-[12px] text-[#d0d6e0] cursor-pointer">
              <input
                type="checkbox"
                checked={skipAgyPerms}
                onChange={(e) => onSkipAgyPermsChange(e.target.checked)}
                className="mt-0.5 size-4 accent-[#5e6ad2]"
              />
              <span>
                Allow full tool auto-execution without CLI prompts (
                <code className="font-mono text-[11px] text-[#8a8f98]">--dangerously-skip-permissions</code>)
              </span>
            </label>
          )}

          <div className="flex flex-col-reverse sm:flex-row sm:justify-end gap-2 pt-1">
            <button
              type="button"
              autoFocus
              disabled={busy}
              onClick={onDecline}
              className="inline-flex min-h-[44px] items-center justify-center gap-1.5 rounded-lg border border-[#34343a] bg-[#1c1c1f] px-4 text-[13px] font-medium text-[#d0d6e0] hover:bg-[#23252a] disabled:opacity-50"
            >
              <IconClose className="size-4" />
              <span>Decline</span>
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={onApprove}
              className="inline-flex min-h-[44px] items-center justify-center gap-1.5 rounded-lg bg-[#27a644] px-4 text-[13px] font-medium text-white hover:bg-[#2eb84d] disabled:opacity-50"
            >
              <IconCheck className="size-4" />
              <span>{busy ? 'Approving...' : 'Approve & Run'}</span>
            </button>
          </div>
        </div>
      )}
    </dialog>
  );
}
