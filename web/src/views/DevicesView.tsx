import { useEffect, useState } from 'react';
import {
  deviceHasToken,
  formatBytes,
  formatGBRange,
  formatKindLabel,
  formatOsLabel,
  formatRelativeTime,
  formatUptime,
  normalizeDevices,
} from '../lib/format';
import type {
  ContainerAction,
  HostServiceInfo,
  ManagedDevice,
  OverviewPayload,
  StandbyDeviceInfo,
} from '../lib/types';
import { AddDeviceDialog } from '../components/AddDeviceDialog';
import { ContainerList } from '../components/ContainerList';
import { DevicePortsPanel } from '../components/DevicePortsPanel';
import { DeviceSettingsDialog } from '../components/DeviceSettingsDialog';
import {
  IconLaptop,
  IconPlus,
  IconPorts,
  IconRefresh,
  IconServer,
  IconSettings,
  IconShield,
  IconSmartphone,
  IconTerminal,
} from '../components/Icons';
import { MeterBar } from '../components/MeterBar';
import { SshTerminalPanel } from '../components/SshTerminalPanel';
import { EmptyNotice } from '../components/StateNotice';
import { StatusBadge } from '../components/StatusBadge';
import { VncViewerPanel } from '../components/VncViewerPanel';
import { StandbyView } from './StandbyView';

export type DeviceSection = 'workloads' | 'ports' | 'terminal' | 'vnc' | 'standby';

interface DevicesViewProps {
  data: OverviewPayload;
  selectedDeviceId: string;
  initialSection?: DeviceSection;
  onSelectDevice: (deviceId: string) => void;
  onRefresh: () => void;
  onRequestAction: (
    target: 'local' | 'remote',
    containerName: string,
    action: ContainerAction,
    deviceId?: string,
    deviceName?: string,
  ) => void;
  onOpenLogs: (
    target: 'local' | 'remote',
    containerName: string,
    deviceId?: string,
    deviceName?: string,
  ) => void;
  onOpenHostServiceLogs: (
    id: string,
    name: string,
    deviceId?: string,
    deviceName?: string,
  ) => void;
  onOpenBackup?: () => void;
}

function DeviceKindIcon({ kind, className = 'size-4' }: { kind: ManagedDevice['kind']; className?: string }) {
  if (kind === 'workstation') return <IconLaptop className={className} />;
  if (kind === 'standby') return <IconSmartphone className={className} />;
  return <IconServer className={className} />;
}

function serviceTone(s: HostServiceInfo['status']): 'green' | 'yellow' | 'red' {
  if (s === 'running') return 'green';
  if (s === 'warning') return 'yellow';
  return 'red';
}

function serviceStatusLabel(s: HostServiceInfo['status']): string {
  if (s === 'running') return 'Running';
  if (s === 'warning') return 'Warning';
  return 'Stopped';
}

function deviceStatusMeta(dev: ManagedDevice): {
  label: string;
  tone: 'green' | 'yellow' | 'red' | 'neutral';
  dotClass: string;
} {
  if (!dev.enabled) {
    return { label: 'Disabled', tone: 'neutral', dotClass: 'bg-[#62666d]' };
  }
  if (dev.standby?.failover.failoverActive) {
    return { label: 'Failover Active', tone: 'yellow', dotClass: 'bg-[#f0bf00]' };
  }
  if (!dev.online) {
    return { label: 'Offline', tone: 'red', dotClass: 'bg-[#eb5757]' };
  }
  if (dev.transport === 'local') {
    return { label: 'Hub Online', tone: 'green', dotClass: 'bg-[#27a644]' };
  }
  if (dev.standby) {
    return { label: 'Standby Ready', tone: 'green', dotClass: 'bg-[#27a644]' };
  }
  return { label: 'Online', tone: 'green', dotClass: 'bg-[#27a644]' };
}

function primaryDiskSummary(dev: ManagedDevice): string | null {
  const disks = dev.host?.disks;
  if (disks && disks.length > 0) {
    return `${disks[0].usedPercent}% disk`;
  }
  if (dev.standby?.storage) {
    return `${dev.standby.storage.usedPercent}% disk`;
  }
  return null;
}

interface DeviceDetailViewProps {
  device: ManagedDevice;
  hubDevice?: ManagedDevice;
  initialSection: DeviceSection;
  onRefresh: () => void;
  onOpenSettings: () => void;
  onRequestAction: DevicesViewProps['onRequestAction'];
  onOpenLogs: DevicesViewProps['onOpenLogs'];
  onOpenHostServiceLogs: DevicesViewProps['onOpenHostServiceLogs'];
  onOpenBackup?: () => void;
}

function DeviceDetailView({
  device,
  hubDevice,
  initialSection,
  onRefresh,
  onOpenSettings,
  onRequestAction,
  onOpenLogs,
  onOpenHostServiceLogs,
  onOpenBackup,
}: DeviceDetailViewProps) {
  const caps = device.capabilities ?? [];
  const host = device.host ?? null;
  const docker = device.docker ?? null;
  const ports = device.ports ?? [];
  const hostServices = device.hostServices ?? [];
  const standbySnap = device.standby ?? null;

  const hasPorts = caps.includes('ports') || ports.length > 0;
  const hasTerminal = caps.includes('terminal');
  const hasVnc = caps.includes('vnc') || Boolean(device.vncAvailable);
  const hasStandby = device.kind === 'standby' || caps.includes('standbySync') || Boolean(standbySnap);
  const hasDocker =
    caps.includes('docker') || Boolean(docker && (docker.totalCount > 0 || docker.reachable));
  const hasHostServices = caps.includes('hostServices') || hostServices.length > 0;

  const availableSections: Array<{ id: DeviceSection; label: string }> = [
    { id: 'workloads', label: 'Overview / Workloads' },
    ...(hasPorts ? [{ id: 'ports' as const, label: 'Ports' }] : []),
    ...(hasTerminal ? [{ id: 'terminal' as const, label: 'Terminal' }] : []),
    ...(hasVnc ? [{ id: 'vnc' as const, label: 'Remote Desktop' }] : []),
    ...(hasStandby ? [{ id: 'standby' as const, label: 'Standby' }] : []),
  ];

  const [section, setSection] = useState<DeviceSection>(() =>
    availableSections.some((s) => s.id === initialSection) ? initialSection : 'workloads',
  );

  useEffect(() => {
    if (availableSections.some((s) => s.id === initialSection)) {
      setSection(initialSection);
    } else {
      setSection('workloads');
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [device.id, initialSection, hasPorts, hasTerminal, hasVnc, hasStandby]);

  const statusMeta = deviceStatusMeta(device);
  const activeHostServices = hostServices.filter((s) => s.status === 'running').length;
  const dockerTarget: 'local' | 'remote' = device.transport === 'local' ? 'remote' : 'local';
  const standbyInfo: StandbyDeviceInfo = {
    deviceId: device.id,
    label: device.name,
    connected: device.online,
    lastSeenAt: device.lastSeenAt,
    snapshot: standbySnap,
  };

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-end justify-between gap-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-xl font-semibold tracking-tight text-[#f7f8f8]">{device.name}</h2>
            {device.transport === 'local' && (
              <span className="rounded border border-[#5e6ad2]/45 bg-[#5e6ad2]/15 px-2 py-0.5 font-mono text-[11px] text-[#d0d6e0]">
                Hub
              </span>
            )}
            <span className="rounded border border-[#23252a] bg-[#141516] px-2 py-0.5 font-mono text-[11px] text-[#d0d6e0]">
              {formatOsLabel(device.os)}
              {device.arch ? `/${device.arch}` : ''}
            </span>
          </div>
          <p className="mt-1 font-mono text-xs text-[#8a8f98] break-all">
            {device.id}
            {host
              ? ` · ${[host.chip, host.osVersion, host.uptimeSeconds > 0 ? `up ${formatUptime(host.uptimeSeconds)}` : null]
                  .filter(Boolean)
                  .join(' · ')}`
              : standbySnap
                ? ` · ${standbySnap.osVersion} · up ${formatUptime(standbySnap.uptimeSeconds)}`
                : device.lastSeenAt
                  ? ` · Last seen ${formatRelativeTime(device.lastSeenAt)}`
                  : ''}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <StatusBadge label={statusMeta.label} tone={statusMeta.tone} />
          {device.online && docker?.reachable ? (
            <StatusBadge label="Docker Ready" tone="green" />
          ) : device.online && (docker !== null || caps.includes('docker')) ? (
            device.kind === 'server' ? (
              <StatusBadge label="Docker Down" tone="red" />
            ) : device.kind === 'workstation' ? (
              <StatusBadge label="Docker Off" tone="neutral" />
            ) : null
          ) : null}
          {host?.network?.tailscaleIp && (
            <StatusBadge label={`Tailscale ${host.network.tailscaleIp}`} tone="blue" />
          )}
          {device.transport === 'ws' && !deviceHasToken(device) && device.legacySecretAllowed && (
            <StatusBadge label="Legacy Secret" tone="yellow" />
          )}
          <button
            type="button"
            onClick={onOpenSettings}
            className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconSettings className="size-3.5" />
            <span>Settings</span>
          </button>
        </div>
      </header>

      {!device.enabled && (
        <div role="status" className="surface-card border-[#f0bf00]/40 px-4 py-3 text-xs text-[#d0d6e0]">
          This device is disabled in settings. Enable it to allow agent WebSocket connections.
        </div>
      )}

      {device.enabled && !device.online && (
        <div role="status" className="surface-card px-4 py-3 text-xs text-[#d0d6e0]">
          {device.name} is offline
          {device.lastSeenAt ? ` (last seen ${formatRelativeTime(device.lastSeenAt)})` : ''}.
          Showing last cached telemetry; interactive actions are disabled until the agent reconnects.
        </div>
      )}

      {/* Capability-Driven Sub-tabs */}
      <div className="flex flex-wrap items-center gap-2" role="tablist" aria-label={`${device.name} sections`}>
        {availableSections.map((tab) => {
          const active = section === tab.id;
          return (
            <button
              key={tab.id}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() => setSection(tab.id)}
              className={`tap-target inline-flex items-center gap-2 rounded-md border px-3.5 text-xs font-medium transition-colors ${
                active
                  ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                  : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#141516]'
              }`}
            >
              {tab.id === 'ports' && <IconPorts className="size-3.5" />}
              {tab.id === 'terminal' && <IconTerminal className="size-3.5" />}
              {tab.id === 'vnc' && <IconLaptop className="size-3.5" />}
              {tab.id === 'standby' && <IconShield className="size-3.5" />}
              <span>{tab.label}</span>
              {tab.id === 'workloads' && docker && docker.totalCount > 0 && (
                <span className="font-mono tabular-nums text-[#8a8f98]">
                  {docker.runningCount}/{docker.totalCount}
                </span>
              )}
              {tab.id === 'ports' && (
                <span className="font-mono tabular-nums text-[#8a8f98]">{ports.length}</span>
              )}
            </button>
          );
        })}
      </div>

      {section === 'terminal' && hasTerminal ? (
        <SshTerminalPanel
          deviceId={device.id}
          deviceName={device.name}
          os={device.os}
          host={host?.network?.lanIp ?? device.id}
        />
      ) : section === 'vnc' && hasVnc ? (
        <VncViewerPanel
          deviceId={device.id}
          deviceName={device.name}
          deviceOs={device.os}
          agentOnline={device.online && device.enabled}
        />
      ) : section === 'ports' && hasPorts ? (
        <DevicePortsPanel
          ports={ports}
          hostAddress={host?.network?.lanIp ?? null}
          caption={`${device.name} listening and published ports`}
          subtitle={`Listening daemon ports and container port bindings on ${device.name}.`}
          networkMeta={[
            host?.network?.lanIp ? `LAN ${host.network.lanIp}` : null,
            host?.network?.tailscaleIp ? `Tailscale ${host.network.tailscaleIp}` : null,
          ].filter((v): v is string => Boolean(v))}
        />
      ) : section === 'standby' && hasStandby ? (
        <StandbyView
          embedded
          standby={standbyInfo}
          hubName={hubDevice?.name ?? 'hub'}
          onRefresh={onRefresh}
          onOpenBackup={onOpenBackup}
        />
      ) : (
        <div className="space-y-6">
          {/* Telemetry Grid */}
          {host ? (
            <section
              className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4"
              aria-label={`${device.name} telemetry`}
            >
              <article className="surface-card p-4 space-y-3">
                <div className="flex items-baseline justify-between">
                  <h3 className="text-sm font-semibold text-[#f7f8f8]">Compute &amp; RAM</h3>
                  <span className="font-mono text-xs text-[#8a8f98]">{host.cpuCores} cores</span>
                </div>
                <MeterBar
                  label="CPU Usage"
                  valuePercent={host.cpuUsagePercent}
                  detail={
                    host.cpuUsagePercent !== null
                      ? host.cpuUserPercent != null && host.cpuSystemPercent != null
                        ? `${host.cpuUsagePercent}% (${host.cpuUserPercent}% user · ${host.cpuSystemPercent}% sys)`
                        : `${host.cpuUsagePercent}%`
                      : 'Collecting...'
                  }
                />
                <MeterBar
                  label="RAM"
                  valuePercent={host.memoryUsedPercent}
                  detail={`${formatBytes(host.memoryUsedBytes)} / ${formatBytes(host.memoryTotalBytes)}`}
                />
                {host.loadAvg && (host.loadAvg[0] > 0 || host.loadAvg[1] > 0 || host.loadAvg[2] > 0) && (
                  <p className="font-mono text-xs text-[#8a8f98] tabular-nums">
                    Load avg: {host.loadAvg.join(' · ')}
                  </p>
                )}
              </article>

              <article className="surface-card p-4 space-y-3">
                <h3 className="text-sm font-semibold text-[#f7f8f8]">Storage</h3>
                {host.disks.length === 0 ? (
                  <p className="text-xs text-[#8a8f98]">No disk volumes reported.</p>
                ) : (
                  host.disks.map((d) => (
                    <MeterBar
                      key={d.mount}
                      label={d.label || d.mount}
                      valuePercent={d.usedPercent}
                      detail={formatGBRange(d.usedBytes, d.totalBytes)}
                    />
                  ))
                )}
              </article>

              <article className="surface-card p-4 space-y-2.5 sm:col-span-2 lg:col-span-1">
                <h3 className="text-sm font-semibold text-[#f7f8f8]">Network &amp; System</h3>
                <dl className="space-y-1.5 text-xs">
                  <div className="flex justify-between gap-2">
                    <dt className="text-[#8a8f98]">LAN IP</dt>
                    <dd className="font-mono text-[#f7f8f8]">{host.network?.lanIp ?? 'Unavailable'}</dd>
                  </div>
                  <div className="flex justify-between gap-2">
                    <dt className="text-[#8a8f98]">Tailscale</dt>
                    <dd className="font-mono text-[#f7f8f8]">
                      {host.network?.tailscaleIp ?? host.network?.tailscaleState ?? 'Unavailable'}
                    </dd>
                  </div>
                  {host.battery?.present && (
                    <div className="flex justify-between gap-2">
                      <dt className="text-[#8a8f98]">Battery</dt>
                      <dd className="font-mono text-[#d0d6e0]">
                        {host.battery.percent}% ({host.battery.state})
                      </dd>
                    </div>
                  )}
                  <div className="flex justify-between gap-2">
                    <dt className="text-[#8a8f98]">Alert Policy</dt>
                    <dd className="font-mono text-[#d0d6e0]">
                      {device.alertOffline ? 'Offline ON' : 'Offline OFF'} · Disk &lt; {device.diskThresholdGb} GB
                    </dd>
                  </div>
                </dl>
              </article>
            </section>
          ) : standbySnap ? (
            <section className="grid grid-cols-1 sm:grid-cols-2 gap-4" aria-label={`${device.name} resources`}>
              <article className="surface-card p-4 space-y-3">
                <h3 className="text-sm font-semibold text-[#f7f8f8]">Device Resources</h3>
                <MeterBar
                  label="RAM"
                  valuePercent={standbySnap.memoryUsedPercent}
                  detail={`${formatBytes(standbySnap.memoryUsedBytes)} / ${formatBytes(standbySnap.memoryTotalBytes)}`}
                />
                {standbySnap.storage && (
                  <MeterBar
                    label={`Storage (${standbySnap.storage.label})`}
                    valuePercent={standbySnap.storage.usedPercent}
                    detail={formatGBRange(standbySnap.storage.usedBytes, standbySnap.storage.totalBytes)}
                  />
                )}
              </article>
              <article className="surface-card p-4 space-y-3 flex flex-col justify-between">
                <div className="space-y-2">
                  <h3 className="text-sm font-semibold text-[#f7f8f8]">Standby Sync Summary</h3>
                  <p className="text-xs text-[#8a8f98]">
                    Last sync:{' '}
                    <span className="font-mono text-[#d0d6e0]">
                      {standbySnap.sync.lastSuccessAt
                        ? formatRelativeTime(standbySnap.sync.lastSuccessAt)
                        : standbySnap.sync.state}
                    </span>
                  </p>
                  <p className="text-xs text-[#8a8f98]">
                    Health probes:{' '}
                    <span className="font-mono text-[#d0d6e0]">
                      {standbySnap.healthChecks.filter((c) => c.healthy).length}/{standbySnap.healthChecks.length}
                    </span>
                  </p>
                </div>
                <button
                  type="button"
                  onClick={() => setSection('standby')}
                  className="tap-target self-start rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  Open Standby Controls
                </button>
              </article>
            </section>
          ) : (
            <EmptyNotice
              title={`No telemetry received yet from ${device.name}`}
              description="Once the agent enrolls and connects over WebSocket, live CPU, RAM, storage, and service telemetry will appear here."
              actionLabel="Refresh"
              onAction={onRefresh}
            />
          )}

          {/* Host Services */}
          {hasHostServices && (
            <section className="space-y-3" aria-label="Host services">
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <h3 className="text-lg font-semibold text-[#f7f8f8]">Host Services</h3>
                <span className="font-mono text-xs text-[#8a8f98] tabular-nums">
                  {activeHostServices} healthy / {hostServices.length} total
                </span>
              </div>

              {hostServices.length === 0 ? (
                <EmptyNotice
                  title="No host services reported"
                  description={`Detected background services, tmux sessions, and daemons on ${device.name} will appear here.`}
                />
              ) : (
                <div className="surface-card overflow-hidden">
                  <ul className="divide-y divide-[#23252a]">
                    {hostServices.map((svc) => (
                      <li
                        key={svc.id}
                        className="p-4 flex flex-col lg:flex-row lg:items-center justify-between gap-4"
                      >
                        <div className="min-w-0 space-y-1.5">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="font-mono text-sm font-medium text-[#f7f8f8] break-all">
                              {svc.name}
                            </span>
                            <StatusBadge
                              label={serviceStatusLabel(svc.status)}
                              tone={serviceTone(svc.status)}
                            />
                            <span className="rounded bg-[#141516] border border-[#23252a] px-2 py-0.5 font-mono text-[11px] uppercase text-[#d0d6e0]">
                              {svc.kind}
                            </span>
                            {svc.pid !== null && (
                              <span className="rounded bg-[#141516] border border-[#23252a] px-2 py-0.5 font-mono text-[11px] text-[#8a8f98] tabular-nums">
                                PID {svc.pid}
                              </span>
                            )}
                          </div>

                          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-[#8a8f98]">
                            <span className="font-mono text-[#d0d6e0] break-all max-w-full">
                              {svc.command}
                            </span>
                            {svc.cwd && <span className="font-mono break-all max-w-full">{svc.cwd}</span>}
                            {svc.uptimeText && (
                              <span className="font-mono tabular-nums text-[#d0d6e0]">{svc.uptimeText}</span>
                            )}
                            {svc.memBytes !== null && (
                              <span className="font-mono tabular-nums text-[#d0d6e0]">
                                RAM {formatBytes(svc.memBytes)}
                              </span>
                            )}
                          </div>

                          {svc.detail && (
                            <p className="font-mono text-xs text-[#8a8f98] break-words">{svc.detail}</p>
                          )}
                        </div>

                        {svc.hasLogs && (
                          <div className="flex flex-wrap items-center gap-2 shrink-0">
                            <button
                              type="button"
                              onClick={() => onOpenHostServiceLogs(svc.id, svc.name, device.id, device.name)}
                              className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
                            >
                              <IconTerminal className="size-3.5" />
                              <span>Logs</span>
                            </button>
                          </div>
                        )}
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </section>
          )}

          {/* Docker Containers */}
          {hasDocker && docker && (
            <div className="space-y-3">
              <div className="flex items-baseline justify-between gap-2">
                <h3 className="text-lg font-semibold text-[#f7f8f8]">Docker Containers</h3>
                <span className="font-mono text-xs text-[#8a8f98] tabular-nums">
                  {docker.runningCount} running / {docker.totalCount} total
                </span>
              </div>

              <ContainerList
                target={dockerTarget}
                reachable={docker.reachable}
                error={docker.error}
                containers={docker.containers}
                lanIp={host?.network?.lanIp}
                controlsDisabled={!device.online || !device.enabled}
                onRetry={onRefresh}
                onRequestAction={(t, cName, act) => onRequestAction(t, cName, act, device.id, device.name)}
                onOpenLogs={(t, cName) => onOpenLogs(t, cName, device.id, device.name)}
              />
            </div>
          )}
        </div>
      )}
    </div>
  );
}

export function DevicesView({
  data,
  selectedDeviceId,
  initialSection = 'workloads',
  onSelectDevice,
  onRefresh,
  onRequestAction,
  onOpenLogs,
  onOpenHostServiceLogs,
  onOpenBackup,
}: DevicesViewProps) {
  const devices = normalizeDevices(data);
  const hubDevice = devices.find((d) => d.id === data.hubDeviceId || d.transport === 'local');
  const activeDevice = devices.find((d) => d.id === selectedDeviceId) ?? devices[0];
  const onlineCount = devices.filter((d) => d.online).length;

  const [addOpen, setAddOpen] = useState(false);
  const [settingsDeviceId, setSettingsDeviceId] = useState<string | null>(null);
  const settingsDevice = settingsDeviceId
    ? (devices.find((d) => d.id === settingsDeviceId) ?? null)
    : null;

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">Devices</h1>
          <p className="mt-1 text-sm text-[#8a8f98]">
            Managed workstations, servers, and standby nodes connected to OpsDeck.
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <span className="font-mono text-xs text-[#8a8f98] tabular-nums">
            {onlineCount} online / {devices.length} managed
          </span>
          <button
            type="button"
            onClick={onRefresh}
            aria-label="Refresh devices"
            className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconRefresh className="size-4" />
          </button>
          <button
            type="button"
            onClick={() => setAddOpen(true)}
            className="btn-primary inline-flex items-center gap-1.5 text-xs"
          >
            <IconPlus className="size-3.5" />
            <span>Add Device</span>
          </button>
        </div>
      </header>

      {devices.length === 0 ? (
        <EmptyNotice
          title="No devices registered"
          description="Register your first workstation, server, or standby node to generate an agent install command."
          actionLabel="Add Device"
          onAction={() => setAddOpen(true)}
        />
      ) : (
        <>
          <section
            className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3"
            role="tablist"
            aria-label="Managed devices"
          >
            {devices.map((dev) => {
              const active = dev.id === activeDevice?.id;
              const statusMeta = deviceStatusMeta(dev);
              const diskLabel = primaryDiskSummary(dev);
              const cpuVal = dev.host?.cpuUsagePercent ?? null;
              const memVal = dev.host?.memoryUsedPercent ?? dev.standby?.memoryUsedPercent ?? null;
              const dockerRunning = dev.docker?.runningCount ?? 0;
              const dockerTotal = dev.docker?.totalCount ?? 0;
              const portsCount = dev.ports?.length ?? 0;
              const standbyChecks = dev.standby?.healthChecks ?? [];
              const healthyChecks = standbyChecks.filter((c) => c.healthy).length;

              return (
                <div
                  key={dev.id}
                  className={`relative rounded-xl border transition-colors ${
                    active
                      ? 'border-[#5e6ad2] bg-[#1c1c1f]'
                      : 'border-[#23252a] bg-[#0f1011] hover:bg-[#141516]'
                  }`}
                >
                  <button
                    type="button"
                    role="tab"
                    aria-selected={active}
                    onClick={() => onSelectDevice(dev.id)}
                    className="w-full min-h-[44px] text-left p-4 pr-12 space-y-2.5 rounded-xl"
                  >
                    <div className="flex items-start justify-between gap-2">
                      <div className="flex items-center gap-2 min-w-0">
                        <span className={active ? 'text-[#f7f8f8]' : 'text-[#8a8f98]'}>
                          <DeviceKindIcon kind={dev.kind} />
                        </span>
                        <div className="min-w-0">
                          <p className="text-sm font-semibold text-[#f7f8f8] truncate">{dev.name}</p>
                          <p className="font-mono text-[11px] text-[#8a8f98] truncate">
                            {formatOsLabel(dev.os)} · {formatKindLabel(dev.kind)}
                            {dev.transport === 'local' ? ' · Hub' : ''}
                          </p>
                        </div>
                      </div>
                      <span className="inline-flex items-center gap-1.5 shrink-0 rounded bg-[#141516] border border-[#23252a] px-2 py-0.5 font-mono text-[11px] text-[#d0d6e0]">
                        <span className={`size-1.5 rounded-full ${statusMeta.dotClass}`} aria-hidden="true" />
                        <span>{statusMeta.label}</span>
                      </span>
                    </div>

                    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-xs text-[#8a8f98] tabular-nums">
                      {dev.kind === 'standby' && dev.standby ? (
                        <>
                          <span>RAM {memVal !== null ? `${memVal}%` : '-'}</span>
                          {diskLabel && <span>{diskLabel}</span>}
                          <span>
                            Health {standbyChecks.length > 0 ? `${healthyChecks}/${standbyChecks.length}` : '-'}
                          </span>
                        </>
                      ) : (
                        <>
                          <span>CPU {cpuVal !== null ? `${cpuVal}%` : '-'}</span>
                          <span>RAM {memVal !== null ? `${memVal}%` : '-'}</span>
                          {diskLabel && <span>{diskLabel}</span>}
                          {dockerTotal > 0 && (
                            <span>
                              Docker {dockerRunning}/{dockerTotal}
                            </span>
                          )}
                          {portsCount > 0 && <span>Ports {portsCount}</span>}
                        </>
                      )}
                    </div>
                  </button>

                  <button
                    type="button"
                    onClick={() => setSettingsDeviceId(dev.id)}
                    aria-label={`Settings for ${dev.name}`}
                    title="Device settings"
                    className="absolute top-3 right-3 inline-flex size-8 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
                  >
                    <IconSettings className="size-3.5" />
                  </button>
                </div>
              );
            })}
          </section>

          {activeDevice && (
            <div className="border-t border-[#23252a] pt-6">
              <DeviceDetailView
                device={activeDevice}
                hubDevice={hubDevice}
                initialSection={initialSection}
                onRefresh={onRefresh}
                onOpenSettings={() => setSettingsDeviceId(activeDevice.id)}
                onRequestAction={onRequestAction}
                onOpenLogs={onOpenLogs}
                onOpenHostServiceLogs={onOpenHostServiceLogs}
                onOpenBackup={onOpenBackup}
              />
            </div>
          )}
        </>
      )}

      <AddDeviceDialog
        open={addOpen}
        onClose={() => setAddOpen(false)}
        onCreated={(newId) => {
          onSelectDevice(newId);
          onRefresh();
        }}
      />

      <DeviceSettingsDialog
        device={settingsDevice}
        hubDeviceId={data.hubDeviceId || hubDevice?.id}
        onClose={() => setSettingsDeviceId(null)}
        onUpdated={() => onRefresh()}
        onDeleted={(deletedId) => {
          if (deletedId === activeDevice?.id) {
            const next = devices.find((d) => d.id !== deletedId);
            if (next) onSelectDevice(next.id);
          }
          onRefresh();
        }}
      />
    </div>
  );
}
