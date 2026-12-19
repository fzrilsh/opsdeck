import { useCallback, useEffect, useRef, useState } from 'react';
import { fetchContainerLogs, fetchHostServiceLogs } from '../lib/api';
import { IconCheck, IconClose, IconCopy, IconRefresh } from './Icons';

export interface LogTarget {
  target: 'local' | 'remote' | 'host-service';
  deviceId?: string;
  deviceName?: string;
  containerName: string;
  displayName?: string;
}

interface LogViewerDialogProps {
  logTarget: LogTarget | null;
  onClose: () => void;
}

export function LogViewerDialog({ logTarget, onClose }: LogViewerDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [tail, setTail] = useState(100);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [logs, setLogs] = useState('');
  const [copied, setCopied] = useState(false);

  const loadLogs = useCallback(async (t: LogTarget, lines: number) => {
    setLoading(true);
    setError(null);
    try {
      const res =
        t.target === 'host-service'
          ? await fetchHostServiceLogs(t.containerName, lines, t.deviceId)
          : await fetchContainerLogs(t.target, t.containerName, lines, t.deviceId);
      setLogs(res.logs);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Unable to read logs.');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    const el = dialogRef.current;
    if (!el) return;
    if (logTarget) {
      if (!el.open) {
        el.showModal();
      }
      void loadLogs(logTarget, tail);
    } else if (el.open) {
      el.close();
    }
  }, [logTarget, tail, loadLogs]);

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

  async function handleCopy() {
    if (!logs) return;
    try {
      await navigator.clipboard.writeText(logs);
      setCopied(true);
      setTimeout(() => setCopied(false), 1800);
    } catch {
      // Clipboard blocked in non-HTTPS contexts
    }
  }

  return (
    <dialog
      ref={dialogRef}
      closedby="any"
      aria-labelledby="log-viewer-title"
      className="ops-dialog-wide"
    >
      <div className="flex flex-col max-h-[86dvh]">
        <header className="flex flex-wrap items-center justify-between gap-3 border-b border-[#23252a] px-4 py-3 sm:px-6">
          <div className="min-w-0">
            <p className="text-xs font-mono text-[#8a8f98]">
              {logTarget?.deviceName
                ? `${logTarget.deviceName}${logTarget.target === 'host-service' ? ' · Host Service' : ''}`
                : logTarget?.target === 'host-service'
                  ? 'Host Service'
                  : logTarget?.target === 'remote'
                    ? 'Server'
                    : 'Device'}
            </p>
            <h2 id="log-viewer-title" className="text-base font-semibold text-[#f7f8f8] truncate">
              {logTarget?.displayName ?? logTarget?.containerName ?? 'Container Logs'}
            </h2>
          </div>

          <div className="flex items-center gap-2">
            <label htmlFor="log-tail-select" className="sr-only">
              Log line count
            </label>
            <select
              id="log-tail-select"
              value={tail}
              onChange={(e) => setTail(Number(e.target.value))}
              className="h-10 sm:h-9 rounded-md border border-[#23252a] bg-[#141516] px-2.5 text-xs font-mono text-[#f7f8f8]"
            >
              <option value={50}>50 lines</option>
              <option value={100}>100 lines</option>
              <option value={200}>200 lines</option>
            </select>

            <button
              type="button"
              onClick={() => logTarget && void loadLogs(logTarget, tail)}
              disabled={loading}
              aria-label="Refresh logs"
              title="Refresh logs"
              className="inline-flex size-10 sm:size-9 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              <IconRefresh className={`size-4 ${loading ? 'animate-spin' : ''}`} />
            </button>

            <button
              type="button"
              onClick={handleCopy}
              disabled={!logs}
              aria-label="Copy logs"
              title={copied ? 'Copied' : 'Copy logs'}
              className="inline-flex size-10 sm:size-9 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              {copied ? <IconCheck className="size-4 text-[#27a644]" /> : <IconCopy className="size-4" />}
            </button>

            <button
              type="button"
              autoFocus
              onClick={() => dialogRef.current?.close()}
              aria-label="Close log viewer"
              title="Close"
              className="inline-flex size-10 sm:size-9 items-center justify-center rounded-md border border-[#34343a] bg-[#1c1c1f] text-[#f7f8f8] hover:bg-[#23252a]"
            >
              <IconClose className="size-4" />
            </button>
          </div>
        </header>

        <div className="flex-1 overflow-auto p-4 sm:p-6 bg-[#08090a]">
          {loading && !logs ? (
            <p className="text-xs font-mono text-[#8a8f98]">Reading last {tail} log lines...</p>
          ) : error ? (
            <div role="alert" className="rounded-md border border-[#eb5757]/40 bg-[#0f1011] p-4 text-xs">
              <p className="font-medium text-[#f7f8f8]">Failed to fetch logs</p>
              <p className="mt-1 font-mono text-[#d0d6e0]">{error}</p>
            </div>
          ) : !logs ? (
            <p className="text-xs text-[#8a8f98]">
              No log output returned for the last {tail} lines.
            </p>
          ) : (
            <pre className="font-mono text-xs leading-relaxed text-[#d0d6e0] whitespace-pre-wrap break-words">
              {logs}
            </pre>
          )}
        </div>
      </div>
    </dialog>
  );
}
