export function formatBytes(bytes: number | null | undefined): string {
  if (bytes === null || bytes === undefined || !Number.isFinite(bytes)) return '-';
  if (bytes < 1024) return `${bytes} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let value = bytes / 1024;
  let idx = 0;
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024;
    idx += 1;
  }
  return `${value >= 10 ? value.toFixed(1) : value.toFixed(2)} ${units[idx]}`;
}

function formatGBNumber(bytes: number): string {
  const gb = bytes / (1024 * 1024 * 1024);
  if (gb >= 100) return String(Math.round(gb));
  if (gb >= 10) return String(Number(gb.toFixed(1)));
  return String(Number(gb.toFixed(2)));
}

export function formatGB(bytes: number | null | undefined): string {
  if (bytes === null || bytes === undefined || !Number.isFinite(bytes)) return '-';
  return `${formatGBNumber(bytes)} GB`;
}

export function formatGBRange(
  usedBytes: number | null | undefined,
  totalBytes: number | null | undefined,
): string {
  if (
    usedBytes === null ||
    usedBytes === undefined ||
    !Number.isFinite(usedBytes) ||
    totalBytes === null ||
    totalBytes === undefined ||
    !Number.isFinite(totalBytes)
  ) {
    return '-';
  }
  return `${formatGBNumber(usedBytes)} / ${formatGBNumber(totalBytes)} GB`;
}

export function formatUptime(seconds: number | null | undefined): string {
  if (seconds === null || seconds === undefined || !Number.isFinite(seconds)) return '-';
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const mins = Math.floor((seconds % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

export function formatRelativeTime(iso: string | null | undefined): string {
  if (!iso) return '-';
  const ts = Date.parse(iso);
  if (!Number.isFinite(ts)) return '-';
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diffSec < 60) return 'just now';
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `${diffMin}m ago`;
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return `${diffHr}h ago`;
  const diffDay = Math.floor(diffHr / 24);
  if (diffDay < 30) return `${diffDay}d ago`;
  return new Date(ts).toLocaleDateString();
}

export function formatDurationMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms <= 0) return '-';
  return formatUptime(Math.floor(ms / 1000));
}

export function formatUsd(val: number | null | undefined, digits = 4): string {
  if (val === null || val === undefined || !Number.isFinite(val)) return '-';
  return `$${val.toFixed(digits)}`;
}

import type { ManagedDevice, OverviewPayload } from './types';

export function buildServiceUrl(port: number, path = '/', lanIp?: string | null): string {
  const cleanPath = path.startsWith('/') ? path : `/${path}`;
  if (typeof window === 'undefined') {
    return `http://localhost:${port}${cleanPath}`;
  }
  const { protocol, hostname, port: windowPort, origin } = window.location;
  const host = hostname || 'localhost';
  const currentPort = windowPort || (protocol === 'https:' ? '443' : '80');
  if (String(port) === currentPort || (protocol === 'https:' && port === 8000 && !lanIp)) {
    return `${origin}${cleanPath}`;
  }
  if (protocol === 'https:' && lanIp) {
    return `http://${lanIp}:${port}${cleanPath}`;
  }
  return `http://${host}:${port}${cleanPath}`;
}

export function formatOsLabel(os: string | undefined | null): string {
  const lower = (os || '').toLowerCase();
  if (lower === 'darwin' || lower === 'macos') return 'macOS';
  if (lower === 'windows') return 'Windows';
  if (lower === 'linux') return 'Linux';
  if (lower === 'android') return 'Android';
  if (!os) return 'Unknown';
  return os.charAt(0).toUpperCase() + os.slice(1);
}

export function formatKindLabel(kind: string | undefined | null): string {
  const lower = (kind || '').toLowerCase();
  if (lower === 'workstation') return 'Workstation';
  if (lower === 'server') return 'Server';
  if (lower === 'standby') return 'Standby';
  if (!kind) return 'Device';
  return kind.charAt(0).toUpperCase() + kind.slice(1);
}

export function deviceHasToken(device: ManagedDevice): boolean {
  return Boolean(device.hasDeviceToken ?? device.hasToken);
}

export function normalizeDevices(data: OverviewPayload): ManagedDevice[] {
  if (Array.isArray(data.devices) && data.devices.length > 0) {
    return data.devices;
  }

  const list: ManagedDevice[] = [];
  const hubId = data.hubDeviceId || data.remote?.alias || 'hub';

  if (data.remote) {
    const serverDisks = data.remote.disk ? [data.remote.disk] : [];
    const caps = ['telemetry', 'terminal'];
    if (data.remote.docker.totalCount > 0 || data.remote.docker.reachable) caps.push('docker');
    if ((data.remote.hostServices?.length ?? 0) > 0) caps.push('hostServices');
    if ((data.remote.ports?.length ?? 0) > 0) caps.push('ports');
    list.push({
      id: hubId,
      name: data.remote.hostname || data.remote.alias || 'Hub Host',
      kind: 'server',
      os: 'linux',
      arch: 'amd64',
      transport: 'local',
      online: data.remote.reachable,
      lastSeenAt: data.remote.collectedAt ?? null,
      capabilities: caps,
      alertOffline: true,
      diskThresholdGb: 5,
      enabled: true,
      legacySecretAllowed: false,
      hasDeviceToken: false,
      host: {
        hostname: data.remote.hostname || data.remote.alias || 'Hub Host',
        model: 'Server',
        chip: `${data.remote.cpuCores ?? 0} vCPU`,
        osVersion: data.remote.kernel || 'Linux',
        uptimeSeconds: 0,
        cpuCores: data.remote.cpuCores ?? 0,
        cpuUsagePercent: data.remote.cpuUsagePercent,
        cpuUserPercent: data.remote.cpuUserPercent,
        cpuSystemPercent: data.remote.cpuSystemPercent,
        loadAvg: data.remote.loadAvg ?? [0, 0, 0],
        memoryTotalBytes: data.remote.memoryTotalBytes ?? 0,
        memoryUsedBytes: data.remote.memoryUsedBytes ?? 0,
        memoryUsedPercent: data.remote.memoryUsedPercent ?? 0,
        disks: serverDisks,
        battery: { present: false, percent: null, state: '', powerSource: 'AC' },
        network: { lanIp: data.remote.host || null, tailscaleIp: null, tailscaleDnsName: null, tailscaleState: 'unknown' },
        collectedAt: data.remote.collectedAt,
      },
      docker: data.remote.docker,
      ports: data.remote.ports ?? [],
      hostServices: data.remote.hostServices ?? [],
    });
  }

  if (data.localHost || data.macAgent) {
    list.push({
      id: 'workstation',
      name: data.localHost?.hostname || 'Workstation',
      kind: 'workstation',
      os: 'darwin',
      arch: 'arm64',
      transport: 'ws',
      online: data.macAgent ? data.macAgent.connected : Boolean(data.localHost),
      lastSeenAt: data.macAgent?.lastSeenAt ?? null,
      capabilities: ['telemetry', 'docker', 'ports', 'vnc', 'desktopControl', 'terminal'],
      alertOffline: false,
      diskThresholdGb: 5,
      enabled: true,
      legacySecretAllowed: true,
      hasDeviceToken: false,
      host: data.localHost,
      docker: data.localDocker,
      ports: data.ports,
    });
  }

  if (data.standby) {
    list.push({
      id: data.standby.deviceId,
      name: data.standby.label || data.standby.deviceId,
      kind: 'standby',
      os: 'android',
      arch: data.standby.snapshot?.arch || 'arm64',
      transport: 'ws',
      online: data.standby.connected,
      lastSeenAt: data.standby.lastSeenAt,
      capabilities: ['telemetry', 'standbySync'],
      alertOffline: true,
      diskThresholdGb: 5,
      enabled: true,
      legacySecretAllowed: true,
      hasDeviceToken: false,
      standby: data.standby.snapshot ?? null,
    });
  }

  return list;
}
