import { useCallback, useEffect, useRef, useState } from 'react';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import '@xterm/xterm/css/xterm.css';
import { formatOsLabel } from '../lib/format';
import { IconMaximize, IconMinimize, IconRefresh, IconStop, IconTerminal, IconTrash } from './Icons';

interface SshTerminalPanelProps {
  deviceId?: string;
  deviceName?: string;
  os?: string;
  host?: string;
  port?: number;
  user?: string;
  wsPath?: string;
  statusPath?: string;
}

type ConnStatus = 'connecting' | 'connected' | 'disconnected' | 'error';

interface QuickKey {
  label: string;
  title: string;
  seq?: string;
  toggleCtrl?: boolean;
}

const QUICK_KEYS: QuickKey[] = [
  { label: 'Esc', title: 'Escape', seq: '\x1b' },
  { label: 'Tab', title: 'Tab completion', seq: '\t' },
  { label: 'Ctrl', title: 'Sticky Ctrl modifier for next key', toggleCtrl: true },
  { label: '^C', title: 'Interrupt (Ctrl+C)', seq: '\x03' },
  { label: '^D', title: 'EOF (Ctrl+D)', seq: '\x04' },
  { label: '^L', title: 'Clear screen (Ctrl+L)', seq: '\x0c' },
  { label: '↑', title: 'Up arrow (history)', seq: '\x1b[A' },
  { label: '↓', title: 'Down arrow', seq: '\x1b[B' },
  { label: '←', title: 'Left arrow', seq: '\x1b[D' },
  { label: '→', title: 'Right arrow', seq: '\x1b[C' },
  { label: '|', title: 'Pipe |', seq: '|' },
  { label: '/', title: 'Slash /', seq: '/' },
  { label: '~', title: 'Home ~', seq: '~' },
  { label: '-', title: 'Dash -', seq: '-' },
];

export function SshTerminalPanel({
  deviceId,
  deviceName,
  os,
  host,
  port,
  user = 'deploy',
  wsPath,
  statusPath,
}: SshTerminalPanelProps) {
  const resolvedWsPath =
    wsPath || (deviceId ? `/ws/devices/${encodeURIComponent(deviceId)}/terminal` : '/ws/devices/hub/terminal');
  const resolvedStatusPath =
    statusPath || (deviceId ? `/api/devices/${encodeURIComponent(deviceId)}/terminal/status` : undefined);
  const [termInfo, setTermInfo] = useState<{ available: boolean; transport?: string; os?: string } | null>(null);
  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const wsRef = useRef<WebSocket | null>(null);
  const pingTimerRef = useRef<number | null>(null);
  const ctrlStickyRef = useRef(false);

  const [status, setStatus] = useState<ConnStatus>('connecting');
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const [dims, setDims] = useState<{ cols: number; rows: number }>({ cols: 100, rows: 30 });
  const [fullscreen, setFullscreen] = useState(false);
  const [ctrlSticky, setCtrlSticky] = useState(false);
  const [connSeq, setConnSeq] = useState(0);

  const clearPingTimer = useCallback(() => {
    if (pingTimerRef.current !== null) {
      window.clearInterval(pingTimerRef.current);
      pingTimerRef.current = null;
    }
  }, []);

  const sendInput = useCallback((raw: string) => {
    const ws = wsRef.current;
    if (!ws || ws.readyState !== WebSocket.OPEN || !raw) return;
    ws.send(JSON.stringify({ type: 'input', data: raw }));
  }, []);

  const syncSize = useCallback(() => {
    const fit = fitRef.current;
    const term = termRef.current;
    if (!fit || !term) return;
    try {
      fit.fit();
      const cols = Math.max(20, term.cols);
      const rows = Math.max(5, term.rows);
      setDims({ cols, rows });
      const ws = wsRef.current;
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'resize', cols, rows }));
      }
    } catch {
      // ignore transient layout measurement errors during unmount
    }
  }, []);

  const disconnectWS = useCallback(() => {
    clearPingTimer();
    const ws = wsRef.current;
    wsRef.current = null;
    if (ws) {
      ws.onopen = null;
      ws.onmessage = null;
      ws.onerror = null;
      ws.onclose = null;
      try {
        ws.close();
      } catch {
        // ignore close errors
      }
    }
    setStatus('disconnected');
  }, [clearPingTimer]);

  useEffect(() => {
    ctrlStickyRef.current = ctrlSticky;
  }, [ctrlSticky]);

  useEffect(() => {
    if (!fullscreen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && document.activeElement?.tagName !== 'TEXTAREA') {
        setFullscreen(false);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [fullscreen]);

  useEffect(() => {
    const raf = window.requestAnimationFrame(() => {
      syncSize();
      termRef.current?.focus();
    });
    return () => window.cancelAnimationFrame(raf);
  }, [fullscreen, syncSize]);

  useEffect(() => {
    const container = hostRef.current;
    if (!container) return;

    const isMobile = typeof window !== 'undefined' && window.innerWidth < 640;
    const term = new Terminal({
      cursorBlink: true,
      cursorStyle: 'block',
      fontSize: isMobile ? 12 : 13,
      lineHeight: 1.25,
      scrollback: 3000,
      fontFamily: '"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace',
      theme: {
        background: '#09090a',
        foreground: '#e6e8eb',
        cursor: '#4ea7fc',
        cursorAccent: '#09090a',
        selectionBackground: 'rgba(94, 106, 210, 0.35)',
        black: '#1c1c1f',
        red: '#eb5757',
        green: '#27a644',
        yellow: '#f0bf00',
        blue: '#4ea7fc',
        magenta: '#9f7aea',
        cyan: '#38bdf8',
        white: '#d0d6e0',
        brightBlack: '#62666d',
        brightWhite: '#f7f8f8',
      },
    });
    const fitAddon = new FitAddon();
    term.loadAddon(fitAddon);
    term.open(container);

    termRef.current = term;
    fitRef.current = fitAddon;

    const dataSub = term.onData((raw) => {
      let payload = raw;
      if (ctrlStickyRef.current && payload.length === 1) {
        const code = payload.toUpperCase().charCodeAt(0);
        if (code >= 64 && code <= 95) {
          payload = String.fromCharCode(code - 64);
          ctrlStickyRef.current = false;
          setCtrlSticky(false);
        }
      }
      sendInput(payload);
    });

    let resizeTimer: number | null = null;
    const ro = new ResizeObserver(() => {
      if (resizeTimer !== null) window.clearTimeout(resizeTimer);
      resizeTimer = window.setTimeout(() => {
        syncSize();
      }, 60);
    });
    ro.observe(container);

    const raf = window.requestAnimationFrame(() => {
      syncSize();
    });

    return () => {
      window.cancelAnimationFrame(raf);
      if (resizeTimer !== null) window.clearTimeout(resizeTimer);
      ro.disconnect();
      dataSub.dispose();
      termRef.current = null;
      fitRef.current = null;
      term.dispose();
    };
  }, [sendInput, syncSize]);

  useEffect(() => {
    const term = termRef.current;
    const fit = fitRef.current;
    if (!term || !fit) return;

    disconnectWS();
    setStatus('connecting');
    setErrorMsg(null);

    try {
      fit.fit();
    } catch {
      // ignore
    }
    const cols = Math.max(20, term.cols || 100);
    const rows = Math.max(5, term.rows || 30);
    setDims({ cols, rows });

    const wsProto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsURL = `${wsProto}//${window.location.host}${resolvedWsPath}?cols=${cols}&rows=${rows}`;
    const ws = new WebSocket(wsURL);
    ws.binaryType = 'arraybuffer';
    wsRef.current = ws;

    if (resolvedStatusPath) {
      fetch(resolvedStatusPath, { credentials: 'include' })
        .then((res) => (res.ok ? res.json() : null))
        .then((info) => {
          if (!cancelled && info) {
            setTermInfo(info as { available: boolean; transport?: string; os?: string });
          }
        })
        .catch(() => {});
    }

    let cancelled = false;
    let hadError = false;

    ws.onopen = () => {
      if (cancelled) return;
      clearPingTimer();
      pingTimerRef.current = window.setInterval(() => {
        if (ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: 'ping' }));
        }
      }, 25000);
    };

    ws.onmessage = (event) => {
      if (cancelled) return;
      if (event.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(event.data));
        return;
      }
      if (typeof event.data === 'string') {
        try {
          const msg = JSON.parse(event.data) as { type?: string; message?: string; code?: number };
          if (msg.type === 'ready') {
            setStatus('connected');
            setErrorMsg(null);
            window.requestAnimationFrame(() => {
              syncSize();
              term.focus();
            });
          } else if (msg.type === 'error') {
            hadError = true;
            const text = msg.message || 'Terminal session error.';
            setErrorMsg(text);
            setStatus('error');
            term.writeln(`\r\n\x1b[31m[Terminal error] ${text}\x1b[0m`);
          } else if (msg.type === 'exit') {
            setStatus('disconnected');
            term.writeln(`\r\n\x1b[90m[Terminal session exited (${msg.code ?? 0})]\x1b[0m`);
          }
        } catch {
          // ignore non-JSON text frame
        }
      }
    };

    ws.onerror = () => {
      if (cancelled) return;
      hadError = true;
      setErrorMsg('WebSocket connection error while talking to terminal proxy.');
      setStatus('error');
    };

    ws.onclose = () => {
      if (cancelled) return;
      clearPingTimer();
      if (wsRef.current === ws) {
        wsRef.current = null;
      }
      setStatus((prev) => (hadError || prev === 'error' ? 'error' : 'disconnected'));
    };

    return () => {
      cancelled = true;
      clearPingTimer();
      ws.onopen = null;
      ws.onmessage = null;
      ws.onerror = null;
      ws.onclose = null;
      try {
        ws.close();
      } catch {
        // ignore
      }
      if (wsRef.current === ws) {
        wsRef.current = null;
      }
    };
  }, [clearPingTimer, connSeq, disconnectWS, resolvedStatusPath, resolvedWsPath, syncSize]);

  const handleReconnect = () => {
    setConnSeq((n) => n + 1);
  };

  const handleClear = () => {
    termRef.current?.clear();
    termRef.current?.focus();
  };

  const handleQuickKey = (item: QuickKey) => {
    if (item.toggleCtrl) {
      setCtrlSticky((prev) => {
        const next = !prev;
        ctrlStickyRef.current = next;
        return next;
      });
      termRef.current?.focus();
      return;
    }
    if (item.seq) {
      sendInput(item.seq);
      termRef.current?.focus();
    }
  };

  const dotClass =
    status === 'connected'
      ? 'bg-[#27a644]'
      : status === 'connecting'
        ? 'bg-[#f0bf00]'
        : status === 'error'
          ? 'bg-[#eb5757]'
          : 'bg-[#62666d]';

  const statusLabel =
    status === 'connected'
      ? 'Connected'
      : status === 'connecting'
        ? 'Connecting...'
        : status === 'error'
          ? 'Error'
          : 'Disconnected';

  const targetOs = (termInfo?.os || os || '').toLowerCase();
  const transportLabel =
    termInfo?.transport === 'ssh'
      ? 'SSH'
      : targetOs === 'windows'
        ? 'PowerShell ConPTY'
        : 'Agent PTY';
  const targetSubtitle = deviceName
    ? `${deviceName}${targetOs ? ` · ${formatOsLabel(targetOs)}` : ''} · ${transportLabel}`
    : host && port
      ? `${user}@${host}:${port}`
      : transportLabel;

  return (
    <section
      aria-label={`${deviceName || host || 'Device'} Terminal`}
      className={
        fullscreen
          ? 'fixed inset-0 z-50 flex flex-col bg-[#08090a] p-2 sm:p-4 pb-[max(0.75rem,env(safe-area-inset-bottom))]'
          : 'surface-card overflow-hidden flex flex-col'
      }
    >
      <div
        className={
          fullscreen
            ? 'flex flex-col flex-1 min-h-0 rounded-xl border border-[#23252a] bg-[#0f1011] overflow-hidden'
            : 'flex flex-col'
        }
      >
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#23252a] bg-[#141516] px-3.5 py-2.5">
          <div className="flex items-center gap-2.5 min-w-0">
            <IconTerminal className="size-4 text-[#8a8f98]" />
            <span className="inline-flex items-center gap-1.5 font-mono text-xs text-[#f7f8f8]">
              <span className={`size-2 rounded-full ${dotClass}`} aria-hidden="true" />
              <span>{statusLabel}</span>
            </span>
            <span className="hidden sm:inline font-mono text-xs text-[#8a8f98] truncate">
              {targetSubtitle}
            </span>
            <span className="font-mono text-[11px] text-[#62666d] tabular-nums">
              {dims.cols}×{dims.rows}
            </span>
          </div>

          <div className="flex items-center gap-1.5">
            {status === 'connected' || status === 'connecting' ? (
              <button
                type="button"
                onClick={disconnectWS}
                aria-label="Disconnect SSH session"
                title="Disconnect"
                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-xs text-[#d0d6e0] hover:bg-[#1c1c1f]"
              >
                <IconStop className="size-3.5" />
                <span className="hidden sm:inline">Disconnect</span>
              </button>
            ) : (
              <button
                type="button"
                onClick={handleReconnect}
                aria-label="Reconnect SSH session"
                title="Reconnect"
                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#5e6ad2] bg-[#1c1c1f] px-2.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#262830]"
              >
                <IconRefresh className="size-3.5" />
                <span>Reconnect</span>
              </button>
            )}

            <button
              type="button"
              onClick={handleClear}
              aria-label="Clear terminal screen"
              title="Clear screen"
              className="tap-target inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#1c1c1f]"
            >
              <IconTrash className="size-3.5" />
            </button>

            <button
              type="button"
              onClick={() => setFullscreen((v) => !v)}
              aria-label={fullscreen ? 'Exit fullscreen terminal' : 'Expand terminal fullscreen'}
              title={fullscreen ? 'Exit fullscreen' : 'Fullscreen'}
              className="tap-target inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#1c1c1f]"
            >
              {fullscreen ? <IconMinimize className="size-3.5" /> : <IconMaximize className="size-3.5" />}
            </button>
          </div>
        </div>

        {(status === 'error' || status === 'disconnected') && (
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#23252a] bg-[#141516]/80 px-3.5 py-2 text-xs">
            <span className={status === 'error' ? 'text-[#eb5757]' : 'text-[#8a8f98]'}>
              {errorMsg ?? 'SSH session disconnected.'}
            </span>
            <button
              type="button"
              onClick={handleReconnect}
              className="text-[#4ea7fc] font-medium hover:underline"
            >
              Reconnect session
            </button>
          </div>
        )}

        <div
          ref={hostRef}
          onClick={() => termRef.current?.focus()}
          className={
            fullscreen
              ? 'ops-xterm-host flex-1 min-h-0 w-full bg-[#09090a]'
              : 'ops-xterm-host h-[380px] sm:h-[460px] lg:h-[520px] w-full bg-[#09090a]'
          }
        />

        <div
          className="flex items-center gap-1.5 overflow-x-auto border-t border-[#23252a] bg-[#141516] px-2.5 py-2"
          aria-label="Quick terminal keys"
        >
          {QUICK_KEYS.map((item) => {
            const activeCtrl = Boolean(item.toggleCtrl && ctrlSticky);
            return (
              <button
                key={item.label}
                type="button"
                title={item.title}
                aria-label={item.title}
                aria-pressed={item.toggleCtrl ? ctrlSticky : undefined}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => handleQuickKey(item)}
                className={`min-h-[36px] min-w-[38px] shrink-0 rounded-md border px-2.5 font-mono text-xs transition-colors ${
                  activeCtrl
                    ? 'border-[#5e6ad2] bg-[#5e6ad2]/25 text-[#f7f8f8]'
                    : 'border-[#23252a] bg-[#0f1011] text-[#d0d6e0] hover:bg-[#1c1c1f]'
                }`}
              >
                {item.label}
              </button>
            );
          })}
        </div>
      </div>
    </section>
  );
}
