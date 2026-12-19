import { memo, useCallback, useEffect, useRef, useState } from 'react';
import RFB from '@novnc/novnc';
import { cancelAgentSession } from '../lib/agentApi';
import type { DesktopTargetHighlight } from '../lib/types';
import { AgentChatPanel, type AgentChatPanelHandle } from './AgentChatPanel';
import {
  IconArrowDown,
  IconArrowLeft,
  IconArrowRight,
  IconArrowUp,
  IconClose,
  IconLaptop,
  IconMaximize,
  IconMinimize,
  IconRefresh,
  IconSliders,
  IconSparkles,
  IconStop,
  IconStopFilled,
} from './Icons';

interface VncViewerPanelProps {
  deviceId?: string;
  deviceName: string;
  deviceOs?: string;
  agentOnline: boolean;
  wsPath?: string;
  statusPath?: string;
}

type VncConnState = 'idle' | 'connecting' | 'credentials' | 'connected' | 'disconnected' | 'error';

interface VncStatusResponse {
  available?: boolean;
  connected?: boolean;
  macConnected?: boolean;
  vncAvailable?: boolean;
  reason?: string;
}

interface CanvasRect {
  left: number;
  top: number;
  width: number;
  height: number;
}

const SESSION_CRED_KEY = 'opsdeck:vnc:creds';
const CTRL_KEYSYM = 0xffe3;
const CTRL_CODE = 'ControlLeft';
const SHIFT_KEYSYM = 0xffe1;
const SHIFT_CODE = 'ShiftLeft';
const SHIFTED_SYMBOLS = new Set('~!@#$%^&*()_+{}|:"<>?'.split(''));

function charToKeysym(ch: string): { keysym: number; code: string | null; shift: boolean } | null {
  if (ch === '\n' || ch === '\r') {
    return { keysym: 0xff0d, code: 'Enter', shift: false };
  }
  if (ch === '\t') {
    return { keysym: 0xff09, code: 'Tab', shift: false };
  }
  const cp = ch.codePointAt(0);
  if (cp === undefined || cp < 0x20) return null;
  if (cp >= 0x20 && cp <= 0x7e) {
    const shift = (cp >= 0x41 && cp <= 0x5a) || SHIFTED_SYMBOLS.has(ch);
    return { keysym: cp, code: null, shift };
  }
  if (cp >= 0xa0 && cp <= 0xff) {
    return { keysym: cp, code: null, shift: false };
  }
  return { keysym: 0x01000000 | cp, code: null, shift: false };
}

const QUICK_KEYS: { label: string; title: string; keysym: number; code: string; mod?: number }[] = [
  { label: 'Bksp', title: 'Backspace key', keysym: 0xff08, code: 'Backspace' },
  { label: 'Return', title: 'Return / Enter key', keysym: 0xff0d, code: 'Enter' },
  { label: 'Tab', title: 'Tab key', keysym: 0xff09, code: 'Tab' },
  { label: 'Spotlight', title: 'Send Command+Space', keysym: 0x0020, code: 'Space', mod: 0xffeb },
];

const ARROW_KEYS: { id: 'left' | 'up' | 'down' | 'right'; label: string; title: string; keysym: number; code: string }[] = [
  { id: 'left', label: 'Arrow Left', title: 'Left arrow', keysym: 0xff51, code: 'ArrowLeft' },
  { id: 'up', label: 'Arrow Up', title: 'Up arrow', keysym: 0xff52, code: 'ArrowUp' },
  { id: 'down', label: 'Arrow Down', title: 'Down arrow', keysym: 0xff54, code: 'ArrowDown' },
  { id: 'right', label: 'Arrow Right', title: 'Right arrow', keysym: 0xff53, code: 'ArrowRight' },
];

function ArrowKeyIcon({ id }: { id: (typeof ARROW_KEYS)[number]['id'] }) {
  switch (id) {
    case 'left':
      return <IconArrowLeft className="size-4" />;
    case 'up':
      return <IconArrowUp className="size-4" />;
    case 'down':
      return <IconArrowDown className="size-4" />;
    case 'right':
      return <IconArrowRight className="size-4" />;
  }
}

function clamp01(val: number): number {
  if (!Number.isFinite(val)) return 0;
  return Math.max(0, Math.min(1, val));
}

function VncViewerPanelInner({
  deviceId,
  deviceName,
  deviceOs = 'darwin',
  agentOnline,
  wsPath,
  statusPath,
}: VncViewerPanelProps) {
  const resolvedWsPath =
    wsPath || (deviceId ? `/ws/devices/${encodeURIComponent(deviceId)}/vnc` : '/ws/local/vnc');
  const resolvedStatusPath =
    statusPath || (deviceId ? `/api/devices/${encodeURIComponent(deviceId)}/vnc/status` : '/api/local/vnc/status');
  const isDarwin = deviceOs.toLowerCase() === 'darwin';
  const isWindows = deviceOs.toLowerCase() === 'windows';
  const panelRef = useRef<HTMLElement | null>(null);
  const displayContainerRef = useRef<HTMLDivElement | null>(null);
  const screenRef = useRef<HTMLDivElement | null>(null);
  const rfbRef = useRef<RFB | null>(null);
  const chatPanelRef = useRef<AgentChatPanelHandle | null>(null);
  const enteredNativeFsRef = useRef(false);
  const ctrlHeldRef = useRef(false);
  const feedbackTimerRef = useRef<number | null>(null);

  const [bridgeStatus, setBridgeStatus] = useState<VncStatusResponse | null>(null);
  const [connState, setConnState] = useState<VncConnState>('idle');
  const [statusError, setStatusError] = useState<string | null>(null);
  const [desktopName, setDesktopName] = useState<string>('');
  const [requiredFields, setRequiredFields] = useState<string[]>(['username', 'password']);

  const [username, setUsername] = useState<string>(() => {
    try {
      const saved = sessionStorage.getItem(SESSION_CRED_KEY);
      if (saved) {
        const parsed = JSON.parse(saved) as { username?: string };
        return parsed.username ?? '';
      }
    } catch {
      // ignore storage errors
    }
    return '';
  });
  const [password, setPassword] = useState<string>(() => {
    try {
      const saved = sessionStorage.getItem(SESSION_CRED_KEY);
      if (saved) {
        const parsed = JSON.parse(saved) as { password?: string };
        return parsed.password ?? '';
      }
    } catch {
      // ignore storage errors
    }
    return '';
  });
  const [rememberTab, setRememberTab] = useState<boolean>(() => {
    try {
      return sessionStorage.getItem(SESSION_CRED_KEY) !== null;
    } catch {
      return false;
    }
  });

  const [viewOnly, setViewOnly] = useState(false);
  const [scaleViewport, setScaleViewport] = useState(true);
  const [fullscreen, setFullscreen] = useState(false);
  const [hudVisible, setHudVisible] = useState(true);
  const [ctrlHeld, setCtrlHeld] = useState(false);
  const [textDraft, setTextDraft] = useState('');
  const [sendingText, setSendingText] = useState(false);
  const [sendFeedback, setSendFeedback] = useState<string | null>(null);

  // Copilot overlay state (closed by default on initial connect)
  const [agentOpen, setAgentOpen] = useState(false);
  const [agentMounted, setAgentMounted] = useState(false);
  const [agentBusy, setAgentBusy] = useState(false);
  const [busySessionId, setBusySessionId] = useState<string | null>(null);
  const [desktopTarget, setDesktopTarget] = useState<DesktopTargetHighlight | null>(null);
  const [canvasRect, setCanvasRect] = useState<CanvasRect | null>(null);

  const releaseCtrl = useCallback((sendUp: boolean) => {
    if (!ctrlHeldRef.current) return;
    ctrlHeldRef.current = false;
    setCtrlHeld(false);
    if (sendUp && rfbRef.current) {
      try {
        rfbRef.current.sendKey(CTRL_KEYSYM, CTRL_CODE, false);
      } catch {
        // ignore release error
      }
    }
  }, []);

  const checkBridgeStatus = useCallback(async () => {
    if (!agentOnline) {
      setBridgeStatus({
        connected: false,
        available: false,
        reason: `${deviceName} agent is currently offline.`,
      });
      return;
    }
    try {
      const res = await fetch(resolvedStatusPath, { credentials: 'include' });
      if (!res.ok) return;
      const data = (await res.json()) as VncStatusResponse;
      setBridgeStatus(data);
    } catch {
      // ignore transient network error
    }
  }, [agentOnline, deviceName, resolvedStatusPath]);

  useEffect(() => {
    void checkBridgeStatus();
  }, [checkBridgeStatus]);

  const disconnectVNC = useCallback(() => {
    releaseCtrl(true);
    const rfb = rfbRef.current;
    rfbRef.current = null;
    if (rfb) {
      try {
        rfb.disconnect();
      } catch {
        // ignore disconnect errors
      }
    }
    setDesktopName('');
    setConnState('disconnected');
    setCanvasRect(null);
  }, [releaseCtrl]);

  useEffect(() => {
    if (rfbRef.current) {
      disconnectVNC();
    }
    setStatusError(null);
    setConnState('idle');
  }, [resolvedWsPath, disconnectVNC]);

  useEffect(() => {
    return () => {
      if (feedbackTimerRef.current !== null) {
        window.clearTimeout(feedbackTimerRef.current);
        feedbackTimerRef.current = null;
      }
      releaseCtrl(true);
      const rfb = rfbRef.current;
      rfbRef.current = null;
      if (rfb) {
        try {
          rfb.disconnect();
        } catch {
          // ignore
        }
      }
    };
  }, [releaseCtrl]);

  const updateCanvasRect = useCallback(() => {
    const host = displayContainerRef.current;
    const screen = screenRef.current;
    if (!host || !screen) {
      setCanvasRect(null);
      return;
    }
    const canvas = screen.querySelector('canvas');
    if (!canvas) {
      setCanvasRect(null);
      return;
    }
    const hostBox = host.getBoundingClientRect();
    const canvasBox = canvas.getBoundingClientRect();
    if (canvasBox.width <= 0 || canvasBox.height <= 0) {
      setCanvasRect(null);
      return;
    }
    const next: CanvasRect = {
      left: canvasBox.left - hostBox.left,
      top: canvasBox.top - hostBox.top,
      width: canvasBox.width,
      height: canvasBox.height,
    };
    setCanvasRect((prev) => {
      if (
        prev &&
        Math.abs(prev.left - next.left) < 0.5 &&
        Math.abs(prev.top - next.top) < 0.5 &&
        Math.abs(prev.width - next.width) < 0.5 &&
        Math.abs(prev.height - next.height) < 0.5
      ) {
        return prev;
      }
      return next;
    });
  }, []);

  // Track the actual rendered noVNC <canvas> bounding rect via ResizeObserver + MutationObserver
  useEffect(() => {
    const host = displayContainerRef.current;
    const screen = screenRef.current;
    if (!host || !screen) return;

    let observedCanvas: HTMLCanvasElement | null = null;
    const resizeObs =
      typeof ResizeObserver !== 'undefined'
        ? new ResizeObserver(() => {
            updateCanvasRect();
          })
        : null;

    const attachCanvasObserver = () => {
      const nextCanvas = screen.querySelector('canvas');
      if (nextCanvas !== observedCanvas) {
        if (observedCanvas && resizeObs) {
          resizeObs.unobserve(observedCanvas);
        }
        observedCanvas = nextCanvas;
        if (observedCanvas && resizeObs) {
          resizeObs.observe(observedCanvas);
        }
      }
      updateCanvasRect();
    };

    resizeObs?.observe(host);
    resizeObs?.observe(screen);
    attachCanvasObserver();

    const mutObs =
      typeof MutationObserver !== 'undefined'
        ? new MutationObserver(() => {
            attachCanvasObserver();
          })
        : null;
    mutObs?.observe(screen, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ['style', 'width', 'height'],
    });

    window.addEventListener('resize', updateCanvasRect);
    return () => {
      window.removeEventListener('resize', updateCanvasRect);
      mutObs?.disconnect();
      resizeObs?.disconnect();
    };
  }, [updateCanvasRect]);

  useEffect(() => {
    const raf = window.requestAnimationFrame(() => {
      updateCanvasRect();
    });
    return () => window.cancelAnimationFrame(raf);
  }, [connState, fullscreen, scaleViewport, desktopTarget, updateCanvasRect]);

  const toggleFullscreen = useCallback(() => {
    setFullscreen((prev) => {
      const next = !prev;
      if (next) {
        if (connState === 'connected') {
          setHudVisible(false);
        }
        try {
          const el = panelRef.current;
          if (el?.requestFullscreen && !document.fullscreenElement) {
            void el
              .requestFullscreen()
              .then(() => {
                enteredNativeFsRef.current = true;
              })
              .catch(() => {});
          }
        } catch {
          // fall back to CSS viewport fullscreen cleanly (e.g. iOS Safari)
        }
      } else {
        setHudVisible(true);
        try {
          if (document.fullscreenElement) {
            void document.exitFullscreen().catch(() => {});
          }
        } catch {
          // ignore
        }
        enteredNativeFsRef.current = false;
      }
      return next;
    });
  }, [connState]);

  useEffect(() => {
    const onFsChange = () => {
      if (document.fullscreenElement === panelRef.current) {
        enteredNativeFsRef.current = true;
      } else if (!document.fullscreenElement && enteredNativeFsRef.current) {
        enteredNativeFsRef.current = false;
        setFullscreen(false);
        setHudVisible(true);
      }
    };
    document.addEventListener('fullscreenchange', onFsChange);
    return () => document.removeEventListener('fullscreenchange', onFsChange);
  }, []);

  useEffect(() => {
    if (!fullscreen) {
      document.body.style.overflow = '';
      setHudVisible(true);
    } else {
      document.body.style.overflow = 'hidden';
    }
    const raf = window.requestAnimationFrame(() => {
      window.dispatchEvent(new Event('resize'));
    });
    return () => {
      window.cancelAnimationFrame(raf);
      document.body.style.overflow = '';
    };
  }, [fullscreen]);

  useEffect(() => {
    if (!fullscreen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      const tag = document.activeElement?.tagName;
      if (e.key === 'Escape' && tag !== 'INPUT' && tag !== 'TEXTAREA' && tag !== 'SELECT') {
        toggleFullscreen();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [fullscreen, toggleFullscreen]);

  useEffect(() => {
    if (viewOnly) {
      releaseCtrl(true);
    }
    if (rfbRef.current) {
      rfbRef.current.viewOnly = viewOnly;
    }
  }, [releaseCtrl, viewOnly]);

  useEffect(() => {
    if (rfbRef.current) {
      rfbRef.current.scaleViewport = scaleViewport;
    }
  }, [scaleViewport]);

  const persistTabCreds = (userVal: string, passVal: string, save: boolean) => {
    try {
      if (save) {
        sessionStorage.setItem(SESSION_CRED_KEY, JSON.stringify({ username: userVal, password: passVal }));
      } else {
        sessionStorage.removeItem(SESSION_CRED_KEY);
      }
    } catch {
      // ignore
    }
  };

  const handleConnect = (e?: React.FormEvent) => {
    e?.preventDefault();
    if (!agentOnline) {
      setStatusError(`${deviceName} agent must be online to open a Remote Desktop session.`);
      setConnState('error');
      return;
    }

    persistTabCreds(username, password, rememberTab);

    // If waiting mid-handshake at credentialsrequired, submit directly on existing RFB instance.
    if (connState === 'credentials' && rfbRef.current) {
      setStatusError(null);
      setConnState('connecting');
      rfbRef.current.sendCredentials({
        ...(username.trim() ? { username: username.trim() } : {}),
        password,
      });
      return;
    }

    const container = screenRef.current;
    if (!container) return;

    if (rfbRef.current) {
      try {
        rfbRef.current.disconnect();
      } catch {
        // ignore
      }
      rfbRef.current = null;
    }

    setStatusError(null);
    setDesktopName('');
    setConnState('connecting');

    const wsProto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsURL = `${wsProto}//${window.location.host}${resolvedWsPath}`;

    const creds: { username?: string; password?: string } = {};
    if (username.trim()) creds.username = username.trim();
    if (password) creds.password = password;

    const rfb = new RFB(container, wsURL, {
      credentials: Object.keys(creds).length > 0 ? creds : undefined,
      wsProtocols: ['binary'],
    });
    rfb.viewOnly = viewOnly;
    rfb.scaleViewport = scaleViewport;
    rfb.clipViewport = false;
    rfb.qualityLevel = 6;
    rfb.compressionLevel = 2;
    rfb.background = '#08090a';
    rfbRef.current = rfb;

    rfb.addEventListener('connect', () => {
      if (rfbRef.current !== rfb) return;
      setConnState('connected');
      setStatusError(null);
      updateCanvasRect();
    });

    rfb.addEventListener('desktopname', (ev) => {
      if (rfbRef.current !== rfb) return;
      setDesktopName(ev.detail.name);
      updateCanvasRect();
    });

    rfb.addEventListener('credentialsrequired', (ev) => {
      if (rfbRef.current !== rfb) return;
      const types = ev.detail?.types?.length ? ev.detail.types : ['password'];
      setRequiredFields(types);
      setConnState('credentials');
      setStatusError(
        isDarwin
          ? 'Enter macOS Screen Sharing credentials to unlock display.'
          : 'Enter VNC credentials to unlock display.',
      );
    });

    rfb.addEventListener('securityfailure', (ev) => {
      if (rfbRef.current !== rfb) return;
      setStatusError(ev.detail?.reason || 'Authentication failed. Check your username or VNC password.');
      setConnState('error');
    });

    rfb.addEventListener('disconnect', (ev) => {
      if (rfbRef.current !== rfb) return;
      releaseCtrl(false);
      rfbRef.current = null;
      setDesktopName('');
      setCanvasRect(null);
      if (!ev.detail.clean) {
        setStatusError((prev) => prev ?? 'Remote Desktop stream closed unexpectedly.');
        setConnState('error');
      } else {
        setConnState((prev) => (prev === 'error' ? 'error' : 'disconnected'));
      }
    });
  };

  const handleSendText = async (e: React.FormEvent) => {
    e.preventDefault();
    const rfb = rfbRef.current;
    if (!rfb || connState !== 'connected' || viewOnly || sendingText || !textDraft) return;

    releaseCtrl(true);
    const normalized = textDraft.replace(/\r\n/g, '\n');
    const chars = Array.from(normalized);

    setSendingText(true);
    try {
      for (const ch of chars) {
        if (rfbRef.current !== rfb) break;
        const mapped = charToKeysym(ch);
        if (!mapped) continue;
        if (mapped.shift) {
          rfb.sendKey(SHIFT_KEYSYM, SHIFT_CODE, true);
        }
        rfb.sendKey(mapped.keysym, mapped.code, true);
        rfb.sendKey(mapped.keysym, mapped.code, false);
        if (mapped.shift) {
          rfb.sendKey(SHIFT_KEYSYM, SHIFT_CODE, false);
        }
        await new Promise((resolve) => window.setTimeout(resolve, 12));
      }

      if (rfbRef.current === rfb) {
        setTextDraft('');
        setSendFeedback('Sent');
        if (feedbackTimerRef.current !== null) {
          window.clearTimeout(feedbackTimerRef.current);
        }
        feedbackTimerRef.current = window.setTimeout(() => {
          setSendFeedback(null);
          feedbackTimerRef.current = null;
        }, 1400);
      }
    } finally {
      setSendingText(false);
    }
  };

  const handleToggleCtrl = () => {
    const rfb = rfbRef.current;
    if (!rfb || connState !== 'connected' || viewOnly) return;
    if (ctrlHeldRef.current) {
      releaseCtrl(true);
      return;
    }
    ctrlHeldRef.current = true;
    setCtrlHeld(true);
    rfb.sendKey(CTRL_KEYSYM, CTRL_CODE, true);
  };

  const handleSendKey = (item: { keysym: number; code: string; mod?: number }) => {
    const rfb = rfbRef.current;
    if (!rfb || connState !== 'connected' || viewOnly) return;
    if (item.mod) {
      releaseCtrl(true);
      rfb.sendKey(item.mod, 'MetaLeft', true);
      rfb.sendKey(item.keysym, item.code, true);
      rfb.sendKey(item.keysym, item.code, false);
      rfb.sendKey(item.mod, 'MetaLeft', false);
      return;
    }
    rfb.sendKey(item.keysym, item.code, true);
    rfb.sendKey(item.keysym, item.code, false);
    if (ctrlHeldRef.current) {
      releaseCtrl(true);
    }
  };

  const toggleAgentSidebar = useCallback(() => {
    setAgentOpen((prev) => {
      const next = !prev;
      if (next) {
        setAgentMounted(true);
        chatPanelRef.current?.refreshSessions();
      }
      return next;
    });
  }, []);

  const handleCloseAgentSidebar = useCallback(() => {
    setAgentOpen(false);
  }, []);

  const handleDesktopTarget = useCallback((target: DesktopTargetHighlight | null) => {
    setDesktopTarget(target && target.phase !== 'clear' ? target : null);
  }, []);

  const handleBusyChange = useCallback((busy: boolean, sid: string | null) => {
    setAgentBusy(busy);
    setBusySessionId(sid);
    if (!busy) {
      setDesktopTarget(null);
    }
  }, []);

  const handleEmergencyStop = useCallback(() => {
    if (busySessionId) {
      void cancelAgentSession(busySessionId).catch(() => {});
    }
    chatPanelRef.current?.stop();
    setDesktopTarget(null);
  }, [busySessionId]);

  const showConnectForm = connState !== 'connected' && connState !== 'connecting';
  const bridgeConnected = bridgeStatus
    ? (bridgeStatus.connected ?? bridgeStatus.macConnected ?? agentOnline)
    : agentOnline;
  const bridgeVncAvailable = bridgeStatus
    ? (bridgeStatus.available ?? bridgeStatus.vncAvailable ?? false)
    : true;
  const vncUnavailable = bridgeStatus !== null && (!bridgeConnected || !bridgeVncAvailable);
  const showHud = !fullscreen || hudVisible || showConnectForm;

  useEffect(() => {
    if (showConnectForm && !hudVisible) {
      setHudVisible(true);
    }
  }, [showConnectForm, hudVisible]);

  const dotClass =
    connState === 'connected'
      ? 'bg-[#27a644]'
      : connState === 'connecting' || connState === 'credentials'
        ? 'bg-[#f0bf00]'
        : connState === 'error'
          ? 'bg-[#eb5757]'
          : 'bg-[#62666d]';

  const stateLabel =
    connState === 'connected'
      ? 'Connected'
      : connState === 'connecting'
        ? 'Connecting...'
        : connState === 'credentials'
          ? 'Auth Required'
          : connState === 'error'
            ? 'Error'
            : connState === 'disconnected'
              ? 'Disconnected'
              : 'Ready';

  const highlightBounds = desktopTarget?.boundsNorm;
  const highlightColor = desktopTarget?.phase === 'confirm_pending' ? '#f2c94c' : '#5e6ad2';
  const highlightTag = desktopTarget?.label || desktopTarget?.action || '';

  return (
    <section
      ref={panelRef}
      aria-label={`${deviceName} Remote Desktop (noVNC)`}
      className={
        fullscreen
          ? 'fixed inset-0 z-50 h-dvh w-screen bg-[#08090a] overflow-hidden'
          : 'surface-card overflow-hidden flex flex-col'
      }
    >
      <div className={fullscreen ? 'relative h-full w-full overflow-hidden' : 'flex flex-col'}>
        {showHud && (
          <div
            className={
              fullscreen
                ? 'absolute top-0 inset-x-0 z-20 flex flex-wrap items-center justify-between gap-2 border-b border-[#23252a] bg-[#0f1011]/92 backdrop-blur-sm pt-[max(0.5rem,env(safe-area-inset-top))] pb-2 pl-[max(0.75rem,env(safe-area-inset-left))] pr-[max(0.75rem,env(safe-area-inset-right))]'
                : 'flex flex-wrap items-center justify-between gap-2 border-b border-[#23252a] bg-[#141516] px-3.5 py-2.5'
            }
          >
            <div className="flex items-center gap-2.5 min-w-0">
              <IconLaptop className="size-4 text-[#8a8f98]" />
              <span className="inline-flex items-center gap-1.5 font-mono text-xs text-[#f7f8f8]">
                <span className={`size-2 rounded-full ${dotClass}`} aria-hidden="true" />
                <span>{stateLabel}</span>
              </span>
              <span className="hidden sm:inline font-mono text-xs text-[#8a8f98] truncate">
                {desktopName || deviceName} · VNC :5900 via agent
              </span>
            </div>

            <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={toggleAgentSidebar}
                aria-pressed={agentOpen}
                aria-label={agentOpen ? 'Close Agent sidebar' : 'Open Agent sidebar'}
                className={`tap-target inline-flex items-center gap-1.5 rounded-md border px-2.5 text-xs font-medium transition-colors ${
                  agentOpen
                    ? 'border-[#5e6ad2] bg-[#5e6ad2]/20 text-[#f7f8f8]'
                    : 'border-[#23252a] bg-[#0f1011] text-[#d0d6e0] hover:bg-[#1c1c1f]'
                }`}
              >
                <IconSparkles className="size-3.5" />
                <span>Agent</span>
                {agentBusy && (
                  <span className="size-1.5 rounded-full bg-[#5e6ad2] animate-pulse" aria-hidden="true" />
                )}
              </button>

              <button
                type="button"
                onClick={() => setViewOnly((v) => !v)}
                aria-pressed={viewOnly}
                aria-label={viewOnly ? 'Switch to interactive control' : 'Switch to view-only mode'}
                className={`tap-target rounded-md border px-2.5 text-xs transition-colors ${
                  viewOnly
                    ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                    : 'border-[#23252a] bg-[#0f1011] text-[#d0d6e0] hover:bg-[#1c1c1f]'
                }`}
              >
                {viewOnly ? 'View-only' : 'Interactive'}
              </button>

              <button
                type="button"
                onClick={() => setScaleViewport((v) => !v)}
                aria-pressed={scaleViewport}
                aria-label={scaleViewport ? 'Switch to 1:1 native scale' : 'Fit display to viewport'}
                className="tap-target rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 font-mono text-xs text-[#d0d6e0] hover:bg-[#1c1c1f]"
              >
                {scaleViewport ? 'Fit' : '1:1'}
              </button>

              {connState === 'connected' || connState === 'connecting' ? (
                <button
                  type="button"
                  onClick={disconnectVNC}
                  aria-label="Disconnect Remote Desktop"
                  className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-xs text-[#d0d6e0] hover:bg-[#1c1c1f]"
                >
                  <IconStop className="size-3.5" />
                  <span className="hidden sm:inline">Disconnect</span>
                </button>
              ) : (
                <button
                  type="button"
                  onClick={() => void checkBridgeStatus()}
                  aria-label="Refresh VNC availability"
                  title="Check VNC status"
                  className="tap-target inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  <IconRefresh className="size-3.5" />
                </button>
              )}

              {fullscreen && !showConnectForm && (
                <button
                  type="button"
                  onClick={() => setHudVisible(false)}
                  aria-label="Hide controls"
                  title="Hide controls"
                  className="tap-target inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  <IconClose className="size-3.5" />
                </button>
              )}

              <button
                type="button"
                onClick={toggleFullscreen}
                aria-label={fullscreen ? 'Exit fullscreen desktop' : 'Expand desktop fullscreen'}
                title={fullscreen ? 'Exit fullscreen' : 'Fullscreen'}
                className="tap-target inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#1c1c1f]"
              >
                {fullscreen ? <IconMinimize className="size-3.5" /> : <IconMaximize className="size-3.5" />}
              </button>
            </div>
          </div>
        )}

        <div
          ref={displayContainerRef}
          className={
            fullscreen
              ? 'absolute inset-0 h-full w-full bg-[#08090a]'
              : showConnectForm
                ? 'relative min-h-[400px] sm:min-h-[520px] lg:min-h-[600px] w-full bg-[#08090a] overflow-hidden'
                : 'relative h-[400px] sm:h-[520px] lg:h-[600px] w-full bg-[#08090a] overflow-hidden'
          }
        >
          <div ref={screenRef} className={showConnectForm && !fullscreen ? 'absolute inset-0 h-full w-full' : 'h-full w-full'} />

          {/* Live SVG Target Highlight Overlay aligned to rendered noVNC <canvas> */}
          {highlightBounds && canvasRect && (
            <div className="pointer-events-none absolute inset-0 z-20 overflow-hidden" aria-hidden="true">
              <div
                className="absolute"
                style={{
                  left: `${canvasRect.left}px`,
                  top: `${canvasRect.top}px`,
                  width: `${canvasRect.width}px`,
                  height: `${canvasRect.height}px`,
                }}
              >
                {(() => {
                  const nx = clamp01(highlightBounds.x);
                  const ny = clamp01(highlightBounds.y);
                  const nw = clamp01(Math.min(1 - nx, highlightBounds.w));
                  const nh = clamp01(Math.min(1 - ny, highlightBounds.h));
                  const bx = nx * canvasRect.width;
                  const by = ny * canvasRect.height;
                  const bw = Math.max(12, nw * canvasRect.width);
                  const bh = Math.max(12, nh * canvasRect.height);
                  const corner = Math.min(12, bw / 3, bh / 3);
                  const labelTop = by >= 26 ? by - 24 : Math.min(canvasRect.height - 24, by + bh + 4);
                  const labelLeft = Math.max(4, Math.min(canvasRect.width - 180, bx));

                  return (
                    <>
                      <svg
                        width={canvasRect.width}
                        height={canvasRect.height}
                        viewBox={`0 0 ${canvasRect.width} ${canvasRect.height}`}
                        className="block w-full h-full"
                      >
                        <rect
                          x={bx}
                          y={by}
                          width={bw}
                          height={bh}
                          rx={4}
                          fill={highlightColor}
                          fillOpacity={0.14}
                          stroke={highlightColor}
                          strokeWidth={2}
                        />
                        <path
                          d={`M${bx},${by + corner} V${by} H${bx + corner} M${bx + bw - corner},${by} H${bx + bw} V${by + corner} M${bx},${by + bh - corner} V${by + bh} H${bx + corner} M${bx + bw - corner},${by + bh} H${bx + bw} V${by + bh - corner}`}
                          fill="none"
                          stroke={highlightColor}
                          strokeWidth={3}
                          strokeLinecap="round"
                          strokeLinejoin="round"
                        />
                      </svg>
                      {highlightTag && (
                        <div
                          style={{
                            left: `${labelLeft}px`,
                            top: `${labelTop}px`,
                            borderColor: highlightColor,
                          }}
                          className="absolute inline-flex items-center gap-1.5 rounded border bg-[#08090a]/92 px-2 py-0.5 font-mono text-[11px] font-medium text-[#f7f8f8] shadow-md max-w-[240px] truncate"
                        >
                          <span
                            className="size-1.5 rounded-full shrink-0"
                            style={{ backgroundColor: highlightColor }}
                          />
                          <span className="truncate">
                            {desktopTarget?.phase === 'confirm_pending' ? `Confirm: ${highlightTag}` : highlightTag}
                          </span>
                        </div>
                      )}
                    </>
                  );
                })()}
              </div>
            </div>
          )}

          {/* Floating Emergency STOP Agent Pill */}
          {agentBusy && (
            <button
              type="button"
              onClick={handleEmergencyStop}
              aria-label="Emergency stop agent"
              className={`tap-target absolute left-1/2 -translate-x-1/2 z-30 inline-flex items-center gap-2 rounded-full border border-[#eb5757]/65 bg-[#0f1011]/95 px-3.5 text-xs font-semibold text-[#eb5757] shadow-lg backdrop-blur-sm hover:bg-[#eb5757]/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[#eb5757] ${
                fullscreen && hudVisible ? 'top-14' : 'top-3'
              }`}
            >
              <IconStopFilled className="size-3.5" />
              <span>STOP Agent</span>
            </button>
          )}

          {showConnectForm && (
            <div
              className={
                fullscreen
                  ? 'absolute inset-0 z-10 flex items-start justify-center bg-[#08090a]/92 px-4 pt-16 pb-4 overflow-y-auto'
                  : 'relative z-10 flex min-h-[400px] sm:min-h-[520px] lg:min-h-[600px] items-center justify-center bg-[#08090a]/92 p-4 sm:p-6'
              }
            >
              <form
                onSubmit={handleConnect}
                className={
                  fullscreen
                    ? 'my-auto w-full max-w-sm sm:max-w-lg rounded-xl border border-[#23252a] bg-[#0f1011] p-4 space-y-3'
                    : 'w-full max-w-sm rounded-xl border border-[#23252a] bg-[#0f1011] p-5 space-y-4'
                }
              >
                <div className="space-y-1">
                  <h3 className="text-sm font-semibold text-[#f7f8f8]">Connect to {deviceName} Display</h3>
                  <p className="text-xs text-[#8a8f98]">
                    {isDarwin
                      ? 'Streams macOS Screen Sharing (port 5900) through the authenticated OpsDeck agent tunnel.'
                      : isWindows
                        ? 'Streams Windows TightVNC (port 5900) through the authenticated OpsDeck agent tunnel.'
                        : 'Streams VNC (port 5900) through the authenticated OpsDeck agent tunnel.'}
                  </p>
                </div>

                {vncUnavailable && (
                  <div className="rounded-lg border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2 text-xs text-[#f7f8f8]">
                    {bridgeStatus?.reason || 'VNC / Screen Sharing is unavailable on this device.'}
                  </div>
                )}

                {statusError && (
                  <div className="rounded-lg border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2 text-xs text-[#eb5757]">
                    {statusError}
                  </div>
                )}

                <div className={fullscreen && requiredFields.includes('username') ? 'grid grid-cols-1 sm:grid-cols-2 gap-3' : 'space-y-4'}>
                  {requiredFields.includes('username') && (
                    <div className="space-y-1.5">
                      <label htmlFor="vnc-username" className="block text-xs font-medium text-[#d0d6e0]">
                        {isDarwin ? 'macOS Username' : 'Username (optional)'}
                      </label>
                      <input
                        id="vnc-username"
                        type="text"
                        autoComplete="username"
                        value={username}
                        onChange={(e) => setUsername(e.target.value)}
                        placeholder={isDarwin ? 'Username (optional for VNC-only password)' : 'Optional username'}
                        className="w-full rounded-lg border border-[#23252a] bg-[#141516] px-3 py-2 text-base md:text-sm text-[#f7f8f8] placeholder:text-[#62666d]"
                      />
                    </div>
                  )}

                  <div className="space-y-1.5">
                    <label htmlFor="vnc-password" className="block text-xs font-medium text-[#d0d6e0]">
                      Password
                    </label>
                    <input
                      id="vnc-password"
                      type="password"
                      autoComplete="current-password"
                      value={password}
                      onChange={(e) => setPassword(e.target.value)}
                      placeholder={isDarwin ? 'macOS login or VNC Screen Sharing password' : 'VNC password'}
                      className="w-full rounded-lg border border-[#23252a] bg-[#141516] px-3 py-2 text-base md:text-sm text-[#f7f8f8] placeholder:text-[#62666d]"
                    />
                  </div>
                </div>

                <div className={fullscreen ? 'flex flex-col sm:flex-row sm:items-center sm:justify-between gap-3' : 'space-y-4'}>
                  <label className="flex items-center gap-2 text-xs text-[#8a8f98] select-none">
                    <input
                      type="checkbox"
                      checked={rememberTab}
                      onChange={(e) => setRememberTab(e.target.checked)}
                      className="size-4 rounded border-[#23252a] bg-[#141516] accent-[#5e6ad2]"
                    />
                    <span>Remember in this browser tab only</span>
                  </label>

                  <button
                    type="submit"
                    disabled={!agentOnline}
                    className={
                      fullscreen
                        ? 'btn-primary w-full sm:w-auto sm:min-w-[160px] text-sm cursor-pointer disabled:cursor-not-allowed'
                        : 'btn-primary w-full text-sm cursor-pointer disabled:cursor-not-allowed'
                    }
                  >
                    {connState === 'credentials' ? 'Unlock Display' : 'Connect Desktop'}
                  </button>
                </div>

                <p className="text-[11px] text-[#62666d] leading-relaxed">
                  {isDarwin
                    ? 'Enable on Mac: System Settings -> General -> Sharing -> Screen Sharing.'
                    : isWindows
                      ? 'Ensure TightVNC Server is running on 127.0.0.1:5900.'
                      : 'Ensure a VNC server is listening on localhost:5900.'}
                </p>
              </form>
            </div>
          )}

          {/* Right Overlay Agent Sidebar (absolute so opening/closing NEVER resizes the noVNC canvas) */}
          {agentMounted && (
            <aside
              aria-label="Agent copilot sidebar"
              aria-hidden={!agentOpen}
              inert={!agentOpen ? true : undefined}
              className={`absolute inset-y-0 right-0 z-30 w-[86vw] max-w-[340px] sm:w-[360px] sm:max-w-[360px] border-l border-[#23252a] bg-[#0f1011] shadow-2xl transition-transform duration-200 ease-out ${
                fullscreen ? 'pt-[env(safe-area-inset-top)] pb-[env(safe-area-inset-bottom)] pr-[env(safe-area-inset-right)]' : ''
              } ${agentOpen ? 'translate-x-0 opacity-100 pointer-events-auto' : 'translate-x-full opacity-0 pointer-events-none invisible'}`}
            >
              <AgentChatPanel
                ref={chatPanelRef}
                variant="sidebar"
                macOnline={agentOnline}
                macStatusLoaded
                activeDeviceId={deviceId}
                activeDeviceName={deviceName}
                activeDeviceOs={deviceOs}
                onDesktopTarget={handleDesktopTarget}
                onBusyChange={handleBusyChange}
                onClose={handleCloseAgentSidebar}
              />
            </aside>
          )}
        </div>

        {connState === 'connected' && (!fullscreen || hudVisible) && (
          <div
            className={
              fullscreen
                ? 'absolute bottom-0 inset-x-0 z-20 flex flex-wrap items-center justify-between gap-2 border-t border-[#23252a] bg-[#0f1011]/92 backdrop-blur-sm pt-2 pb-[max(0.5rem,env(safe-area-inset-bottom))] pl-[max(0.75rem,env(safe-area-inset-left))] pr-[max(0.75rem,env(safe-area-inset-right))]'
                : 'flex flex-wrap items-center justify-between gap-2 border-t border-[#23252a] bg-[#141516] px-3 py-2'
            }
          >
            <div className="flex items-center gap-1.5 overflow-x-auto max-w-full">
              <button
                type="button"
                title="Toggle Control modifier (e.g. Ctrl + Arrows)"
                aria-pressed={ctrlHeld}
                disabled={viewOnly}
                onClick={handleToggleCtrl}
                className={`min-h-[36px] shrink-0 touch-manipulation select-none rounded-md border px-2.5 font-mono text-xs transition-colors disabled:opacity-45 disabled:cursor-not-allowed ${
                  ctrlHeld
                    ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                    : 'border-[#23252a] bg-[#0f1011] text-[#d0d6e0] hover:bg-[#1c1c1f] active:bg-[#23252a]'
                }`}
              >
                Ctrl
              </button>

              {QUICK_KEYS.map((item) => (
                <button
                  key={item.label}
                  type="button"
                  title={item.title}
                  disabled={viewOnly}
                  onClick={() => handleSendKey(item)}
                  className="min-h-[36px] shrink-0 touch-manipulation select-none rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 font-mono text-xs text-[#d0d6e0] hover:bg-[#1c1c1f] active:bg-[#23252a] disabled:opacity-45 disabled:cursor-not-allowed"
                >
                  {item.label}
                </button>
              ))}

              <span className="h-5 w-px shrink-0 bg-[#23252a] mx-0.5" aria-hidden="true" />

              <div role="group" aria-label="Arrow keys" className="flex items-center gap-1 shrink-0">
                {ARROW_KEYS.map((item) => (
                  <button
                    key={item.id}
                    type="button"
                    aria-label={item.label}
                    title={item.title}
                    disabled={viewOnly}
                    onClick={() => handleSendKey(item)}
                    className="size-9 shrink-0 inline-flex items-center justify-center touch-manipulation select-none rounded-md border border-[#23252a] bg-[#0f1011] text-[#d0d6e0] hover:bg-[#1c1c1f] active:bg-[#23252a] disabled:opacity-45 disabled:cursor-not-allowed"
                  >
                    <ArrowKeyIcon id={item.id} />
                  </button>
                ))}
              </div>
            </div>

            <form onSubmit={(e) => void handleSendText(e)} className="flex items-center gap-1.5 min-w-0 flex-1 sm:flex-initial">
              <input
                type="text"
                value={textDraft}
                disabled={viewOnly || sendingText}
                onChange={(e) => setTextDraft(e.target.value)}
                placeholder={`Type text to ${deviceName}...`}
                aria-label={`Type text to ${deviceName}`}
                className="min-h-[36px] w-full sm:w-52 rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-base md:text-xs text-[#f7f8f8] placeholder:text-[#62666d] disabled:opacity-50"
              />
              <button
                type="submit"
                disabled={!textDraft || viewOnly || sendingText}
                className="min-h-[36px] shrink-0 rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] disabled:opacity-50"
              >
                {sendingText ? 'Sending...' : (sendFeedback ?? 'Send')}
              </button>
            </form>
          </div>
        )}

        {fullscreen && !hudVisible && !showConnectForm && !agentOpen && (
          <div className="fixed top-[max(0.5rem,env(safe-area-inset-top))] right-[max(0.5rem,env(safe-area-inset-right))] z-30 flex items-center gap-1.5">
            <button
              type="button"
              onClick={toggleAgentSidebar}
              aria-label="Open Agent sidebar"
              title="Open Agent copilot"
              className="tap-target inline-flex items-center gap-1.5 rounded-full border border-[#23252a] bg-[#0f1011]/80 px-3 text-xs font-medium text-[#d0d6e0] backdrop-blur-sm hover:bg-[#141516] hover:text-[#f7f8f8]"
            >
              <IconSparkles className="size-3.5" />
              <span>Agent</span>
              {agentBusy && (
                <span className="size-1.5 rounded-full bg-[#5e6ad2] animate-pulse" aria-hidden="true" />
              )}
            </button>
            <button
              type="button"
              onClick={() => setHudVisible(true)}
              aria-label="Show Remote Desktop controls"
              title="Show controls"
              className="tap-target inline-flex items-center justify-center rounded-full border border-[#23252a] bg-[#0f1011]/75 px-3 text-[#d0d6e0] backdrop-blur-sm hover:bg-[#141516]"
            >
              <IconSliders className="size-4" />
            </button>
          </div>
        )}
      </div>
    </section>
  );
}

export const VncViewerPanel = memo(VncViewerPanelInner);
