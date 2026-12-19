import { UnauthorizedError } from './api';
import type {
  AgentAsyncJob,
  AgentConfirmationRequest,
  AgentFlowSavedEvent,
  AgentMediaAttachment,
  AgentMemoryRecord,
  AgentMessage,
  AgentProviderKey,
  AgentSession,
  AgentSettings,
  AgentStatus,
  AgentToolSpec,
  DesktopFlow,
  DesktopMode,
  DesktopTargetHighlight,
} from './types';

async function requestAgent<T>(url: string, init: RequestInit = {}): Promise<T> {
  const res = await fetch(url, {
    credentials: 'include',
    headers: {
      'Content-Type': 'application/json',
      ...(init.headers ?? {}),
    },
    ...init,
  });
  if (res.status === 401) {
    throw new UnauthorizedError();
  }
  const data = (await res.json().catch(() => ({}))) as { error?: string } & T;
  if (!res.ok) {
    throw new Error(data.error || `Request failed (${res.status})`);
  }
  return data;
}

export function fetchAgentStatus(): Promise<AgentStatus> {
  return requestAgent<AgentStatus>('/api/agent/status');
}

export async function listAgentSessions(): Promise<AgentSession[]> {
  const res = await requestAgent<{ sessions: AgentSession[] }>('/api/agent/sessions');
  return res.sessions ?? [];
}

export async function createAgentSession(title = 'New conversation', tier: 'fast' | 'deep' = 'fast'): Promise<AgentSession> {
  const res = await requestAgent<{ session: AgentSession }>('/api/agent/sessions', {
    method: 'POST',
    body: JSON.stringify({ title, mode: 'chat', tier }),
  });
  return res.session;
}

export function getAgentSession(id: string): Promise<{
  session: AgentSession;
  messages: AgentMessage[];
  jobs: AgentAsyncJob[];
  pendingApprovals?: AgentConfirmationRequest[];
}> {
  return requestAgent(`/api/agent/sessions/${encodeURIComponent(id)}`);
}

export async function updateAgentSession(id: string, patch: { title?: string; tier?: string }): Promise<AgentSession> {
  const res = await requestAgent<{ session: AgentSession }>(`/api/agent/sessions/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: JSON.stringify(patch),
  });
  return res.session;
}

export async function deleteAgentSession(id: string): Promise<void> {
  await requestAgent(`/api/agent/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function cancelAgentSession(sessionId: string): Promise<{ ok: boolean; cancelled: boolean }> {
  return requestAgent(`/api/agent/sessions/${encodeURIComponent(sessionId)}/cancel`, {
    method: 'POST',
  });
}

export async function listDesktopFlows(): Promise<DesktopFlow[]> {
  const res = await requestAgent<{ flows: DesktopFlow[] }>('/api/agent/flows');
  return res.flows ?? [];
}

export function deleteDesktopFlow(id: string): Promise<{ ok: boolean }> {
  return requestAgent(`/api/agent/flows/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

export function confirmAgentApproval(
  approvalId: string,
  decision: 'approve' | 'reject',
  overrideArgs?: Record<string, unknown>,
): Promise<{ ok: boolean; approved: boolean }> {
  return requestAgent(`/api/agent/confirm/${encodeURIComponent(approvalId)}`, {
    method: 'POST',
    body: JSON.stringify({ decision, overrideArgs }),
  });
}

export interface AgentStreamCallbacks {
  onUserSaved?: (msg: AgentMessage) => void;
  onStatus?: (phase: string, tier?: string, detail?: string) => void;
  onToken?: (delta: string) => void;
  onToolStart?: (ev: { id: string; name: string; args?: Record<string, unknown> }) => void;
  onConfirmationRequired?: (req: AgentConfirmationRequest) => void;
  onToolDone?: (ev: { id: string; name: string; status: string; result?: string }) => void;
  onMediaAttached?: (att: AgentMediaAttachment) => void;
  onDesktopTarget?: (target: DesktopTargetHighlight) => void;
  onFlowSaved?: (flow: AgentFlowSavedEvent) => void;
  onDone?: (msg: AgentMessage) => void;
  onError?: (err: string) => void;
}

export async function uploadAgentFiles(files: File[], signal?: AbortSignal): Promise<AgentMediaAttachment[]> {
  const form = new FormData();
  for (const f of files) {
    form.append('files', f);
  }
  const res = await fetch('/api/agent/uploads', {
    method: 'POST',
    credentials: 'include',
    body: form,
    signal,
  });
  if (res.status === 401) {
    throw new UnauthorizedError();
  }
  const data = (await res.json().catch(() => ({}))) as {
    attachments?: AgentMediaAttachment[];
    error?: string;
  };
  if (!res.ok) {
    throw new Error(data.error || `File upload failed (${res.status})`);
  }
  return data.attachments ?? [];
}

export interface AgentChatMention {
  kind: 'device' | 'container';
  id: string;
  label: string;
  deviceId?: string;
}

export async function streamAgentMessage(
  sessionId: string,
  content: string,
  tier: 'fast' | 'deep',
  cb: AgentStreamCallbacks,
  signal?: AbortSignal,
  attachmentIds?: string[],
  desktopMode?: DesktopMode,
  activeDeviceId?: string,
  mentions?: AgentChatMention[],
): Promise<void> {
  const res = await fetch(`/api/agent/sessions/${encodeURIComponent(sessionId)}/messages`, {
    method: 'POST',
    credentials: 'include',
    headers: {
      'Content-Type': 'application/json',
      Accept: 'text/event-stream',
    },
    body: JSON.stringify({
      content,
      tier,
      ...(attachmentIds && attachmentIds.length > 0 ? { attachmentIds } : {}),
      ...(desktopMode ? { desktopMode } : {}),
      ...(activeDeviceId ? { activeDeviceId } : {}),
      ...(mentions && mentions.length > 0 ? { mentions } : {}),
    }),
    signal,
  });

  if (res.status === 401) {
    throw new UnauthorizedError();
  }
  if (!res.ok) {
    const errPayload = (await res.json().catch(() => ({}))) as { error?: string };
    throw new Error(errPayload.error || `Failed (${res.status})`);
  }
  if (!res.body) {
    throw new Error('Streaming response body unavailable');
  }

  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';

  const dispatch = (eventType: string, dataRaw: string) => {
    if (!dataRaw) return;
    let parsed: unknown = {};
    try {
      parsed = JSON.parse(dataRaw);
    } catch {
      return;
    }
    switch (eventType) {
      case 'user_saved':
        cb.onUserSaved?.(parsed as AgentMessage);
        break;
      case 'status': {
        const s = parsed as { phase?: string; tier?: string; detail?: string };
        cb.onStatus?.(s.phase || '', s.tier, s.detail);
        break;
      }
      case 'token': {
        const t = parsed as { delta?: string };
        if (t.delta) cb.onToken?.(t.delta);
        break;
      }
      case 'tool_start':
        cb.onToolStart?.(parsed as { id: string; name: string; args?: Record<string, unknown> });
        break;
      case 'confirmation_required':
        cb.onConfirmationRequired?.(parsed as AgentConfirmationRequest);
        break;
      case 'tool_done':
        cb.onToolDone?.(parsed as { id: string; name: string; status: string; result?: string });
        break;
      case 'media_attached':
        cb.onMediaAttached?.(parsed as AgentMediaAttachment);
        break;
      case 'desktop_target':
        cb.onDesktopTarget?.(parsed as DesktopTargetHighlight);
        break;
      case 'flow_saved':
        cb.onFlowSaved?.(parsed as AgentFlowSavedEvent);
        break;
      case 'done':
        cb.onDone?.(parsed as AgentMessage);
        break;
      case 'error': {
        const e = parsed as { error?: string };
        cb.onError?.(e.error || 'Agent execution failed');
        break;
      }
    }
  };

  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });

    let sepIdx: number;
    while ((sepIdx = buffer.indexOf('\n\n')) !== -1) {
      const frame = buffer.slice(0, sepIdx);
      buffer = buffer.slice(sepIdx + 2);
      if (!frame.trim() || frame.startsWith(':')) continue;

      let eventType = 'message';
      const dataLines: string[] = [];
      for (const rawLine of frame.split('\n')) {
        const line = rawLine.replace(/\r$/, '');
        if (line.startsWith('event:')) {
          eventType = line.slice(6).trim();
        } else if (line.startsWith('data:')) {
          dataLines.push(line.slice(5).trim());
        }
      }
      dispatch(eventType, dataLines.join('\n'));
    }
  }
}

export async function listAgentKeys(): Promise<AgentProviderKey[]> {
  const res = await requestAgent<{ keys: AgentProviderKey[] }>('/api/agent/keys');
  return res.keys ?? [];
}

export async function createAgentKey(input: {
  provider: 'google' | 'groq';
  label: string;
  apiKey: string;
  priority?: number;
}): Promise<AgentProviderKey> {
  const res = await requestAgent<{ key: AgentProviderKey }>('/api/agent/keys', {
    method: 'POST',
    body: JSON.stringify(input),
  });
  return res.key;
}

export async function toggleAgentKey(id: string, enabled: boolean): Promise<AgentProviderKey[]> {
  const res = await requestAgent<{ keys: AgentProviderKey[] }>(`/api/agent/keys/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: JSON.stringify({ enabled }),
  });
  return res.keys ?? [];
}

export async function deleteAgentKey(id: string): Promise<void> {
  await requestAgent(`/api/agent/keys/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export async function testAgentKey(id: string): Promise<{ ok: boolean; message?: string; error?: string }> {
  const res = await fetch(`/api/agent/keys/${encodeURIComponent(id)}/test`, {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
  });
  if (res.status === 401) throw new UnauthorizedError();
  return (await res.json()) as { ok: boolean; message?: string; error?: string };
}

export function getAgentSettings(): Promise<AgentSettings> {
  return requestAgent<AgentSettings>('/api/agent/settings');
}

export function saveAgentSettings(settings: AgentSettings): Promise<AgentSettings> {
  return requestAgent<AgentSettings>('/api/agent/settings', {
    method: 'PUT',
    body: JSON.stringify(settings),
  });
}

export async function listAgentMemory(query = ''): Promise<AgentMemoryRecord[]> {
  const suffix = query.trim() ? `?q=${encodeURIComponent(query.trim())}` : '';
  const res = await requestAgent<{ memories: AgentMemoryRecord[] }>(`/api/agent/memory${suffix}`);
  return res.memories ?? [];
}

export async function createAgentMemory(input: {
  category: string;
  title: string;
  content: string;
}): Promise<AgentMemoryRecord> {
  const res = await requestAgent<{ memory: AgentMemoryRecord }>('/api/agent/memory', {
    method: 'POST',
    body: JSON.stringify(input),
  });
  return res.memory;
}

export async function deleteAgentMemory(id: number): Promise<void> {
  await requestAgent(`/api/agent/memory/${id}`, { method: 'DELETE' });
}

export async function listAgentTools(): Promise<AgentToolSpec[]> {
  const res = await requestAgent<{ tools: AgentToolSpec[] }>('/api/agent/tools');
  return res.tools ?? [];
}
