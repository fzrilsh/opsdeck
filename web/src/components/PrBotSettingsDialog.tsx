import { useEffect, useRef, useState, type FormEvent } from 'react';
import { fetchPrIntegrationConfig, updatePrIntegrationConfig } from '../lib/api';
import type { PrAutomationConfig } from '../lib/types';
import { IconBot, IconClose, IconExternalLink } from './Icons';
import { StatusBadge } from './StatusBadge';

interface PrBotSettingsDialogProps {
  open: boolean;
  onClose: () => void;
  onSaved: (config: PrAutomationConfig) => void;
}

const DEFAULT_REPO_URL = 'https://github.com/fzrilsh/pr-automation';

export function PrBotSettingsDialog({ open, onClose, onSaved }: PrBotSettingsDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);

  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const [enabled, setEnabled] = useState(false);
  const [baseUrl, setBaseUrl] = useState('');
  const [publicUrl, setPublicUrl] = useState('');
  const [hasCookie, setHasCookie] = useState(false);
  const [repoUrl, setRepoUrl] = useState(DEFAULT_REPO_URL);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    if (open) {
      if (!el.open) el.showModal();
      setError(null);
      setNotice(null);
      setLoading(true);
      void fetchPrIntegrationConfig()
        .then((cfg) => {
          setEnabled(Boolean(cfg.enabled));
          setBaseUrl(cfg.baseUrl || '');
          setPublicUrl(cfg.publicUrl || '');
          setHasCookie(Boolean(cfg.hasCookie));
          setRepoUrl(cfg.repoUrl || DEFAULT_REPO_URL);
        })
        .catch((err) => {
          setError(err instanceof Error ? err.message : 'Failed to load PR Bot integration config.');
        })
        .finally(() => {
          setLoading(false);
        });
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
    if (saving) return;

    const trimmedBase = baseUrl.trim();
    const trimmedPublic = publicUrl.trim();
    if (enabled && !trimmedBase) {
      setError('Base URL is required when PR Bot integration is enabled.');
      return;
    }

    setSaving(true);
    setError(null);
    setNotice(null);
    try {
      const updated = await updatePrIntegrationConfig({
        enabled,
        baseUrl: trimmedBase,
        publicUrl: trimmedPublic,
      });
      setEnabled(Boolean(updated.enabled));
      setBaseUrl(updated.baseUrl || '');
      setPublicUrl(updated.publicUrl || '');
      setHasCookie(Boolean(updated.hasCookie));
      setNotice('PR Bot integration settings updated.');
      onSaved(updated);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to save PR Bot integration settings.');
    } finally {
      setSaving(false);
    }
  }

  return (
    <dialog
      ref={dialogRef}
      {...({ closedby: 'any' } as Record<string, string>)}
      aria-labelledby="prbot-settings-title"
      className="ops-dialog-wide max-w-[min(94vw,540px)]"
    >
      <div className="p-6 space-y-4">
        <header className="flex items-start justify-between gap-3">
          <div className="flex items-center gap-2.5 min-w-0">
            <span className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0]">
              <IconBot className="size-4" />
            </span>
            <div className="min-w-0">
              <h2 id="prbot-settings-title" className="text-base font-semibold text-[#f7f8f8]">
                Integrations: PR Bot
              </h2>
              <p className="text-xs text-[#8a8f98]">
                Optional integration for pr-automation telemetry and runner controls.
              </p>
            </div>
          </div>

          <button
            type="button"
            onClick={() => dialogRef.current?.close()}
            aria-label="Close PR Bot settings"
            className="inline-flex size-10 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconClose className="size-4" />
          </button>
        </header>

        <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[#23252a] bg-[#141516] px-3.5 py-2.5 text-xs">
          <a
            href={repoUrl}
            target="_blank"
            rel="noreferrer"
            className="inline-flex items-center gap-1.5 font-mono text-[#4ea7fc] hover:underline break-all"
          >
            <span>{repoUrl}</span>
            <IconExternalLink className="size-3.5 shrink-0" />
          </a>
          <StatusBadge
            label={hasCookie ? 'Session Saved' : 'No Session'}
            tone={hasCookie ? 'green' : 'neutral'}
          />
        </div>

        {loading ? (
          <p className="py-4 font-mono text-xs text-[#8a8f98]">Loading integration configuration...</p>
        ) : (
          <form onSubmit={(e) => void handleSubmit(e)} className="space-y-4">
            <label className="flex items-start gap-2.5 rounded-lg border border-[#23252a] bg-[#141516] px-3.5 py-3 cursor-pointer">
              <input
                type="checkbox"
                checked={enabled}
                onChange={(e) => setEnabled(e.target.checked)}
                className="mt-0.5 size-4 accent-[#5e6ad2]"
              />
              <span className="text-xs text-[#d0d6e0]">
                <span className="block font-medium text-[#f7f8f8]">Enable PR Bot Integration</span>
                <span className="block mt-0.5 text-[#8a8f98]">
                  Shows PR Bot in the sidebar and Overview dashboard, and enables background status checks.
                </span>
              </span>
            </label>

            <div>
              <label htmlFor="prbot-base-url" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Internal / API Base URL
              </label>
              <input
                id="prbot-base-url"
                type="url"
                value={baseUrl}
                onChange={(e) => setBaseUrl(e.target.value)}
                placeholder="http://infra-pr-social-automation-1:3000"
                className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-base sm:text-sm font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
              />
              <p className="mt-1 text-[11px] text-[#8a8f98]">
                Used by the OpsDeck hub to query PR Automation status and control runners.
              </p>
            </div>

            <div>
              <label htmlFor="prbot-public-url" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Public Dashboard URL (optional)
              </label>
              <input
                id="prbot-public-url"
                type="url"
                value={publicUrl}
                onChange={(e) => setPublicUrl(e.target.value)}
                placeholder="https://pr.example.com"
                className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-base sm:text-sm font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
              />
              <p className="mt-1 text-[11px] text-[#8a8f98]">
                Displayed in the UI and used for external links when opening the PR Bot site.
              </p>
            </div>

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

            <div className="flex flex-col-reverse sm:flex-row sm:justify-end gap-2 pt-1">
              <button
                type="button"
                onClick={() => dialogRef.current?.close()}
                className="tap-target rounded-full border border-[#23252a] bg-[#141516] px-4 py-2 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f]"
              >
                Close
              </button>
              <button type="submit" disabled={saving} className="btn-primary text-xs">
                {saving ? 'Saving...' : 'Save Integration'}
              </button>
            </div>
          </form>
        )}
      </div>
    </dialog>
  );
}
