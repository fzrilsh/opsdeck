import { useEffect, useState } from 'react';
import { formatBytes, formatGBRange, formatRelativeTime, formatUptime } from '../lib/format';
import type { ContainerAction, DockerInventory, LocalHostInfo, PortEntry } from '../lib/types';
import { ContainerList } from '../components/ContainerList';
import { DevicePortsPanel } from '../components/DevicePortsPanel';
import { IconLaptop } from '../components/Icons';
import { MeterBar } from '../components/MeterBar';
import { EmptyNotice } from '../components/StateNotice';
import { StatusBadge } from '../components/StatusBadge';
import { VncViewerPanel } from '../components/VncViewerPanel';

interface LocalViewProps {
  embedded?: boolean;
  host: LocalHostInfo | null;
  docker: DockerInventory;
  ports: PortEntry[];
  initialSection?: 'workloads' | 'ports' | 'vnc';
  macAgent?: { connected: boolean; lastSeenAt: string | null };
  onRefresh: () => void;
  onRequestAction: (target: 'local' | 'remote', containerName: string, action: ContainerAction) => void;
  onOpenLogs: (target: 'local' | 'remote', containerName: string) => void;
}

export function LocalView({
  embedded = false,
  host,
  docker,
  ports,
  initialSection = 'workloads',
  macAgent,
  onRefresh,
  onRequestAction,
  onOpenLogs,
}: LocalViewProps) {
  const agentOnline = macAgent ? macAgent.connected : true;
  const [section, setSection] = useState<'workloads' | 'ports' | 'vnc'>(initialSection);

  useEffect(() => {
    setSection(initialSection);
  }, [initialSection]);

  if (!host) {
    return (
      <div className="space-y-6">
        <header className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">Workstation</h1>
            <p className="mt-1 text-sm text-[#8a8f98]">Waiting for outbound WebSocket agent telemetry.</p>
          </div>
          <StatusBadge label={agentOnline ? 'Agent Connected' : 'Agent Offline'} tone={agentOnline ? 'green' : 'neutral'} />
        </header>
        <EmptyNotice
          title="No workstation telemetry received yet"
          description="Ensure opsdeck-agent is running and connected to the hub WebSocket endpoint."
          actionLabel="Refresh"
          onAction={onRefresh}
        />
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-end justify-between gap-3">
        <div>
          {embedded ? (
            <h2 className="text-xl font-semibold tracking-tight text-[#f7f8f8]">{host.hostname}</h2>
          ) : (
            <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">{host.hostname}</h1>
          )}
          <p className="mt-1 text-sm text-[#8a8f98]">
            {host.chip} · {host.model} · {host.osVersion} · Uptime {formatUptime(host.uptimeSeconds)}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <StatusBadge
            label={agentOnline ? 'Agent Online' : 'Agent Offline'}
            tone={agentOnline ? 'green' : 'neutral'}
          />
          <StatusBadge
            label={docker.reachable ? 'Docker Ready' : 'Docker Off'}
            tone={docker.reachable ? 'green' : 'neutral'}
          />
          <StatusBadge
            label={
              host.network.tailscaleIp
                ? `Tailscale ${host.network.tailscaleIp}`
                : `Tailscale ${host.network.tailscaleState}`
            }
            tone={host.network.tailscaleIp ? 'blue' : 'neutral'}
          />
        </div>
      </header>

      {!agentOnline && (
        <div role="status" className="surface-card px-4 py-3 text-xs text-[#d0d6e0]">
          Workstation agent is offline
          {macAgent?.lastSeenAt ? ` (last seen ${formatRelativeTime(macAgent.lastSeenAt)})` : ''}.
          Showing last cached telemetry; container controls are disabled until the device reconnects.
        </div>
      )}

      <section className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4" aria-label="Local hardware metrics">
        <article className="surface-card p-4 space-y-3">
          <div className="flex items-baseline justify-between">
            <h2 className="text-sm font-semibold text-[#f7f8f8]">Compute &amp; RAM</h2>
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
          <p className="font-mono text-xs text-[#8a8f98] tabular-nums">
            Load avg: {host.loadAvg.join(' · ')}
          </p>
        </article>

        <article className="surface-card p-4 space-y-3">
          <h2 className="text-sm font-semibold text-[#f7f8f8]">Storage</h2>
          {host.disks.map((d) => (
            <MeterBar
              key={d.mount}
              label={d.label}
              valuePercent={d.usedPercent}
              detail={formatGBRange(d.usedBytes, d.totalBytes)}
            />
          ))}
        </article>

        <article className="surface-card p-4 space-y-2.5 sm:col-span-2 lg:col-span-1">
          <h2 className="text-sm font-semibold text-[#f7f8f8]">Power &amp; Network</h2>
          <dl className="space-y-1.5 text-xs">
            <div className="flex justify-between gap-2">
              <dt className="text-[#8a8f98]">LAN IP</dt>
              <dd className="font-mono text-[#f7f8f8]">{host.network.lanIp ?? 'Unavailable'}</dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-[#8a8f98]">Tailscale</dt>
              <dd className="font-mono text-[#f7f8f8]">
                {host.network.tailscaleIp ?? host.network.tailscaleState}
              </dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-[#8a8f98]">Battery</dt>
              <dd className="font-mono text-[#d0d6e0]">
                {host.battery.present
                  ? `${host.battery.percent}% (${host.battery.state})`
                  : host.battery.powerSource}
              </dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-[#8a8f98]">Power Source</dt>
              <dd className="font-mono text-[#d0d6e0]">{host.battery.powerSource}</dd>
            </div>
          </dl>
        </article>
      </section>

      <div className="pt-2 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2" role="tablist" aria-label="Workstation sections">
            <button
              type="button"
              role="tab"
              aria-selected={section === 'workloads'}
              onClick={() => setSection('workloads')}
              className={`tap-target inline-flex items-center gap-2 rounded-md border px-3.5 text-xs font-medium transition-colors ${
                section === 'workloads'
                  ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                  : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#141516]'
              }`}
            >
              <span>Containers</span>
              <span className="font-mono tabular-nums text-[#8a8f98]">
                {docker.runningCount}/{docker.totalCount}
              </span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={section === 'ports'}
              onClick={() => setSection('ports')}
              className={`tap-target inline-flex items-center gap-2 rounded-md border px-3.5 text-xs font-medium transition-colors ${
                section === 'ports'
                  ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                  : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#141516]'
              }`}
            >
              <span>Ports</span>
              <span className="font-mono tabular-nums text-[#8a8f98]">{ports.length}</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={section === 'vnc'}
              onClick={() => setSection('vnc')}
              className={`tap-target inline-flex items-center gap-2 rounded-md border px-3.5 text-xs font-medium transition-colors ${
                section === 'vnc'
                  ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                  : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#141516]'
              }`}
            >
              <IconLaptop className="size-3.5" />
              <span>Remote Desktop</span>
            </button>
          </div>
        </div>

        {section === 'vnc' ? (
          <VncViewerPanel deviceName={host.hostname} agentOnline={agentOnline} />
        ) : section === 'workloads' ? (
          <ContainerList
            target="local"
            reachable={docker.reachable}
            error={docker.error}
            containers={docker.containers}
            lanIp={host.network.lanIp}
            controlsDisabled={!agentOnline}
            onRetry={onRefresh}
            onRequestAction={onRequestAction}
            onOpenLogs={onOpenLogs}
          />
        ) : (
          <DevicePortsPanel
            ports={ports}
            hostAddress={host.network.lanIp}
            caption={`${host.hostname} published and service ports`}
            subtitle="Local services bind 0.0.0.0 for LAN access."
            networkMeta={[
              `LAN ${host.network.lanIp ?? 'offline'}`,
              `Tailscale ${host.network.tailscaleIp ?? host.network.tailscaleState}`,
            ]}
          />
        )}
      </div>
    </div>
  );
}
