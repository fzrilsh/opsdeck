import type {
  BackupConfigUpdateRequest,
  BackupPipelineState,
  BackupRunnerId,
  BackupSnapshotInfo,
  BackupStatusView,
  ContainerAction,
  CreateDeviceInput,
  CreateDeviceResponse,
  DockerInventory,
  GitHubSummary,
  LocalHostInfo,
  ManagedDevice,
  OverviewPayload,
  PortEntry,
  PrAutomationConfig,
  PrAutomationSummary,
  PrLogEntry,
  RemoteServerInfo,
  RotateDeviceTokenResponse,
  StandbyDeviceInfo,
  UpdateDeviceInput,
} from './types';

export class UnauthorizedError extends Error {
  constructor() {
    super('Authentication required');
  }
}

function formatNonJsonError(status: number): string {
  if (status === 502 || status === 503 || status === 504) {
    return `Server temporarily unavailable (HTTP ${status}). Retry in a few seconds.`;
  }
  return `Request failed (HTTP ${status}).`;
}

function parseJsonSafe<T>(text: string, res: Response): T {
  if (!text) {
    return {} as T;
  }
  try {
    return JSON.parse(text) as T;
  } catch {
    if (!res.ok) {
      throw new Error(formatNonJsonError(res.status));
    }
    throw new Error(`Unexpected non-JSON response from server (HTTP ${res.status}).`);
  }
}

async function requestJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    credentials: 'same-origin',
    cache: 'no-store',
    headers: {
      'Content-Type': 'application/json',
      ...(init?.headers ?? {}),
    },
    ...init,
  });

  if (res.status === 401) {
    throw new UnauthorizedError();
  }

  const text = await res.text();
  const data = parseJsonSafe<T & { error?: string }>(text, res);

  if (!res.ok) {
    throw new Error(data?.error || `Request failed (${res.status})`);
  }

  return data;
}

export async function getAuthStatus(): Promise<{ authenticated: boolean }> {
  return requestJson('/api/auth/status');
}

export async function loginWithPin(pin: string): Promise<{ authenticated: boolean }> {
  const res = await fetch('/api/auth/login', {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ pin }),
  });
  const data = (await res.json()) as { authenticated?: boolean; error?: string };
  if (!res.ok) {
    throw new Error(data.error || 'Authentication failed');
  }
  return { authenticated: Boolean(data.authenticated) };
}

export async function logoutSession(): Promise<void> {
  await requestJson('/api/auth/logout', { method: 'POST' });
}

export async function changePin(
  currentPin: string,
  newPin: string,
  confirmPin: string,
): Promise<{ ok: boolean; message?: string }> {
  const res = await fetch('/api/auth/change-pin', {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ currentPin, newPin, confirmPin }),
  });

  const text = await res.text();
  const data = parseJsonSafe<{ ok?: boolean; message?: string; error?: string }>(text, res);

  if (res.status === 401 && data.error === 'Authentication required') {
    throw new UnauthorizedError();
  }
  if (!res.ok) {
    throw new Error(data.error || `Failed to update PIN (${res.status})`);
  }
  return { ok: Boolean(data.ok), message: data.message };
}

export async function fetchOverview(refresh = false, signal?: AbortSignal): Promise<OverviewPayload> {
  const query = refresh ? `?refresh=1&_t=${Date.now()}` : `?_t=${Date.now()}`;
  return requestJson(`/api/overview${query}`, { signal });
}

export async function fetchLocalData(refresh = false): Promise<{
  host: LocalHostInfo;
  docker: DockerInventory;
}> {
  const q = refresh ? '?refresh=1' : '';
  const [host, docker] = await Promise.all([
    requestJson<LocalHostInfo>(`/api/local/host${q}`),
    requestJson<DockerInventory>(`/api/local/docker${q}`),
  ]);
  return { host, docker };
}

export async function fetchRemoteServer(refresh = false, deviceId = 'neolite'): Promise<RemoteServerInfo> {
  return requestJson(`/api/remote/${encodeURIComponent(deviceId)}${refresh ? '?refresh=1' : ''}`);
}

export async function fetchStandbyDevice(deviceId: string, refresh = false): Promise<StandbyDeviceInfo> {
  return requestJson(`/api/standby/${encodeURIComponent(deviceId)}${refresh ? '?refresh=1' : ''}`);
}

export async function triggerStandbySync(deviceId: string): Promise<{ ok: boolean; result?: unknown }> {
  return requestJson(`/api/standby/${encodeURIComponent(deviceId)}/sync`, {
    method: 'POST',
  });
}

export async function fetchDevices(): Promise<ManagedDevice[]> {
  const res = await requestJson<{ devices: ManagedDevice[] }>('/api/devices');
  return res.devices ?? [];
}

export async function createDevice(input: CreateDeviceInput): Promise<CreateDeviceResponse> {
  return requestJson<CreateDeviceResponse>('/api/devices', {
    method: 'POST',
    body: JSON.stringify(input),
  });
}

export async function fetchDevice(id: string): Promise<ManagedDevice> {
  return requestJson<ManagedDevice>(`/api/devices/${encodeURIComponent(id)}`);
}

export async function updateDevice(id: string, patch: UpdateDeviceInput): Promise<ManagedDevice> {
  const res = await requestJson<{ device: ManagedDevice }>(`/api/devices/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: JSON.stringify(patch),
  });
  return res.device;
}

export async function deleteDevice(id: string): Promise<{ ok: boolean }> {
  return requestJson<{ ok: boolean }>(`/api/devices/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

export async function rotateDeviceToken(id: string): Promise<RotateDeviceTokenResponse> {
  return requestJson<RotateDeviceTokenResponse>(`/api/devices/${encodeURIComponent(id)}/rotate-token`, {
    method: 'POST',
  });
}

export async function revokeDeviceToken(id: string): Promise<{ ok: boolean }> {
  return requestJson<{ ok: boolean }>(`/api/devices/${encodeURIComponent(id)}/revoke-token`, {
    method: 'POST',
  });
}

export async function runDeviceContainerAction(
  deviceId: string,
  name: string,
  action: ContainerAction,
): Promise<void> {
  await requestJson(`/api/devices/${encodeURIComponent(deviceId)}/docker/${encodeURIComponent(name)}/${action}`, {
    method: 'POST',
  });
}

export async function fetchDeviceContainerLogs(
  deviceId: string,
  name: string,
  tail: number,
): Promise<{ logs: string }> {
  return requestJson(
    `/api/devices/${encodeURIComponent(deviceId)}/docker/${encodeURIComponent(name)}/logs?tail=${tail}`,
  );
}

export async function fetchDeviceServiceLogs(
  deviceId: string,
  serviceId: string,
  tail: number,
): Promise<{ logs: string }> {
  return requestJson(
    `/api/devices/${encodeURIComponent(deviceId)}/services/${encodeURIComponent(serviceId)}/logs?tail=${tail}`,
  );
}

export async function fetchDeviceVncStatus(
  deviceId: string,
): Promise<{ available: boolean; connected: boolean }> {
  return requestJson(`/api/devices/${encodeURIComponent(deviceId)}/vnc/status`);
}

export async function fetchDeviceTerminalStatus(
  deviceId: string,
): Promise<{ available: boolean; transport: 'ssh' | 'ws'; os: string }> {
  return requestJson(`/api/devices/${encodeURIComponent(deviceId)}/terminal/status`);
}

export async function fetchPrIntegrationConfig(): Promise<PrAutomationConfig> {
  return requestJson<PrAutomationConfig>('/api/integrations/pr-automation');
}

export async function updatePrIntegrationConfig(payload: {
  enabled: boolean;
  baseUrl: string;
  publicUrl: string;
}): Promise<PrAutomationConfig> {
  return requestJson<PrAutomationConfig>('/api/integrations/pr-automation', {
    method: 'PUT',
    body: JSON.stringify(payload),
  });
}

export async function fetchGitHub(refresh = false): Promise<GitHubSummary> {
  return requestJson(`/api/github${refresh ? '?refresh=1' : ''}`);
}

export async function fetchPorts(refresh = false): Promise<{ ports: PortEntry[]; collectedAt: string }> {
  return requestJson(`/api/ports${refresh ? '?refresh=1' : ''}`);
}

export async function runContainerAction(
  target: 'local' | 'remote',
  name: string,
  action: ContainerAction,
  deviceId?: string,
): Promise<void> {
  if (deviceId) {
    await runDeviceContainerAction(deviceId, name, action);
    return;
  }
  const base = target === 'local' ? '/api/local/docker' : '/api/remote/neolite/docker';
  await requestJson(`${base}/${encodeURIComponent(name)}/${action}`, {
    method: 'POST',
  });
}

export async function fetchContainerLogs(
  target: 'local' | 'remote',
  name: string,
  tail: number,
  deviceId?: string,
): Promise<{ logs: string }> {
  if (deviceId) {
    return fetchDeviceContainerLogs(deviceId, name, tail);
  }
  const base = target === 'local' ? '/api/local/docker' : '/api/remote/neolite/docker';
  return requestJson(`${base}/${encodeURIComponent(name)}/logs?tail=${tail}`);
}

export async function fetchHostServiceLogs(
  id: string,
  tail: number,
  deviceId?: string,
): Promise<{ logs: string }> {
  if (deviceId) {
    return fetchDeviceServiceLogs(deviceId, id, tail);
  }
  return requestJson(`/api/remote/neolite/services/${encodeURIComponent(id)}/logs?tail=${tail}`);
}

export async function fetchPrSummary(refresh = false): Promise<PrAutomationSummary> {
  return requestJson(`/api/pr-automation/summary${refresh ? '?refresh=1' : ''}`);
}

export async function loginPrAutomation(password: string): Promise<{ ok: boolean }> {
  return requestJson('/api/pr-automation/login', {
    method: 'POST',
    body: JSON.stringify({ password }),
  });
}

export async function controlPrBot(
  action: ContainerAction,
  accountId?: string,
): Promise<{ ok?: boolean; error?: string | null }> {
  return requestJson(`/api/pr-automation/bot/${action}`, {
    method: 'POST',
    body: JSON.stringify(accountId ? { accountId } : {}),
  });
}

export async function controlPrSurf(
  action: ContainerAction,
  accountId?: string,
): Promise<{ ok?: boolean; error?: string | null }> {
  return requestJson(`/api/pr-automation/surf/${action}`, {
    method: 'POST',
    body: JSON.stringify(accountId ? { accountId } : {}),
  });
}

export async function fetchPrLogs(params: {
  level?: string;
  q?: string;
  limit?: number;
}): Promise<{ entries: PrLogEntry[]; counts?: Record<string, number> }> {
  const sp = new URLSearchParams();
  if (params.level && params.level !== 'ALL') sp.set('level', params.level);
  if (params.q) sp.set('q', params.q);
  sp.set('limit', String(params.limit ?? 80));
  return requestJson(`/api/pr-automation/logs?${sp.toString()}`);
}

export async function getPushConfig(): Promise<{ publicKey: string; subscriptionCount: number }> {
  return requestJson('/api/push/config');
}

export async function subscribeWebPush(
  subscription: PushSubscriptionJSON,
): Promise<{ ok: boolean; subscriptionCount: number }> {
  return requestJson('/api/push/subscribe', {
    method: 'POST',
    body: JSON.stringify({ subscription }),
  });
}

export async function unsubscribeWebPush(
  endpoint: string,
): Promise<{ ok: boolean; subscriptionCount: number }> {
  return requestJson('/api/push/unsubscribe', {
    method: 'POST',
    body: JSON.stringify({ endpoint }),
  });
}

export async function sendTestPush(): Promise<{
  ok: boolean;
  sent: number;
  failed: number;
  removed?: number;
  errors?: string[];
}> {
  return requestJson('/api/push/test', { method: 'POST' });
}

export async function fetchBackupStatus(): Promise<BackupStatusView> {
  return requestJson('/api/backup/status');
}

export async function updateBackupConfig(
  payload: BackupConfigUpdateRequest,
): Promise<BackupStatusView> {
  return requestJson('/api/backup/config', {
    method: 'PUT',
    body: JSON.stringify(payload),
  });
}

export async function testBackupDrive(): Promise<{ ok: boolean; message: string }> {
  return requestJson('/api/backup/test', { method: 'POST' });
}

export async function initBackupRepo(): Promise<{
  ok: boolean;
  message: string;
  alreadyInitialized?: boolean;
}> {
  return requestJson('/api/backup/init', { method: 'POST' });
}

export async function triggerOffsiteBackup(
  runner: BackupRunnerId = 'auto',
): Promise<{
  ok: boolean;
  runner: string;
  pipeline?: BackupPipelineState;
  message?: string;
}> {
  return requestJson('/api/backup/run', {
    method: 'POST',
    body: JSON.stringify({ runner }),
  });
}

export async function verifyBackupIntegrity(): Promise<{
  ok: boolean;
  verifiedAt?: string;
  output?: string;
}> {
  return requestJson('/api/backup/verify', { method: 'POST' });
}

export async function pruneBackupSnapshots(): Promise<{
  ok: boolean;
  output?: string;
}> {
  return requestJson('/api/backup/prune', { method: 'POST' });
}

export async function fetchBackupSnapshots(params?: {
  limit?: number;
  runner?: string;
  tag?: string;
}): Promise<{ snapshots: BackupSnapshotInfo[]; repoInitialized?: boolean }> {
  const sp = new URLSearchParams();
  sp.set('limit', String(params?.limit ?? 20));
  if (params?.runner) sp.set('runner', params.runner);
  if (params?.tag) sp.set('tag', params.tag);
  return requestJson(`/api/backup/snapshots?${sp.toString()}`);
}

export async function downloadRecoveryKit(
  pin: string,
): Promise<{ filename: string; content: string }> {
  const res = await fetch('/api/backup/recovery-kit', {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ pin }),
  });

  if (!res.ok) {
    const text = await res.text();
    let parsedError = '';
    if (text) {
      try {
        const parsed = JSON.parse(text) as { error?: string };
        parsedError = parsed.error || '';
      } catch {
        parsedError = text;
      }
    }

    if (res.status === 401 && parsedError === 'Authentication required') {
      throw new UnauthorizedError();
    }
    if (res.status === 401) {
      throw new Error(parsedError || 'Invalid access PIN.');
    }
    if (res.status === 429) {
      throw new Error(parsedError || 'Too many failed PIN attempts. Wait before retrying.');
    }
    throw new Error(parsedError || `Failed to download recovery kit (${res.status})`);
  }

  const content = await res.text();
  const disposition = res.headers.get('Content-Disposition') || '';
  const match = disposition.match(/filename="?([^";]+)"?/i);
  const filename = match?.[1] || 'opsdeck-recovery-kit.txt';
  return { filename, content };
}

export {
  cancelAgentSession,
  deleteDesktopFlow,
  listDesktopFlows,
  streamAgentMessage,
} from './agentApi';
