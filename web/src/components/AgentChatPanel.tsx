import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ClipboardEvent,
  type DragEvent,
} from 'react';
import {
  cancelAgentSession,
  confirmAgentApproval,
  createAgentSession,
  deleteAgentSession,
  fetchAgentStatus,
  getAgentSession,
  listAgentSessions,
  streamAgentMessage,
  uploadAgentFiles,
  type AgentChatMention,
} from '../lib/agentApi';
import { fetchDevices } from '../lib/api';
import { formatOsLabel } from '../lib/format';
import { VoiceCallClient, type VoiceCallState } from '../lib/voiceCall';
import type {
  AgentConfirmationRequest,
  AgentFlowSavedEvent,
  AgentMediaAttachment,
  AgentMessage,
  AgentSession,
  AgentStatus,
  AgentToolCall,
  DesktopMode,
  DesktopTargetHighlight,
  ManagedDevice,
} from '../lib/types';
import { AgentConfirmDialog } from './AgentConfirmDialog';
import { AgentSettingsDialog } from './AgentSettingsDialog';
import { ChatMarkdown } from './ChatMarkdown';
import { VoiceCallOverlay } from './VoiceCallOverlay';
import {
  IconArrowDown,
  IconCheck,
  IconClose,
  IconExternalLink,
  IconFile,
  IconPaperclip,
  IconPhone,
  IconPlus,
  IconSend,
  IconSidebar,
  IconSliders,
  IconSparkles,
  IconStopFilled,
  IconTrash,
} from './Icons';

export interface AgentChatPanelHandle {
  stop: () => void;
  refreshSessions: () => void;
}

export interface AgentChatPanelProps {
  variant?: 'full' | 'sidebar';
  initialSessionId?: string | null;
  macOnline?: boolean;
  macStatusLoaded?: boolean;
  macLastSeenAt?: string | null;
  activeDeviceId?: string;
  activeDeviceName?: string;
  activeDeviceOs?: string;
  onSessionChange?: (sessionId: string) => void;
  onRefreshStatus?: () => void;
  onOpenDevices?: () => void;
  onDesktopTarget?: (target: DesktopTargetHighlight | null) => void;
  onBusyChange?: (busy: boolean, sessionId: string | null) => void;
  onClose?: () => void;
}

const STARTER_PROMPTS = [
  'Check status of all connected devices, containers, and services.',
  'List recent GitHub pull requests and CI workflow runs.',
  'Take a screenshot or inspect the active workstation.',
];

const SIDEBAR_STARTER_PROMPTS = [
  'Inspect active window UI elements on this screen.',
  'Take a screenshot of this desktop.',
  'Check running processes and disk space on this device.',
];

const MAX_FILES_PER_MESSAGE = 4;
const MAX_FILE_BYTES = 10 * 1024 * 1024;
const PIN_BOTTOM_THRESHOLD_PX = 96;
const DESKTOP_MODE_STORAGE_KEY = 'opsdeck:agent:desktopMode';
const ACTIVE_SESSION_STORAGE_KEY = 'opsdeck:agent:activeSessionId';

interface PendingAttachmentFile {
  localId: string;
  file: File;
  previewUrl?: string;
}

function loadDesktopMode(): DesktopMode {
  try {
    const raw = localStorage.getItem(DESKTOP_MODE_STORAGE_KEY);
    if (raw === 'step_confirm' || raw === 'auto_safe') return raw;
  } catch {
    // ignore storage errors
  }
  return 'auto_safe';
}

function saveDesktopMode(mode: DesktopMode): void {
  try {
    localStorage.setItem(DESKTOP_MODE_STORAGE_KEY, mode);
    window.dispatchEvent(new CustomEvent<DesktopMode>('opsdeck:desktop-mode-changed', { detail: mode }));
  } catch {
    // ignore storage errors
  }
}

function loadStoredSessionId(): string {
  try {
    return localStorage.getItem(ACTIVE_SESSION_STORAGE_KEY) || '';
  } catch {
    return '';
  }
}

function saveStoredSessionId(id: string): void {
  try {
    if (id) {
      localStorage.setItem(ACTIVE_SESSION_STORAGE_KEY, id);
    } else {
      localStorage.removeItem(ACTIVE_SESSION_STORAGE_KEY);
    }
  } catch {
    // ignore storage errors
  }
}

function formatFileSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return '';
  if (bytes >= 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  if (bytes >= 1024) return `${Math.round(bytes / 1024)} KB`;
  return `${bytes} B`;
}

function MediaAttachmentList({ attachments }: { attachments?: AgentMediaAttachment[] }) {
  if (!attachments || attachments.length === 0) return null;
  return (
    <div className="mt-2.5 space-y-2">
      {attachments.map((att) => {
        const isImage = att.mimeType?.startsWith('image/') && att.kind !== 'text';
        const sizeLabel = formatFileSize(att.sizeBytes);
        if (isImage) {
          return (
            <figure key={att.id} className="rounded-lg border border-[#23252a] bg-[#08090a] overflow-hidden">
              <a href={att.url} target="_blank" rel="noreferrer" className="block">
                <img
                  src={att.url}
                  alt={att.caption || att.filename || 'Attached image'}
                  loading="lazy"
                  className="max-h-80 w-full object-contain bg-[#08090a]"
                />
              </a>
              <figcaption className="flex items-center justify-between gap-2 border-t border-[#23252a] px-2.5 py-1.5 text-[11px] text-[#8a8f98]">
                <span className="truncate">{att.caption || att.filename}</span>
                {att.width && att.height ? (
                  <span className="font-mono shrink-0 tabular-nums">
                    {att.width}x{att.height}
                  </span>
                ) : sizeLabel ? (
                  <span className="font-mono shrink-0 tabular-nums">{sizeLabel}</span>
                ) : null}
              </figcaption>
            </figure>
          );
        }
        return (
          <a
            key={att.id}
            href={att.url}
            target="_blank"
            rel="noreferrer"
            className="flex items-center gap-2.5 rounded-lg border border-[#23252a] bg-[#08090a] px-3 py-2 hover:border-[#34343a] transition-colors"
          >
            <div className="inline-flex size-8 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0]">
              <IconFile className="size-4" />
            </div>
            <div className="min-w-0 flex-1">
              <div className="truncate text-[12px] font-medium text-[#f7f8f8]">{att.filename || att.id}</div>
              <div className="truncate font-mono text-[10px] text-[#8a8f98] tabular-nums">
                {att.mimeType}
                {sizeLabel ? ` · ${sizeLabel}` : ''}
              </div>
            </div>
            <IconExternalLink className="size-3.5 shrink-0 text-[#8a8f98]" />
          </a>
        );
      })}
    </div>
  );
}

interface MentionCandidate extends AgentChatMention {
  key: string;
  subtitle: string;
  online: boolean;
  meta: string;
}

const MENTION_TRIGGER_RE = /(?:^|\s)@([A-Za-z0-9._-]*)$/;
const MENTION_TOKEN_RE = /(@[A-Za-z0-9][A-Za-z0-9._-]*)/g;

function findMentionTrigger(text: string, caret: number): { start: number; end: number; query: string } | null {
  const before = text.slice(0, caret);
  const match = MENTION_TRIGGER_RE.exec(before);
  if (!match) return null;
  const query = match[1] ?? '';
  const start = caret - query.length - 1;
  if (start < 0 || text[start] !== '@') return null;
  return { start, end: caret, query };
}

function renderUserMessageWithMentions(content: string) {
  const parts = content.split(MENTION_TOKEN_RE);
  return parts.map((part, idx) => {
    if (part.startsWith('@') && part.length > 1 && /^[A-Za-z0-9._-]+$/.test(part.slice(1))) {
      return (
        <span
          key={idx}
          className="inline-block rounded bg-[#5e6ad2]/15 border border-[#5e6ad2]/35 px-1 py-0.5 font-mono text-[12px] leading-tight text-[#b3beff]"
        >
          {part}
        </span>
      );
    }
    return part;
  });
}

export const AgentChatPanel = forwardRef<AgentChatPanelHandle, AgentChatPanelProps>(function AgentChatPanel(
  {
    variant = 'full',
    initialSessionId,
    macOnline = true,
    macStatusLoaded = true,
    activeDeviceId,
    activeDeviceName,
    activeDeviceOs,
    onSessionChange,
    onDesktopTarget,
    onBusyChange,
    onClose,
  },
  ref,
) {
  const isSidebar = variant === 'sidebar';

  const [status, setStatus] = useState<AgentStatus | null>(null);
  const [sessions, setSessions] = useState<AgentSession[]>([]);
  const [activeId, setActiveId] = useState<string>(() => initialSessionId || loadStoredSessionId() || '');
  const [messages, setMessages] = useState<AgentMessage[]>([]);
  const [tier, setTier] = useState<'fast' | 'deep'>('fast');
  const [desktopMode, setDesktopMode] = useState<DesktopMode>(loadDesktopMode);

  const [sessionsDrawerOpen, setSessionsDrawerOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [input, setInput] = useState('');
  const [mentionDevices, setMentionDevices] = useState<ManagedDevice[]>([]);
  const [mentionRange, setMentionRange] = useState<{ start: number; end: number; query: string } | null>(null);
  const [mentionIndex, setMentionIndex] = useState(0);
  const [selectedMentions, setSelectedMentions] = useState<AgentChatMention[]>([]);
  const [pendingFiles, setPendingFiles] = useState<PendingAttachmentFile[]>([]);
  const [isDraggingFile, setIsDraggingFile] = useState(false);
  const [sending, setSending] = useState(false);
  const [phaseLabel, setPhaseLabel] = useState<string | null>(null);
  const [waitingDetail, setWaitingDetail] = useState<string | null>(null);
  const [flowSavedToast, setFlowSavedToast] = useState<string | null>(null);
  const [streamDraft, setStreamDraft] = useState('');
  const [liveTools, setLiveTools] = useState<AgentToolCall[]>([]);
  const [liveAttachments, setLiveAttachments] = useState<AgentMediaAttachment[]>([]);
  const [pendingConfirm, setPendingConfirm] = useState<AgentConfirmationRequest | null>(null);
  const [skipAgyPerms, setSkipAgyPerms] = useState(false);
  const [confirmBusy, setConfirmBusy] = useState(false);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  const [voiceOpen, setVoiceOpen] = useState(false);
  const [voiceState, setVoiceState] = useState<VoiceCallState>('connecting');
  const [voiceMuted, setVoiceMuted] = useState(false);
  const [voiceLevel, setVoiceLevel] = useState(0);
  const [voiceTtsAvail, setVoiceTtsAvail] = useState(false);
  const [voiceTtsRate, setVoiceTtsRate] = useState(24000);
  const [voiceFallbackSpeech, setVoiceFallbackSpeech] = useState(false);
  const [voiceTranscript, setVoiceTranscript] = useState('');
  const [voiceReplyDraft, setVoiceReplyDraft] = useState('');
  const [voiceActiveTool, setVoiceActiveTool] = useState<string | null>(null);
  const [voiceError, setVoiceError] = useState<string | null>(null);

  const [isAtBottom, setIsAtBottom] = useState(true);

  const abortRef = useRef<AbortController | null>(null);
  const scrollContainerRef = useRef<HTMLDivElement>(null);
  const feedContentRef = useRef<HTMLDivElement>(null);
  const pinnedToBottomRef = useRef<boolean>(true);
  const programmaticScrollRef = useRef<boolean>(false);
  const lastProgrammaticTopRef = useRef<number>(0);
  const programmaticScrollTimerRef = useRef<number | null>(null);
  const flowToastTimerRef = useRef<number | null>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const mentionFetchedAtRef = useRef<number>(0);
  const pendingFilesRef = useRef<PendingAttachmentFile[]>([]);
  const voiceClientRef = useRef<VoiceCallClient | null>(null);
  const initialSessionIdRef = useRef(initialSessionId);
  const onSessionChangeRef = useRef(onSessionChange);
  const onDesktopTargetRef = useRef(onDesktopTarget);
  const onBusyChangeRef = useRef(onBusyChange);
  const activeIdRef = useRef(activeId);
  const prevActiveIdRef = useRef(activeId);
  const sessionLoadSeqRef = useRef(0);

  pendingFilesRef.current = pendingFiles;
  initialSessionIdRef.current = initialSessionId;
  onSessionChangeRef.current = onSessionChange;
  onDesktopTargetRef.current = onDesktopTarget;
  onBusyChangeRef.current = onBusyChange;
  activeIdRef.current = activeId;

  const showFlowSavedToast = useCallback((ev: AgentFlowSavedEvent) => {
    if (flowToastTimerRef.current !== null) {
      window.clearTimeout(flowToastTimerRef.current);
      flowToastTimerRef.current = null;
    }
    setFlowSavedToast(`Flow saved: ${ev.name}`);
    flowToastTimerRef.current = window.setTimeout(() => {
      setFlowSavedToast(null);
      flowToastTimerRef.current = null;
    }, 5000);
  }, []);

  useEffect(() => {
    const onModeEvent = (ev: Event) => {
      const next = (ev as CustomEvent<DesktopMode>).detail;
      if (next === 'auto_safe' || next === 'step_confirm') {
        setDesktopMode(next);
      }
    };
    const onStorage = (ev: StorageEvent) => {
      if (ev.key === DESKTOP_MODE_STORAGE_KEY) {
        setDesktopMode(loadDesktopMode());
      }
    };
    window.addEventListener('opsdeck:desktop-mode-changed', onModeEvent);
    window.addEventListener('storage', onStorage);
    return () => {
      window.removeEventListener('opsdeck:desktop-mode-changed', onModeEvent);
      window.removeEventListener('storage', onStorage);
    };
  }, []);

  useEffect(() => {
    return () => {
      if (programmaticScrollTimerRef.current !== null) {
        window.clearTimeout(programmaticScrollTimerRef.current);
      }
      if (flowToastTimerRef.current !== null) {
        window.clearTimeout(flowToastTimerRef.current);
      }
      voiceClientRef.current?.stop();
      for (const item of pendingFilesRef.current) {
        if (item.previewUrl) URL.revokeObjectURL(item.previewUrl);
      }
      onBusyChangeRef.current?.(false, null);
      onDesktopTargetRef.current?.(null);
    };
  }, []);

  useEffect(() => {
    onBusyChangeRef.current?.(sending, activeId || null);
  }, [sending, activeId]);

  const handleDesktopModeChange = useCallback((next: DesktopMode) => {
    setDesktopMode(next);
    saveDesktopMode(next);
  }, []);

  const addPendingFiles = useCallback((list: FileList | File[]) => {
    const incoming = Array.from(list);
    if (incoming.length === 0) return;

    const current = pendingFilesRef.current;
    const next = [...current];
    let err: string | null = null;

    for (const file of incoming) {
      if (next.length >= MAX_FILES_PER_MESSAGE) {
        err = `Maksimal ${MAX_FILES_PER_MESSAGE} file per pesan.`;
        break;
      }
      if (file.size <= 0) {
        err = `File "${file.name}" kosong.`;
        continue;
      }
      if (file.size > MAX_FILE_BYTES) {
        err = `File "${file.name}" melebihi batas 10 MB.`;
        continue;
      }
      const previewUrl = file.type.startsWith('image/') ? URL.createObjectURL(file) : undefined;
      next.push({
        localId: `${Date.now()}_${Math.random().toString(36).slice(2, 8)}`,
        file,
        previewUrl,
      });
    }
    setPendingFiles(next);
    if (err) setErrorMsg(err);
    else setErrorMsg(null);
  }, []);

  const removePendingFile = useCallback((localId: string) => {
    setPendingFiles((prev) => {
      const target = prev.find((p) => p.localId === localId);
      if (target?.previewUrl) URL.revokeObjectURL(target.previewUrl);
      return prev.filter((p) => p.localId !== localId);
    });
  }, []);

  const loadStatusAndSessions = useCallback(async () => {
    try {
      const [st, list] = await Promise.all([fetchAgentStatus(), listAgentSessions()]);
      setStatus(st);
      setSessions(list);
      setActiveId((prev) => {
        if (prev && list.some((s) => s.id === prev)) return prev;
        const initId = initialSessionIdRef.current;
        if (initId && list.some((s) => s.id === initId)) return initId;
        const storedId = loadStoredSessionId();
        if (storedId && list.some((s) => s.id === storedId)) return storedId;
        return list[0]?.id ?? '';
      });
      setErrorMsg(null);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : 'Failed to load agent state.');
    }
  }, []);

  useEffect(() => {
    void loadStatusAndSessions();
  }, [loadStatusAndSessions]);

  const handleStopTurn = useCallback(() => {
    const sid = activeIdRef.current;
    if (sid) {
      void cancelAgentSession(sid).catch(() => {});
    }
    abortRef.current?.abort();
    setWaitingDetail(null);
    setPhaseLabel(null);
    setPendingConfirm(null);
    onDesktopTargetRef.current?.(null);
  }, []);

  useImperativeHandle(
    ref,
    () => ({
      stop: handleStopTurn,
      refreshSessions: () => {
        void loadStatusAndSessions();
      },
    }),
    [handleStopTurn, loadStatusAndSessions],
  );

  const stopVoiceCall = useCallback(() => {
    voiceClientRef.current?.stop();
    voiceClientRef.current = null;
    setVoiceOpen(false);
    setVoiceMuted(false);
    setVoiceLevel(0);
    setVoiceActiveTool(null);
  }, []);

  const startVoiceCall = () => {
    if (voiceOpen) return;
    setErrorMsg(null);
    setVoiceError(null);
    setVoiceTranscript('');
    setVoiceReplyDraft('');
    setVoiceActiveTool(null);
    setVoiceMuted(false);
    setVoiceState('connecting');
    setVoiceTtsAvail(Boolean(status?.ttsAvailable));
    setVoiceTtsRate(status?.ttsSampleRate || 24000);
    setVoiceOpen(true);

    const client = new VoiceCallClient({
      onStateChange: (next) => setVoiceState(next),
      onReady: (info) => {
        setVoiceTtsAvail(info.ttsAvailable);
        if (info.ttsSampleRate > 0) setVoiceTtsRate(info.ttsSampleRate);
      },
      onSession: (sid) => {
        setActiveId((prev) => (prev === sid ? prev : sid));
        void loadStatusAndSessions();
      },
      onLevel: (rms) => setVoiceLevel(rms),
      onTranscript: (text) => {
        setVoiceTranscript(text);
        setVoiceReplyDraft('');
        setVoiceError(null);
      },
      onUserSaved: (msg) => {
        setMessages((prev) => (prev.some((m) => m.id === msg.id) ? prev : [...prev, msg]));
      },
      onToken: (delta) => {
        setVoiceReplyDraft((prev) => prev + delta);
      },
      onToolStart: (ev) => {
        setVoiceActiveTool(ev.name);
      },
      onConfirmationRequired: (req) => {
        setPendingConfirm(req);
        setSkipAgyPerms(Boolean(req.args?.dangerously_skip_permissions));
      },
      onToolDone: () => {
        setPendingConfirm(null);
        setVoiceActiveTool(null);
      },
      onDone: (msg) => {
        setVoiceActiveTool(null);
        setMessages((prev) => (prev.some((m) => m.id === msg.id) ? prev : [...prev, msg]));
        void loadStatusAndSessions();
      },
      onError: (msg) => {
        setVoiceError(msg);
      },
      onClose: () => {
        voiceClientRef.current = null;
        setVoiceOpen(false);
      },
    });
    voiceClientRef.current = client;
    client.setFallbackSpeech(voiceFallbackSpeech);

    // Start synchronously inside click gesture so AudioContext unlocks on iOS Safari.
    void client.start(activeId, tier).catch((err) => {
      setVoiceError(err instanceof Error ? err.message : 'Unable to start voice call.');
      setVoiceState('error');
    });
  };

  const loadSessionMessages = useCallback(
    async (id: string) => {
      const seq = ++sessionLoadSeqRef.current;
      if (!id) {
        setMessages([]);
        return;
      }
      try {
        const data = await getAgentSession(id);
        if (seq !== sessionLoadSeqRef.current || activeIdRef.current !== id) return;
        setMessages(data.messages ?? []);
        if (data.session.tier === 'deep' || data.session.tier === 'fast') {
          setTier(data.session.tier);
        }
        if (data.pendingApprovals && data.pendingApprovals.length > 0) {
          const req = data.pendingApprovals[0];
          setPendingConfirm(req);
          setSkipAgyPerms(Boolean(req.args?.dangerously_skip_permissions));
        } else {
          setPendingConfirm(null);
        }
        saveStoredSessionId(id);
        onSessionChangeRef.current?.(id);
      } catch {
        // Session may have been deleted
      }
    },
    [],
  );

  useEffect(() => {
    const prevId = prevActiveIdRef.current;
    const switchedSession = prevId !== activeId;
    prevActiveIdRef.current = activeId;
    if (switchedSession) {
      programmaticScrollRef.current = false;
      if (programmaticScrollTimerRef.current !== null) {
        window.clearTimeout(programmaticScrollTimerRef.current);
        programmaticScrollTimerRef.current = null;
      }
      pinnedToBottomRef.current = true;
      setIsAtBottom(true);
      onDesktopTargetRef.current?.(null);
      setWaitingDetail(null);
      if (prevId) {
        setMessages([]);
      }
    }
    void loadSessionMessages(activeId);
  }, [activeId, loadSessionMessages]);

  // Subscribe to background async job follow-ups, target highlights, flows, & title updates
  useEffect(() => {
    if (!activeId || typeof EventSource === 'undefined') return;
    const es = new EventSource(`/api/agent/sessions/${encodeURIComponent(activeId)}/events`, {
      withCredentials: true,
    });

    es.addEventListener('message_appended', (ev) => {
      try {
        const msg = JSON.parse((ev as MessageEvent).data) as AgentMessage;
        setMessages((prev) => (prev.some((m) => m.id === msg.id) ? prev : [...prev, msg]));
      } catch {
        // ignore parse issue
      }
    });

    es.addEventListener('session_updated', (ev) => {
      try {
        const patch = JSON.parse((ev as MessageEvent).data) as { id: string; title: string };
        setSessions((prev) => prev.map((s) => (s.id === patch.id ? { ...s, title: patch.title } : s)));
      } catch {
        // ignore
      }
    });

    es.addEventListener('confirmation_required', (ev) => {
      try {
        const req = JSON.parse((ev as MessageEvent).data) as AgentConfirmationRequest;
        setPendingConfirm((prev) => (prev?.approvalId === req.approvalId ? prev : req));
        setSkipAgyPerms(Boolean(req.args?.dangerously_skip_permissions));
      } catch {
        // ignore
      }
    });

    es.addEventListener('confirmation_resolved', (ev) => {
      try {
        const res = JSON.parse((ev as MessageEvent).data) as { approvalId: string };
        setPendingConfirm((prev) => (prev?.approvalId === res.approvalId ? null : prev));
      } catch {
        // ignore
      }
    });

    es.addEventListener('desktop_target', (ev) => {
      try {
        const target = JSON.parse((ev as MessageEvent).data) as DesktopTargetHighlight;
        onDesktopTargetRef.current?.(target.phase === 'clear' ? null : target);
      } catch {
        // ignore
      }
    });

    es.addEventListener('flow_saved', (ev) => {
      try {
        const flow = JSON.parse((ev as MessageEvent).data) as AgentFlowSavedEvent;
        if (flow?.name) {
          showFlowSavedToast(flow);
        }
      } catch {
        // ignore
      }
    });

    es.addEventListener('status', (ev) => {
      try {
        const st = JSON.parse((ev as MessageEvent).data) as { phase?: string; detail?: string };
        if (st.phase === 'waiting_app') {
          setWaitingDetail(st.detail || 'Waiting for app...');
        } else if (st.phase === 'done' || st.phase === 'clear' || st.phase === 'idle') {
          setWaitingDetail(null);
        }
      } catch {
        // ignore
      }
    });

    return () => {
      es.close();
    };
  }, [activeId, showFlowSavedToast]);

  const clearProgrammaticTimer = useCallback(() => {
    if (programmaticScrollTimerRef.current !== null) {
      window.clearTimeout(programmaticScrollTimerRef.current);
      programmaticScrollTimerRef.current = null;
    }
  }, []);

  const cancelProgrammaticScroll = useCallback(() => {
    programmaticScrollRef.current = false;
    clearProgrammaticTimer();
  }, [clearProgrammaticTimer]);

  const handleScroll = useCallback(() => {
    const el = scrollContainerRef.current;
    if (!el) return;
    const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    const atBottom = distanceFromBottom <= PIN_BOTTOM_THRESHOLD_PX;

    if (atBottom) {
      programmaticScrollRef.current = false;
      clearProgrammaticTimer();
      pinnedToBottomRef.current = true;
      setIsAtBottom((prev) => (prev ? prev : true));
      return;
    }

    if (programmaticScrollRef.current) {
      if (el.scrollTop >= lastProgrammaticTopRef.current) {
        lastProgrammaticTopRef.current = el.scrollTop;
        return;
      }
      programmaticScrollRef.current = false;
      clearProgrammaticTimer();
    }

    pinnedToBottomRef.current = false;
    setIsAtBottom((prev) => (prev ? false : prev));
  }, [clearProgrammaticTimer]);

  const jumpToBottom = useCallback(() => {
    const el = scrollContainerRef.current;
    pinnedToBottomRef.current = true;
    setIsAtBottom(true);
    if (!el) return;
    programmaticScrollRef.current = true;
    lastProgrammaticTopRef.current = el.scrollTop;
    clearProgrammaticTimer();
    programmaticScrollTimerRef.current = window.setTimeout(() => {
      programmaticScrollRef.current = false;
      programmaticScrollTimerRef.current = null;
      const node = scrollContainerRef.current;
      if (!node) return;
      const atBottom = node.scrollHeight - node.scrollTop - node.clientHeight <= PIN_BOTTOM_THRESHOLD_PX;
      pinnedToBottomRef.current = atBottom;
      setIsAtBottom((prev) => (prev === atBottom ? prev : atBottom));
    }, 1000);
    el.scrollTo({ top: el.scrollHeight, behavior: 'smooth' });
  }, [clearProgrammaticTimer]);

  useLayoutEffect(() => {
    const el = scrollContainerRef.current;
    if (!el) return;
    if (pinnedToBottomRef.current) {
      el.scrollTop = el.scrollHeight;
      setIsAtBottom((prev) => (prev ? prev : true));
      return;
    }
    if (el.scrollHeight - el.clientHeight <= 0) {
      pinnedToBottomRef.current = true;
      setIsAtBottom((prev) => (prev ? prev : true));
    }
  }, [activeId, messages, streamDraft, liveTools, liveAttachments, phaseLabel, waitingDetail, errorMsg]);

  useEffect(() => {
    const container = scrollContainerRef.current;
    const content = feedContentRef.current;
    if (!container || !content || typeof ResizeObserver === 'undefined') return;

    const syncScrollOnResize = () => {
      if (pinnedToBottomRef.current) {
        container.scrollTop = container.scrollHeight;
        setIsAtBottom((prev) => (prev ? prev : true));
        return;
      }
      const distanceFromBottom = container.scrollHeight - container.scrollTop - container.clientHeight;
      if (distanceFromBottom <= PIN_BOTTOM_THRESHOLD_PX) {
        pinnedToBottomRef.current = true;
        setIsAtBottom((prev) => (prev ? prev : true));
      }
    };

    const observer = new ResizeObserver(syncScrollOnResize);
    observer.observe(container);
    observer.observe(content);
    return () => observer.disconnect();
  }, [macOnline, macStatusLoaded]);

  const handleNewSession = async () => {
    setErrorMsg(null);
    try {
      const created = await createAgentSession('New conversation', tier);
      setSessions((prev) => [created, ...prev]);
      setActiveId(created.id);
      saveStoredSessionId(created.id);
      setMessages([]);
      setSessionsDrawerOpen(false);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : 'Failed to create conversation.');
    }
  };

  const handleDeleteSession = async (id: string) => {
    try {
      await deleteAgentSession(id);
      const next = sessions.filter((s) => s.id !== id);
      setSessions(next);
      if (activeId === id) {
        const fallbackId = next[0]?.id ?? '';
        setActiveId(fallbackId);
        saveStoredSessionId(fallbackId);
      }
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : 'Failed to delete session.');
    }
  };

  const refreshMentionDevices = useCallback(async (force = false) => {
    const now = Date.now();
    if (!force && mentionFetchedAtRef.current > 0 && now - mentionFetchedAtRef.current < 30_000) {
      return;
    }
    mentionFetchedAtRef.current = now;
    try {
      const list = await fetchDevices();
      setMentionDevices(list);
    } catch {
      mentionFetchedAtRef.current = 0;
    }
  }, []);

  useEffect(() => {
    void refreshMentionDevices(true);
  }, [refreshMentionDevices]);

  const mentionCandidates = useMemo(() => {
    const devices: MentionCandidate[] = [];
    const containers: MentionCandidate[] = [];
    const q = (mentionRange?.query ?? '').trim().toLowerCase();

    for (const dev of mentionDevices) {
      const hay = `${dev.id} ${dev.name} ${dev.os} ${dev.kind}`.toLowerCase();
      if (!q || hay.includes(q)) {
        devices.push({
          key: `device:${dev.id}`,
          kind: 'device',
          id: dev.id,
          label: dev.name,
          deviceId: dev.id,
          subtitle: `@${dev.id}`,
          online: dev.online,
          meta: formatOsLabel(dev.os),
        });
      }
      for (const c of dev.docker?.containers ?? []) {
        const chay = `${c.name} ${c.service || ''} ${c.project || ''} ${dev.id} ${dev.name}`.toLowerCase();
        if (!q || chay.includes(q)) {
          containers.push({
            key: `container:${dev.id}:${c.name}`,
            kind: 'container',
            id: c.name,
            label: c.name,
            deviceId: dev.id,
            subtitle: dev.name || dev.id,
            online: c.state === 'running',
            meta: c.state,
          });
        }
      }
    }

    const cappedDevices = devices.slice(0, 8);
    const cappedContainers = containers.slice(0, 12);
    return {
      devices: cappedDevices,
      containers: cappedContainers,
      flat: [...cappedDevices, ...cappedContainers],
    };
  }, [mentionDevices, mentionRange?.query]);

  useEffect(() => {
    if (mentionIndex >= mentionCandidates.flat.length) {
      setMentionIndex(0);
    }
  }, [mentionCandidates.flat.length, mentionIndex]);

  const syncMentionTrigger = useCallback(
    (nextText: string, caret: number) => {
      const found = findMentionTrigger(nextText, caret);
      setMentionRange(found);
      if (found) {
        setMentionIndex(0);
        void refreshMentionDevices(false);
      }
    },
    [refreshMentionDevices],
  );

  const insertMention = useCallback(
    (candidate: MentionCandidate) => {
      if (!mentionRange) return;
      const before = input.slice(0, mentionRange.start);
      const after = input.slice(mentionRange.end);
      const token = `@${candidate.id}`;
      const spacer = after.startsWith(' ') ? '' : ' ';
      const next = `${before}${token}${spacer}${after}`;
      const nextCaret = before.length + token.length + spacer.length;
      setInput(next);
      setMentionRange(null);
      setMentionIndex(0);
      setSelectedMentions((prev) => {
        const exists = prev.some(
          (m) => m.kind === candidate.kind && m.id === candidate.id && (m.deviceId ?? '') === (candidate.deviceId ?? ''),
        );
        if (exists) return prev;
        return [
          ...prev,
          {
            kind: candidate.kind,
            id: candidate.id,
            label: candidate.label,
            deviceId: candidate.deviceId,
          },
        ];
      });
      window.requestAnimationFrame(() => {
        const el = textareaRef.current;
        if (el) {
          el.focus();
          el.setSelectionRange(nextCaret, nextCaret);
        }
      });
    },
    [input, mentionRange],
  );

  const resolveOutgoingMentions = useCallback(
    (text: string): AgentChatMention[] => {
      const result: AgentChatMention[] = [];
      const seen = new Set<string>();
      const pushUnique = (m: AgentChatMention) => {
        const key = `${m.kind}:${(m.deviceId ?? '').toLowerCase()}:${m.id.toLowerCase()}`;
        if (seen.has(key)) return;
        seen.add(key);
        result.push(m);
      };

      const rawTokens = new Set<string>();
      let match: RegExpExecArray | null;
      const re = new RegExp(MENTION_TOKEN_RE.source, 'g');
      while ((match = re.exec(text)) !== null) {
        rawTokens.add(match[1].slice(1).toLowerCase());
      }
      if (rawTokens.size === 0) return [];

      for (const m of selectedMentions) {
        if (rawTokens.has(m.id.toLowerCase())) {
          pushUnique(m);
        }
      }
      for (const dev of mentionDevices) {
        if (rawTokens.has(dev.id.toLowerCase())) {
          pushUnique({ kind: 'device', id: dev.id, label: dev.name, deviceId: dev.id });
        }
        for (const c of dev.docker?.containers ?? []) {
          if (rawTokens.has(c.name.toLowerCase())) {
            pushUnique({ kind: 'container', id: c.name, label: c.name, deviceId: dev.id });
          }
        }
      }
      return result.slice(0, 12);
    },
    [mentionDevices, selectedMentions],
  );

  const sendPromptText = async (rawText: string, includePending = true) => {
    const text = rawText.trim();
    const filesToUpload = includePending ? pendingFilesRef.current : [];
    if ((!text && filesToUpload.length === 0) || sending) return;
    const outgoingMentions = resolveOutgoingMentions(text);
    setErrorMsg(null);
    cancelProgrammaticScroll();
    pinnedToBottomRef.current = true;
    setIsAtBottom(true);

    let targetId = activeId;
    if (!targetId) {
      try {
        const created = await createAgentSession('New conversation', tier);
        setSessions((prev) => [created, ...prev]);
        setActiveId(created.id);
        saveStoredSessionId(created.id);
        targetId = created.id;
      } catch (err) {
        setErrorMsg(err instanceof Error ? err.message : 'Failed to start conversation.');
        return;
      }
    }

    if (includePending && filesToUpload.length > 0) {
      setPendingFiles([]);
    }
    setInput('');
    setMentionRange(null);
    setMentionIndex(0);
    setSelectedMentions([]);
    setSending(true);
    setWaitingDetail(null);
    setPhaseLabel(filesToUpload.length > 0 ? 'Uploading files...' : 'Starting...');
    setStreamDraft('');
    setLiveTools([]);
    setLiveAttachments([]);
    setPendingConfirm(null);
    setSkipAgyPerms(false);

    const ctrl = new AbortController();
    abortRef.current = ctrl;
    let uploadedOk = filesToUpload.length === 0;

    try {
      let attachmentIds: string[] | undefined;
      if (filesToUpload.length > 0) {
        const uploaded = await uploadAgentFiles(
          filesToUpload.map((item) => item.file),
          ctrl.signal,
        );
        attachmentIds = uploaded.map((u) => u.id);
        uploadedOk = true;
        for (const item of filesToUpload) {
          if (item.previewUrl) URL.revokeObjectURL(item.previewUrl);
        }
      }

      await streamAgentMessage(
        targetId,
        text,
        tier,
        {
          onUserSaved: (msg) => {
            setMessages((prev) => (prev.some((m) => m.id === msg.id) ? prev : [...prev, msg]));
          },
          onStatus: (phase, activeTier, detail) => {
            if (phase === 'waiting_app') {
              const msg = detail || 'Waiting for app to finish launching...';
              setWaitingDetail(msg);
              setPhaseLabel(msg);
            } else {
              setWaitingDetail(null);
              if (detail) setPhaseLabel(detail);
              else if (phase === 'context') setPhaseLabel('Loading context & memory...');
              else if (phase === 'thinking') setPhaseLabel(`Thinking (${activeTier || tier})...`);
            }
          },
          onToken: (delta) => {
            setWaitingDetail(null);
            setPhaseLabel(null);
            setStreamDraft((prev) => prev + delta);
          },
          onToolStart: (ev) => {
            setWaitingDetail(null);
            setPhaseLabel(`Running ${ev.name}...`);
            setLiveTools((prev) => [...prev, { id: ev.id, name: ev.name, args: ev.args, status: 'running' }]);
          },
          onConfirmationRequired: (req) => {
            setWaitingDetail(null);
            setPhaseLabel('Waiting for your confirmation...');
            setPendingConfirm(req);
            setSkipAgyPerms(Boolean(req.args?.dangerously_skip_permissions));
          },
          onToolDone: (ev) => {
            setPendingConfirm(null);
            setWaitingDetail(null);
            setLiveTools((prev) =>
              prev.map((t) => (t.id === ev.id ? { ...t, status: ev.status, result: ev.result } : t)),
            );
          },
          onMediaAttached: (att) => {
            setLiveAttachments((prev) => (prev.some((x) => x.id === att.id) ? prev : [...prev, att]));
          },
          onDesktopTarget: (target) => {
            onDesktopTargetRef.current?.(target.phase === 'clear' ? null : target);
          },
          onFlowSaved: (flow) => {
            if (flow?.name) {
              showFlowSavedToast(flow);
            }
          },
          onDone: () => {
            setStreamDraft('');
            setPhaseLabel(null);
            setWaitingDetail(null);
            setLiveTools([]);
            setLiveAttachments([]);
            onDesktopTargetRef.current?.(null);
            void loadSessionMessages(targetId);
            void loadStatusAndSessions();
          },
          onError: (msg) => {
            setErrorMsg(msg);
            setWaitingDetail(null);
            onDesktopTargetRef.current?.(null);
          },
        },
        ctrl.signal,
        attachmentIds,
        desktopMode,
        activeDeviceId,
        outgoingMentions,
      );
    } catch (err) {
      if (!uploadedOk && filesToUpload.length > 0) {
        setPendingFiles((prev) => (prev.length === 0 ? filesToUpload : prev));
      }
      if ((err as Error).name !== 'AbortError') {
        setErrorMsg(err instanceof Error ? err.message : 'Stream failed.');
      }
    } finally {
      setSending(false);
      setPhaseLabel(null);
      setWaitingDetail(null);
      setPendingConfirm(null);
      onDesktopTargetRef.current?.(null);
      abortRef.current = null;
    }
  };

  const handleDragOver = (e: DragEvent<HTMLElement>) => {
    if (!e.dataTransfer?.types?.includes('Files')) return;
    e.preventDefault();
    if (!isDraggingFile) setIsDraggingFile(true);
  };

  const handleDragLeave = (e: DragEvent<HTMLElement>) => {
    if (!e.currentTarget.contains(e.relatedTarget as Node)) {
      setIsDraggingFile(false);
    }
  };

  const handleDrop = (e: DragEvent<HTMLElement>) => {
    e.preventDefault();
    setIsDraggingFile(false);
    if (!sending && e.dataTransfer?.files?.length) {
      addPendingFiles(e.dataTransfer.files);
    }
  };

  const handlePaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    if (sending) return;
    const files = e.clipboardData?.files;
    if (files && files.length > 0) {
      e.preventDefault();
      addPendingFiles(files);
    }
  };

  const handleConfirm = useCallback(
    async (decision: 'approve' | 'reject') => {
      if (!pendingConfirm) return;
      setConfirmBusy(true);
      try {
        const override =
          decision === 'approve' && pendingConfirm.toolName === 'antigravity_send_prompt'
            ? { dangerously_skip_permissions: skipAgyPerms }
            : undefined;
        await confirmAgentApproval(pendingConfirm.approvalId, decision, override);
        setPendingConfirm(null);
      } catch (err) {
        setErrorMsg(err instanceof Error ? err.message : 'Confirmation failed.');
      } finally {
        setConfirmBusy(false);
      }
    },
    [pendingConfirm, skipAgyPerms],
  );

  const handleCloseSettings = useCallback(() => setSettingsOpen(false), []);
  const handleSettingsUpdated = useCallback(() => {
    void loadStatusAndSessions();
  }, [loadStatusAndSessions]);
  const handleApproveConfirm = useCallback(() => {
    void handleConfirm('approve');
  }, [handleConfirm]);
  const handleDeclineConfirm = useCallback(() => {
    void handleConfirm('reject');
  }, [handleConfirm]);

  const visibleMessages = messages.filter((m) => m.role === 'user' || m.role === 'assistant');
  const activeSession = sessions.find((s) => s.id === activeId);
  const starterPrompts = isSidebar ? SIDEBAR_STARTER_PROMPTS : STARTER_PROMPTS;

  const onlineList = (status?.onlineDevices ?? []).filter((d) => d.online);
  const onlineDeviceCount =
    onlineList.length > 0 ? onlineList.length : status?.macConnected ? 1 : 0;
  const onlineDeviceNames =
    onlineList.length > 0
      ? onlineList.map((d) => `${d.name} (${d.os})`).join(', ')
      : status?.macConnected
        ? '1 workstation online'
        : 'No edge devices online (hub tools and chat remain active)';
  const totalTools = status?.toolsCount ?? status?.toolCount ?? 0;

  const desktopModeControl = (compact: boolean) => (
    <div
      className="inline-flex rounded-md border border-[#23252a] bg-[#08090a] p-0.5"
      role="group"
      aria-label="Desktop action mode"
    >
      <button
        type="button"
        onClick={() => handleDesktopModeChange('auto_safe')}
        aria-pressed={desktopMode === 'auto_safe'}
        title="Safe navigation runs automatically; risky actions ask once"
        className={`${
          compact ? 'min-h-[28px] px-1.5 text-[11px]' : 'min-h-[30px] px-2 text-[11px] sm:text-[12px]'
        } rounded font-medium whitespace-nowrap transition-colors ${
          desktopMode === 'auto_safe' ? 'bg-[#1c1c1f] text-[#f7f8f8]' : 'text-[#8a8f98] hover:text-[#d0d6e0]'
        }`}
      >
        Auto Safe
      </button>
      <button
        type="button"
        onClick={() => handleDesktopModeChange('step_confirm')}
        aria-pressed={desktopMode === 'step_confirm'}
        title="Ask confirmation before every desktop GUI action"
        className={`${
          compact ? 'min-h-[28px] px-1.5 text-[11px]' : 'min-h-[30px] px-2 text-[11px] sm:text-[12px]'
        } rounded font-medium whitespace-nowrap transition-colors ${
          desktopMode === 'step_confirm' ? 'bg-[#1c1c1f] text-[#f7f8f8]' : 'text-[#8a8f98] hover:text-[#d0d6e0]'
        }`}
      >
        Step
      </button>
    </div>
  );

  const tierControl = (compact: boolean) => (
    <div
      className="inline-flex rounded-md border border-[#23252a] bg-[#08090a] p-0.5"
      role="group"
      aria-label="Model speed tier"
    >
      <button
        type="button"
        onClick={() => setTier('fast')}
        aria-pressed={tier === 'fast'}
        className={`${
          compact ? 'min-h-[28px] px-1.5 text-[11px]' : 'min-h-[30px] px-2 text-[11px] sm:text-[12px]'
        } rounded font-medium transition-colors ${
          tier === 'fast' ? 'bg-[#1c1c1f] text-[#f7f8f8]' : 'text-[#8a8f98] hover:text-[#d0d6e0]'
        }`}
      >
        Fast
      </button>
      <button
        type="button"
        onClick={() => setTier('deep')}
        aria-pressed={tier === 'deep'}
        className={`${
          compact ? 'min-h-[28px] px-1.5 text-[11px]' : 'min-h-[30px] px-2 text-[11px] sm:text-[12px]'
        } rounded font-medium transition-colors ${
          tier === 'deep' ? 'bg-[#1c1c1f] text-[#f7f8f8]' : 'text-[#8a8f98] hover:text-[#d0d6e0]'
        }`}
      >
        Deep
      </button>
    </div>
  );

  const axDevice = onlineList.find((d) => d.id === activeDeviceId) ?? onlineList.find((d) => d.os === 'darwin');
  const axKnown = typeof axDevice?.accessibilityTrusted === 'boolean' || typeof status?.accessibilityTrusted === 'boolean';
  const axReady = axDevice ? axDevice.accessibilityTrusted === true : status?.accessibilityTrusted === true;
  const showAxBadge =
    status !== null &&
    axKnown &&
    (activeDeviceOs === 'darwin' || onlineList.some((d) => d.os === 'darwin') || status.macConnected);

  return (
    <div
      className={
        isSidebar
          ? 'relative h-full min-h-0 w-full flex flex-col bg-[#0f1011] overflow-hidden'
          : 'relative flex-1 min-h-0 flex flex-col md:flex-row gap-3 sm:gap-4 max-w-full overflow-hidden'
      }
    >
      {/* Sessions Sidebar (Full variant only) */}
      {!isSidebar && (
        <aside
          className={`${
            sessionsDrawerOpen ? 'flex absolute inset-0 z-20 md:static md:z-auto' : 'hidden'
          } md:flex flex-col w-full md:w-64 shrink-0 rounded-xl border border-[#23252a] bg-[#0f1011] overflow-hidden`}
        >
          <div className="flex items-center justify-between gap-2 border-b border-[#23252a] px-3 py-2.5 shrink-0">
            <span className="text-[12px] font-medium uppercase tracking-wider text-[#8a8f98]">Sessions</span>
            <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={() => void handleNewSession()}
                className="inline-flex min-h-[34px] items-center gap-1 rounded-md border border-[#23252a] bg-[#141516] px-2.5 text-[12px] font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
              >
                <IconPlus className="size-3.5" />
                <span>New</span>
              </button>
              <button
                type="button"
                onClick={() => setSessionsDrawerOpen(false)}
                aria-label="Close sessions list"
                className="md:hidden inline-flex size-[34px] items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98]"
              >
                <IconClose className="size-4" />
              </button>
            </div>
          </div>
          <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain p-1.5 space-y-1">
            {sessions.length === 0 ? (
              <div className="px-2.5 py-4 text-[12px] text-[#8a8f98]">
                Start a conversation to control devices or query OpsDeck telemetry.
              </div>
            ) : (
              sessions.map((s) => {
                const selected = s.id === activeId;
                return (
                  <div
                    key={s.id}
                    className={`group flex items-center justify-between gap-1 rounded-md px-2 py-1.5 text-[13px] ${
                      selected
                        ? 'bg-[#1c1c1f] text-[#f7f8f8] border border-[#34343a]'
                        : 'text-[#8a8f98] hover:bg-[#141516] hover:text-[#d0d6e0] border border-transparent'
                    }`}
                  >
                    <button
                      type="button"
                      onClick={() => {
                        if (s.id !== activeId) {
                          setActiveId(s.id);
                          saveStoredSessionId(s.id);
                        }
                        setSessionsDrawerOpen(false);
                      }}
                      className="flex-1 text-left truncate py-1"
                    >
                      {s.title}
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleDeleteSession(s.id)}
                      aria-label={`Delete conversation ${s.title}`}
                      className="p-1.5 text-[#62666d] hover:text-[#eb5757] md:opacity-0 md:group-hover:opacity-100 focus:opacity-100 transition-opacity"
                    >
                      <IconTrash className="size-3.5" />
                    </button>
                  </div>
                );
              })
            )}
          </div>
        </aside>
      )}

      {/* Chat Workspace */}
      <section
        onDragOver={handleDragOver}
        onDragLeave={handleDragLeave}
        onDrop={handleDrop}
        className={
          isSidebar
            ? `relative flex-1 min-w-0 min-h-0 flex flex-col bg-[#0f1011] overflow-hidden transition-colors ${
                isDraggingFile ? 'ring-1 ring-inset ring-[#5e6ad2]' : ''
              }`
            : `relative flex-1 min-w-0 min-h-0 flex flex-col rounded-xl border bg-[#0f1011] overflow-hidden transition-colors ${
                isDraggingFile ? 'border-[#5e6ad2] ring-1 ring-inset ring-[#5e6ad2]' : 'border-[#23252a]'
              }`
        }
      >
        {isDraggingFile && (
          <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center bg-[#08090a]/85 p-4">
            <div className="rounded-xl border border-[#5e6ad2] bg-[#141516] px-5 py-3.5 text-center shadow-lg">
              <p className="text-[13px] font-medium text-[#f7f8f8]">Drop files here to attach</p>
              <p className="mt-0.5 text-[11px] text-[#8a8f98]">Up to 4 files, max 10 MB each</p>
            </div>
          </div>
        )}

        {/* Top Bar */}
        {isSidebar ? (
          <div className="border-b border-[#23252a] bg-[#141516] px-2.5 py-2 space-y-1.5 shrink-0">
            <div className="flex items-center gap-1.5">
              <select
                value={activeId}
                onChange={(e) => {
                  const nextId = e.target.value;
                  setActiveId(nextId);
                  saveStoredSessionId(nextId);
                }}
                aria-label="Select conversation"
                className="flex-1 min-w-0 min-h-[44px] sm:min-h-[34px] rounded-md border border-[#23252a] bg-[#08090a] px-2 text-base sm:text-[12px] text-[#f7f8f8] focus:border-[#5e6ad2] focus:outline-none"
              >
                {sessions.length === 0 ? (
                  <option value="">New conversation</option>
                ) : (
                  sessions.map((s) => (
                    <option key={s.id} value={s.id}>
                      {s.title}
                    </option>
                  ))
                )}
              </select>
              <button
                type="button"
                onClick={() => void handleNewSession()}
                aria-label="New conversation"
                className="inline-flex min-h-[44px] sm:min-h-[34px] shrink-0 items-center gap-1 rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-[12px] font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
              >
                <IconPlus className="size-3.5" />
                <span>New</span>
              </button>
              <button
                type="button"
                onClick={() => setSettingsOpen(true)}
                aria-label="Agent settings"
                title="Agent settings & Flows"
                className="inline-flex size-[44px] sm:size-[34px] shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#1c1c1f]"
              >
                <IconSliders className="size-3.5" />
              </button>
              {onClose && (
                <button
                  type="button"
                  onClick={onClose}
                  aria-label="Close Agent sidebar"
                  title="Collapse Agent sidebar"
                  className="inline-flex size-[44px] sm:size-[34px] shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  <IconClose className="size-4" />
                </button>
              )}
            </div>

            <div className="flex flex-wrap items-center justify-between gap-1.5">
              <div className="flex items-center gap-1.5">
                {tierControl(true)}
                {desktopModeControl(true)}
              </div>
              <div className="flex items-center gap-1.5">
                {(activeDeviceName || activeDeviceId) && (
                  <span
                    title={`Active target device: ${activeDeviceId || activeDeviceName}`}
                    className="inline-flex items-center gap-1 rounded border border-[#23252a] bg-[#0f1011] px-1.5 py-0.5 font-mono text-[10px] text-[#d0d6e0] truncate max-w-[130px]"
                  >
                    <span
                      className={`size-1.5 rounded-full shrink-0 ${macOnline ? 'bg-[#27a644]' : 'bg-[#62666d]'}`}
                    />
                    <span className="truncate">{activeDeviceName || activeDeviceId}</span>
                  </span>
                )}
                {showAxBadge && (
                  <span
                    title={
                      axReady
                        ? 'macOS Accessibility permission granted'
                        : 'Grant Accessibility permission in System Settings > Privacy & Security > Accessibility'
                    }
                    className={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 font-mono text-[10px] ${
                      axReady
                        ? 'border border-[#27a644]/35 bg-[#27a644]/10 text-[#27a644]'
                        : 'border border-[#f0bf00]/40 bg-[#f0bf00]/10 text-[#f0bf00]'
                    }`}
                  >
                    <span className={`size-1.5 rounded-full ${axReady ? 'bg-[#27a644]' : 'bg-[#f0bf00]'}`} />
                    {axReady ? 'AX ready' : 'AX needed'}
                  </span>
                )}
              </div>
            </div>
          </div>
        ) : (
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#23252a] px-3 sm:px-4 py-2 shrink-0">
            <div className="flex items-center gap-2 min-w-0">
              <button
                type="button"
                onClick={() => setSessionsDrawerOpen((v) => !v)}
                aria-label="Toggle sessions list"
                className="md:hidden inline-flex size-9 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0]"
              >
                <IconSidebar className="size-4" />
              </button>
              <div className="min-w-0">
                <div className="text-[13px] sm:text-[14px] font-medium text-[#f7f8f8] truncate">
                  {activeSession?.title || 'OpsDeck Agent'}
                </div>
                <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] text-[#8a8f98] tabular-nums">
                  <span title={onlineDeviceNames} className="inline-flex items-center gap-1 shrink-0">
                    <span
                      className={`size-1.5 rounded-full ${
                        onlineDeviceCount > 0 ? 'bg-[#27a644]' : 'bg-[#62666d]'
                      }`}
                    />
                    {onlineDeviceCount} {onlineDeviceCount === 1 ? 'device' : 'devices'} online
                  </span>
                  <span className="text-[#34343a]">|</span>
                  <span className="shrink-0">{totalTools} tools</span>
                  {status?.ttsAvailable && (
                    <>
                      <span className="text-[#34343a]">|</span>
                      <span className="shrink-0 text-[#27a644]">
                        TTS<span className="hidden sm:inline"> ready</span>
                      </span>
                    </>
                  )}
                  {showAxBadge && (
                    <>
                      <span className="text-[#34343a]">|</span>
                      <span
                        title={
                          axReady
                            ? 'macOS Accessibility permission is active for desktop UI automation'
                            : 'Enable OpsDeck Agent in System Settings > Privacy & Security > Accessibility'
                        }
                        className={`inline-flex items-center gap-1 shrink-0 rounded border px-1.5 py-0.2 font-mono text-[10px] ${
                          axReady
                            ? 'border-[#27a644]/35 bg-[#27a644]/10 text-[#27a644]'
                            : 'border-[#f0bf00]/40 bg-[#f0bf00]/10 text-[#f0bf00]'
                        }`}
                      >
                        <span className={`size-1.5 rounded-full ${axReady ? 'bg-[#27a644]' : 'bg-[#f0bf00]'}`} />
                        {axReady ? 'AX ready' : 'AX permission needed'}
                      </span>
                    </>
                  )}
                </div>
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-1.5 shrink-0">
              {desktopModeControl(false)}
              {tierControl(false)}
              <button
                type="button"
                onClick={() => setSettingsOpen(true)}
                aria-label="Agent settings"
                className="inline-flex min-h-[34px] items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-2.5 text-[12px] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
              >
                <IconSliders className="size-3.5" />
                <span className="hidden sm:inline">Settings</span>
              </button>
            </div>
          </div>
        )}

        {/* Missing Key Warning */}
        {status && !status.ready && (
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#f0bf00]/30 bg-[#f0bf00]/10 px-3 py-2 text-[12px] text-[#f0bf00]">
            <span>No enabled Google AI Studio or Groq API key configured yet.</span>
            <button
              type="button"
              onClick={() => setSettingsOpen(true)}
              className="rounded-md border border-[#f0bf00]/40 bg-[#08090a] px-2.5 py-1 text-[11px] font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
            >
              Add API Key
            </button>
          </div>
        )}

        {/* Subtle Status & Flow-Saved Banner */}
        {(waitingDetail || flowSavedToast) && (
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#23252a] bg-[#141516] px-3 py-1.5 text-[11px] shrink-0">
            {waitingDetail ? (
              <span className="inline-flex items-center gap-1.5 text-[#d0d6e0]">
                <span className="size-1.5 rounded-full bg-[#5e6ad2] animate-pulse" aria-hidden="true" />
                <span className="truncate">{waitingDetail}</span>
              </span>
            ) : (
              <span />
            )}
            {flowSavedToast && (
              <span className="inline-flex items-center gap-1.5 rounded border border-[#27a644]/40 bg-[#27a644]/10 px-2 py-0.5 text-[11px] text-[#27a644]">
                <IconCheck className="size-3" />
                <span className="truncate max-w-[240px]">{flowSavedToast}</span>
                <button
                  type="button"
                  onClick={() => setFlowSavedToast(null)}
                  aria-label="Dismiss flow saved notice"
                  className="text-[#27a644]/80 hover:text-[#27a644]"
                >
                  <IconClose className="size-3" />
                </button>
              </span>
            )}
          </div>
        )}

        {/* Messages Feed */}
        <div className="relative flex-1 min-h-0 flex flex-col">
          <div
            ref={scrollContainerRef}
            onScroll={handleScroll}
            onWheel={cancelProgrammaticScroll}
            onTouchStart={cancelProgrammaticScroll}
            className={`flex-1 min-h-0 overflow-y-auto overscroll-contain ${isSidebar ? 'p-2.5' : 'p-3.5 sm:p-5'}`}
          >
            <div ref={feedContentRef} className={isSidebar ? 'space-y-3' : 'space-y-4'}>
              {visibleMessages.length === 0 && !streamDraft && liveTools.length === 0 && (
                <div className={isSidebar ? 'py-4 text-center space-y-3' : 'max-w-xl mx-auto py-8 text-center space-y-4'}>
                  <div className="inline-flex size-9 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0]">
                    <IconSparkles className="size-4" />
                  </div>
                  <div className="space-y-1">
                    <h2 className={`${isSidebar ? 'text-[13px]' : 'text-[15px]'} font-medium text-[#f7f8f8]`}>
                      {isSidebar ? `${activeDeviceName || 'Desktop'} Copilot` : 'OpsDeck Multi-Device Agent'}
                    </h2>
                    <p className="text-[12px] text-[#8a8f98]">
                      {isSidebar
                        ? 'Ask the agent to inspect or control the device display you are viewing.'
                        : 'Inspect host telemetry, Docker containers, GitHub activity, or run commands across connected devices.'}
                    </p>
                  </div>
                  <div className="grid grid-cols-1 gap-1.5 pt-1 text-left">
                    {starterPrompts.map((q) => (
                      <button
                        key={q}
                        type="button"
                        onClick={() => void sendPromptText(q, false)}
                        className="rounded-lg border border-[#23252a] bg-[#141516] px-3 py-2 text-[12px] text-[#d0d6e0] hover:border-[#34343a] hover:bg-[#1c1c1f] transition-colors"
                      >
                        {q}
                      </button>
                    ))}
                  </div>
                </div>
              )}

              {visibleMessages.map((msg) => {
                const isUser = msg.role === 'user';
                return (
                  <div key={msg.id} className={`flex flex-col ${isUser ? 'items-end' : 'items-start'}`}>
                    <div
                      className={`${
                        isSidebar ? 'max-w-[96%] px-3 py-2 text-[12.5px]' : 'max-w-[92%] sm:max-w-[82%] px-3.5 py-2.5 text-[13px]'
                      } rounded-xl leading-relaxed ${
                        isUser
                          ? 'bg-[#1c1c1f] border border-[#34343a] text-[#f7f8f8]'
                          : 'bg-[#141516] border border-[#23252a] text-[#d0d6e0]'
                      }`}
                    >
                      {msg.toolCalls && msg.toolCalls.length > 0 && (
                        <div className="mb-2 space-y-1.5">
                          {msg.toolCalls.map((tc) => (
                            <details
                              key={tc.id}
                              className="rounded-md border border-[#23252a] bg-[#0f1011] px-2 py-1.5 text-[11px]"
                            >
                              <summary className="flex items-center justify-between gap-2 text-[#d0d6e0]">
                                <code className="font-mono truncate">{tc.name}</code>
                                <span
                                  className={
                                    tc.status === 'error' || tc.status === 'rejected'
                                      ? 'text-[#eb5757]'
                                      : 'text-[#27a644]'
                                  }
                                >
                                  {tc.status || 'done'}
                                </span>
                              </summary>
                              {tc.args && (
                                <pre className="mt-1.5 overflow-x-auto text-[10px] font-mono text-[#8a8f98]">
                                  {JSON.stringify(tc.args, null, 2)}
                                </pre>
                              )}
                              {tc.result && (
                                <pre className="mt-1.5 overflow-x-auto whitespace-pre-wrap text-[10px] font-mono text-[#d0d6e0] border-t border-[#23252a] pt-1.5">
                                  {tc.result}
                                </pre>
                              )}
                            </details>
                          ))}
                        </div>
                      )}

                      {msg.content &&
                        (isUser ? (
                          <div className="whitespace-pre-wrap break-words">{renderUserMessageWithMentions(msg.content)}</div>
                        ) : (
                          <ChatMarkdown content={msg.content} />
                        ))}

                      <MediaAttachmentList attachments={msg.attachments} />

                      {!isUser && msg.modelUsed && (
                        <div className="mt-1.5 text-[10px] font-mono text-[#62666d]">{msg.modelUsed}</div>
                      )}
                    </div>
                  </div>
                );
              })}

              {/* Active streaming / tool progress */}
              {(liveTools.length > 0 || liveAttachments.length > 0 || streamDraft || phaseLabel) && (
                <div className="flex flex-col items-start">
                  <div
                    className={`${
                      isSidebar ? 'max-w-[96%] px-3 py-2 text-[12.5px]' : 'max-w-[92%] sm:max-w-[82%] px-3.5 py-2.5 text-[13px]'
                    } rounded-xl border border-[#23252a] bg-[#141516] text-[#d0d6e0] space-y-2`}
                  >
                    {liveTools.map((tc) => (
                      <div
                        key={tc.id}
                        className="flex items-center justify-between gap-2 rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 py-1.5 text-[11px]"
                      >
                        <code className="font-mono text-[#f7f8f8] truncate">{tc.name}</code>
                        <span
                          className={
                            tc.status === 'running'
                              ? 'text-[#4ea7fc]'
                              : tc.status === 'error' || tc.status === 'rejected'
                                ? 'text-[#eb5757]'
                                : 'text-[#27a644]'
                          }
                        >
                          {tc.status}
                        </span>
                      </div>
                    ))}
                    {streamDraft && <ChatMarkdown content={streamDraft} />}
                    <MediaAttachmentList attachments={liveAttachments} />
                    {phaseLabel && <div className="text-[12px] text-[#8a8f98]">{phaseLabel}</div>}
                  </div>
                </div>
              )}

              {errorMsg && (
                <div className="rounded-lg border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2 text-[12px] text-[#eb5757]">
                  {errorMsg}
                </div>
              )}
            </div>
          </div>

          {!isAtBottom && (
            <button
              type="button"
              onClick={jumpToBottom}
              aria-label="Scroll to latest messages"
              title="Scroll to latest messages"
              className="absolute bottom-3 right-3 sm:bottom-4 sm:right-4 z-10 inline-flex size-9 items-center justify-center rounded-full border border-[#34343a] bg-[#141516]/95 text-[#d0d6e0] shadow-lg backdrop-blur-sm transition-colors hover:border-[#5e6ad2] hover:bg-[#1c1c1f] hover:text-[#f7f8f8] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[#5e6ad2]"
            >
              <IconArrowDown className="size-4" />
            </button>
          )}
        </div>

        {/* Inline Confirmation Banner (Sidebar variant: approve/reject without obscuring VNC canvas) */}
        {isSidebar && pendingConfirm && (
          <div
            role="alertdialog"
            aria-label="Action confirmation required"
            className="border-t border-[#f2c94c]/45 bg-[#141516] px-3 py-2.5 space-y-2 shrink-0"
          >
            <div className="flex items-center justify-between gap-2">
              <span className="text-[10px] font-semibold uppercase tracking-wider text-[#f2c94c]">
                Confirmation Required
              </span>
              <code className="font-mono text-[11px] font-semibold text-[#f7f8f8] truncate">
                {pendingConfirm.toolName}
              </code>
            </div>
            {pendingConfirm.summary && (
              <p className="text-[12px] font-medium text-[#f7f8f8] leading-snug">
                {pendingConfirm.summary}
              </p>
            )}
            <pre className="max-h-20 overflow-y-auto rounded border border-[#23252a] bg-[#08090a] p-2 font-mono text-[10.5px] text-[#d0d6e0] whitespace-pre-wrap break-all">
              {JSON.stringify(pendingConfirm.args, null, 2)}
            </pre>
            {pendingConfirm.toolName === 'antigravity_send_prompt' && (
              <label className="flex items-start gap-2 text-[11px] text-[#d0d6e0] cursor-pointer">
                <input
                  type="checkbox"
                  checked={skipAgyPerms}
                  onChange={(e) => setSkipAgyPerms(e.target.checked)}
                  className="mt-0.5 size-4 accent-[#5e6ad2]"
                />
                <span>Skip CLI prompts (--dangerously-skip-permissions)</span>
              </label>
            )}
            <div className="grid grid-cols-2 gap-2">
              <button
                type="button"
                disabled={confirmBusy}
                onClick={handleDeclineConfirm}
                className="inline-flex min-h-[44px] sm:min-h-[36px] items-center justify-center gap-1 rounded-md border border-[#34343a] bg-[#1c1c1f] px-3 text-[12px] font-medium text-[#d0d6e0] hover:bg-[#23252a] disabled:opacity-50"
              >
                <IconClose className="size-3.5" />
                <span>Reject</span>
              </button>
              <button
                type="button"
                disabled={confirmBusy}
                onClick={handleApproveConfirm}
                className="inline-flex min-h-[44px] sm:min-h-[36px] items-center justify-center gap-1 rounded-md bg-[#27a644] px-3 text-[12px] font-medium text-white hover:bg-[#2eb84d] disabled:opacity-50"
              >
                <IconCheck className="size-3.5" />
                <span>{confirmBusy ? 'Running...' : 'Approve'}</span>
              </button>
            </div>
          </div>
        )}

        {/* Prompt Input Bar */}
        <form
          onSubmit={(e) => {
            e.preventDefault();
            void sendPromptText(input);
          }}
          className={`relative border-t border-[#23252a] bg-[#0f1011] flex flex-col gap-2 shrink-0 ${
            isSidebar ? 'p-2' : 'p-2.5 sm:p-3'
          }`}
        >
          {mentionRange && mentionCandidates.flat.length > 0 && (
            <div
              role="listbox"
              aria-label="Mention devices or Docker containers"
              className="absolute bottom-full left-2 right-2 mb-1.5 z-30 max-h-60 overflow-y-auto rounded-lg border border-[#2c2e33] bg-[#141516] py-1 shadow-xl"
            >
              {mentionCandidates.devices.length > 0 && (
                <div>
                  <div className="px-2.5 py-1 text-[10px] font-medium uppercase tracking-wider text-[#62666d]">
                    Devices
                  </div>
                  {mentionCandidates.devices.map((item, idx) => {
                    const active = idx === mentionIndex;
                    return (
                      <button
                        key={item.key}
                        type="button"
                        role="option"
                        aria-selected={active}
                        onMouseDown={(e) => {
                          e.preventDefault();
                          insertMention(item);
                        }}
                        onMouseEnter={() => setMentionIndex(idx)}
                        className={`flex w-full items-center justify-between gap-2 px-2.5 py-1.5 text-left text-[12px] transition-colors ${
                          active ? 'bg-[#1c1c1f] text-[#f7f8f8]' : 'text-[#d0d6e0] hover:bg-[#1c1c1f]/70'
                        }`}
                      >
                        <span className="flex min-w-0 items-center gap-2">
                          <span
                            className={`size-2 shrink-0 rounded-full ${item.online ? 'bg-[#27a644]' : 'bg-[#62666d]'}`}
                            aria-hidden="true"
                          />
                          <span className="truncate font-medium">{item.label}</span>
                          <span className="truncate font-mono text-[11px] text-[#8a8f98]">{item.subtitle}</span>
                        </span>
                        <span className="shrink-0 font-mono text-[10px] text-[#62666d]">{item.meta}</span>
                      </button>
                    );
                  })}
                </div>
              )}
              {mentionCandidates.containers.length > 0 && (
                <div>
                  <div className="mt-1 border-t border-[#23252a] px-2.5 pb-1 pt-1.5 text-[10px] font-medium uppercase tracking-wider text-[#62666d]">
                    Containers
                  </div>
                  {mentionCandidates.containers.map((item, localIdx) => {
                    const idx = mentionCandidates.devices.length + localIdx;
                    const active = idx === mentionIndex;
                    return (
                      <button
                        key={item.key}
                        type="button"
                        role="option"
                        aria-selected={active}
                        onMouseDown={(e) => {
                          e.preventDefault();
                          insertMention(item);
                        }}
                        onMouseEnter={() => setMentionIndex(idx)}
                        className={`flex w-full items-center justify-between gap-2 px-2.5 py-1.5 text-left text-[12px] transition-colors ${
                          active ? 'bg-[#1c1c1f] text-[#f7f8f8]' : 'text-[#d0d6e0] hover:bg-[#1c1c1f]/70'
                        }`}
                      >
                        <span className="flex min-w-0 items-center gap-2">
                          <span
                            className={`size-2 shrink-0 rounded-full ${item.online ? 'bg-[#27a644]' : 'bg-[#eb5757]'}`}
                            aria-hidden="true"
                          />
                          <span className="truncate font-mono text-[12px]">{item.label}</span>
                        </span>
                        <span className="shrink-0 rounded border border-[#23252a] bg-[#0f1011] px-1.5 py-0.5 text-[10px] text-[#8a8f98]">
                          {item.subtitle}
                        </span>
                      </button>
                    );
                  })}
                </div>
              )}
            </div>
          )}
          {pendingFiles.length > 0 && (
            <div className="flex flex-wrap gap-1.5" aria-label="Pending attachments">
              {pendingFiles.map((item) => (
                <div
                  key={item.localId}
                  className="inline-flex max-w-full sm:max-w-[230px] items-center gap-2 rounded-lg border border-[#23252a] bg-[#141516] pl-1.5 pr-1 py-1"
                >
                  {item.previewUrl ? (
                    <img
                      src={item.previewUrl}
                      alt={item.file.name}
                      className="size-8 shrink-0 rounded object-cover border border-[#23252a]"
                    />
                  ) : (
                    <div className="inline-flex size-8 shrink-0 items-center justify-center rounded border border-[#23252a] bg-[#08090a] text-[#d0d6e0]">
                      <IconFile className="size-4" />
                    </div>
                  )}
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-[11px] font-medium text-[#f7f8f8]">{item.file.name}</div>
                    <div className="font-mono text-[10px] text-[#8a8f98] tabular-nums">
                      {formatFileSize(item.file.size)}
                    </div>
                  </div>
                  <button
                    type="button"
                    disabled={sending}
                    onClick={() => removePendingFile(item.localId)}
                    aria-label={`Remove ${item.file.name}`}
                    className="inline-flex size-7 shrink-0 items-center justify-center rounded-md text-[#8a8f98] hover:bg-[#1c1c1f] hover:text-[#f7f8f8] disabled:opacity-40"
                  >
                    <IconClose className="size-3.5" />
                  </button>
                </div>
              ))}
            </div>
          )}

          <div className="flex items-end gap-1.5 sm:gap-2">
            <input
              ref={fileInputRef}
              type="file"
              multiple
              className="hidden"
              onChange={(e) => {
                if (e.currentTarget.files) {
                  addPendingFiles(e.currentTarget.files);
                }
                e.currentTarget.value = '';
              }}
            />
            <button
              type="button"
              disabled={sending}
              onClick={() => fileInputRef.current?.click()}
              aria-label="Attach files"
              title="Attach files (max 4, up to 10 MB each)"
              className="inline-flex min-h-[44px] min-w-[44px] shrink-0 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:border-[#34343a] hover:bg-[#1c1c1f] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[#5e6ad2] disabled:opacity-40"
            >
              <IconPaperclip className="size-4" />
            </button>
            <textarea
              ref={textareaRef}
              rows={1}
              value={input}
              onChange={(e) => {
                const val = e.target.value;
                const caret = e.target.selectionStart ?? val.length;
                setInput(val);
                syncMentionTrigger(val, caret);
              }}
              onClick={(e) => {
                const el = e.currentTarget;
                syncMentionTrigger(el.value, el.selectionStart ?? el.value.length);
              }}
              onPaste={handlePaste}
              onKeyDown={(e) => {
                const popoverOpen = Boolean(mentionRange) && mentionCandidates.flat.length > 0;
                if (popoverOpen) {
                  if (e.key === 'ArrowDown') {
                    e.preventDefault();
                    setMentionIndex((prev) => (prev + 1) % mentionCandidates.flat.length);
                    return;
                  }
                  if (e.key === 'ArrowUp') {
                    e.preventDefault();
                    setMentionIndex((prev) => (prev - 1 + mentionCandidates.flat.length) % mentionCandidates.flat.length);
                    return;
                  }
                  if (e.key === 'Enter' || e.key === 'Tab') {
                    e.preventDefault();
                    insertMention(mentionCandidates.flat[mentionIndex] ?? mentionCandidates.flat[0]);
                    return;
                  }
                  if (e.key === 'Escape') {
                    e.preventDefault();
                    setMentionRange(null);
                    return;
                  }
                }
                if (e.key === 'Enter' && !e.shiftKey) {
                  e.preventDefault();
                  void sendPromptText(input);
                }
              }}
              placeholder={
                isSidebar
                  ? `Instruct ${activeDeviceName || 'device'}... (@ to mention)`
                  : 'Message Agent... (type @ to mention a device or container)'
              }
              className="flex-1 min-w-0 min-h-[44px] max-h-32 resize-y rounded-lg border border-[#23252a] bg-[#08090a] px-3 py-2.5 text-base md:text-[13px] text-[#f7f8f8] placeholder:text-[#62666d] placeholder:truncate focus:border-[#5e6ad2] focus:outline-none"
            />
            {sending ? (
              <button
                type="button"
                onClick={handleStopTurn}
                aria-label="Stop agent"
                title="Stop active agent turn"
                className="inline-flex min-h-[44px] shrink-0 items-center gap-1.5 rounded-lg border border-[#eb5757]/50 bg-[#eb5757]/15 px-3 text-[12px] font-medium text-[#eb5757] hover:bg-[#eb5757]/25"
              >
                <IconStopFilled className="size-4" />
                <span>Stop</span>
              </button>
            ) : (
              <>
                {!isSidebar && (
                  <button
                    type="button"
                    onClick={startVoiceCall}
                    disabled={!status?.ready}
                    aria-label="Start voice call"
                    title={status?.ttsAvailable ? 'Start Voice Call (Pocket-TTS ready)' : 'Start Voice Call'}
                    className={`${
                      input.trim() || pendingFiles.length > 0 ? 'hidden sm:inline-flex' : 'inline-flex'
                    } min-h-[44px] min-w-[44px] shrink-0 items-center justify-center rounded-lg border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:border-[#34343a] hover:bg-[#1c1c1f] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[#5e6ad2] disabled:opacity-40`}
                  >
                    <IconPhone className="size-4" />
                  </button>
                )}
                <button
                  type="submit"
                  disabled={!input.trim() && pendingFiles.length === 0}
                  aria-label="Send message"
                  className={`${
                    isSidebar
                      ? 'inline-flex min-w-[44px] px-3 justify-center'
                      : `${input.trim() || pendingFiles.length > 0 ? 'inline-flex' : 'hidden sm:inline-flex'} px-3.5`
                  } min-h-[44px] shrink-0 items-center gap-1.5 rounded-lg bg-[#e5e5e6] text-[12px] font-medium text-[#08090a] hover:bg-white disabled:opacity-40`}
                >
                  <IconSend className="size-4" />
                  {!isSidebar && <span className="hidden sm:inline">Send</span>}
                </button>
              </>
            )}
          </div>
        </form>
      </section>

      <VoiceCallOverlay
        open={voiceOpen}
        state={voiceState}
        muted={voiceMuted}
        level={voiceLevel}
        ttsAvailable={voiceTtsAvail}
        ttsSampleRate={voiceTtsRate}
        fallbackSpeech={voiceFallbackSpeech}
        transcript={voiceTranscript}
        replyDraft={voiceReplyDraft}
        activeTool={voiceActiveTool}
        errorMsg={voiceError}
        onToggleMute={() => {
          const next = !voiceMuted;
          setVoiceMuted(next);
          voiceClientRef.current?.setMuted(next);
        }}
        onInterrupt={() => voiceClientRef.current?.triggerBargeIn()}
        onToggleFallbackSpeech={() => {
          const next = !voiceFallbackSpeech;
          setVoiceFallbackSpeech(next);
          voiceClientRef.current?.setFallbackSpeech(next);
        }}
        onEndCall={stopVoiceCall}
      />

      <AgentSettingsDialog
        open={settingsOpen}
        onClose={handleCloseSettings}
        onUpdated={handleSettingsUpdated}
      />

      {!isSidebar && (
        <AgentConfirmDialog
          pending={pendingConfirm}
          skipAgyPerms={skipAgyPerms}
          onSkipAgyPermsChange={setSkipAgyPerms}
          busy={confirmBusy}
          onApprove={handleApproveConfirm}
          onDecline={handleDeclineConfirm}
        />
      )}
    </div>
  );
});
