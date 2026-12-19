import { useEffect, useState } from 'react';
import { formatBytes, formatGB, formatGBRange } from '../lib/format';
import type { ContainerAction, HostServiceInfo, PortEntry, RemoteServerInfo } from '../lib/types';
import { ContainerList } from '../components/ContainerList';
import { DevicePortsPanel } from '../components/DevicePortsPanel';
import { IconTerminal } from '../components/Icons';
import { MeterBar } from '../components/MeterBar';
import { SshTerminalPanel } from '../components/SshTerminalPanel';
import { EmptyNotice, ErrorNotice } from '../components/StateNotice';
import { StatusBadge } from '../components/StatusBadge';

interface ServerViewProps {
  embedded?: boolean;
  server: RemoteServerInfo;
  ports: PortEntry[];
  initialSection?: 'workloads' | 'ports' | 'terminal';
  onRefresh: () => void;
  onRequestAction: (target: 'local' | 'remote', containerName: string, action: ContainerAction) => void;
  onOpenLogs: (target: 'local' | 'remote', containerName: string) => void;
  onOpenHostServiceLogs: (id: string, name: string) => void;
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

export function ServerView({
  embedded = false,
  server,
  ports,
  initialSection = 'workloads',
  onRefresh,
  onRequestAction,
  onOpenLogs,
  onOpenHostServiceLogs,
}: ServerViewProps) {
  const hostServices = server.hostServices ?? [];
  const activeHostServices = hostServices.filter((s) => s.status === 'running').length;
  const [section, setSection] = useState<'workloads' | 'ports' | 'terminal'>(initialSection);

  useEffect(() => {
    setSection(initialSection);
  }, [initialSection]);

  const statusText = !server.reachable
    ? 'Offline'
    : server.latencyMs === 0
      ? 'Hub Online'
      : `Online (${server.latencyMs}ms)`;

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-end justify-between gap-3">
        <div>
          {embedded ? (
            <h2 className="text-xl font-semibold tracking-tight text-[#f7f8f8]">
              {server.hostname ?? server.alias}
            </h2>
          ) : (
            <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">
              {server.hostname ?? server.alias}
            </h1>
          )}
          <p className="mt-1 font-mono text-xs text-[#8a8f98]">
            deploy@{server.host}:{server.port}
            {server.kernel ? ` · ${server.kernel}` : ''}
            {server.uptimeText ? ` · ${server.uptimeText}` : ''}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <StatusBadge
            label={statusText}
            tone={server.reachable ? 'green' : 'red'}
          />
        </div>
      </header>

      {!server.reachable ? (
        <ErrorNotice
          title={`Cannot connect to ${server.alias} (${server.host}:${server.port})`}
          message={server.error ?? 'SSH connection failed.'}
          onRetry={onRefresh}
        />
      ) : (
        <>
          <section className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4" aria-label="Remote VPS telemetry">
            <article className="surface-card p-4 space-y-3">
              <div className="flex items-baseline justify-between">
                <h2 className="text-sm font-semibold text-[#f7f8f8]">Compute &amp; RAM</h2>
                <span className="font-mono text-xs text-[#8a8f98]">{server.cpuCores ?? '-'} vCPU</span>
              </div>
              <MeterBar
                label="CPU"
                valuePercent={server.cpuUsagePercent}
                detail={
                  server.cpuUsagePercent !== null
                    ? server.cpuUserPercent != null && server.cpuSystemPercent != null
                      ? `${server.cpuUsagePercent}% (${server.cpuUserPercent}% user · ${server.cpuSystemPercent}% sys)`
                      : `${server.cpuUsagePercent}%`
                    : 'Collecting...'
                }
              />
              <MeterBar
                label="RAM"
                valuePercent={server.memoryUsedPercent}
                detail={`${formatBytes(server.memoryUsedBytes)} / ${formatBytes(server.memoryTotalBytes)} (${server.memoryUsedPercent ?? 0}%)`}
              />
              <MeterBar
                label="Swap"
                valuePercent={server.swapUsedPercent}
                detail={`${formatBytes(server.swapUsedBytes)} / ${formatBytes(server.swapTotalBytes)} (${server.swapUsedPercent ?? 0}%)`}
              />
            </article>

            <article className="surface-card p-4 space-y-3">
              <h2 className="text-sm font-semibold text-[#f7f8f8]">Storage</h2>
              {server.disk ? (
                <MeterBar
                  label={server.disk.label}
                  valuePercent={server.disk.usedPercent}
                  detail={formatGBRange(server.disk.usedBytes, server.disk.totalBytes)}
                />
              ) : (
                <p className="text-xs text-[#8a8f98]">Disk usage unavailable.</p>
              )}
              <p className="font-mono text-xs text-[#8a8f98]">
                Free: {formatGB(server.disk?.availableBytes)}
              </p>
            </article>

            <article className="surface-card p-4 space-y-2 sm:col-span-2 lg:col-span-1">
              <h2 className="text-sm font-semibold text-[#f7f8f8]">Load &amp; Workloads</h2>
              <dl className="space-y-1.5 text-xs">
                <div className="flex justify-between gap-2">
                  <dt className="text-[#8a8f98]">Load Average</dt>
                  <dd className="font-mono text-[#f7f8f8] tabular-nums">
                    {server.loadAvg ? server.loadAvg.join(' · ') : '-'}
                  </dd>
                </div>
                <div className="flex justify-between gap-2">
                  <dt className="text-[#8a8f98]">Docker Containers</dt>
                  <dd className="font-mono text-[#d0d6e0] tabular-nums">
                    {server.docker.runningCount} running / {server.docker.totalCount} total
                  </dd>
                </div>
                <div className="flex justify-between gap-2">
                  <dt className="text-[#8a8f98]">Host Services</dt>
                  <dd className="font-mono text-[#d0d6e0] tabular-nums">
                    {activeHostServices} healthy / {hostServices.length} total
                  </dd>
                </div>
              </dl>
            </article>
          </section>

          <div className="pt-2 space-y-4">
            <div className="flex flex-wrap items-center gap-2" role="tablist" aria-label="Server sections">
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
                <span>Workloads</span>
                <span className="font-mono tabular-nums text-[#8a8f98]">
                  {server.docker.runningCount}/{server.docker.totalCount} · {hostServices.length} native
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
                aria-selected={section === 'terminal'}
                onClick={() => setSection('terminal')}
                className={`tap-target inline-flex items-center gap-2 rounded-md border px-3.5 text-xs font-medium transition-colors ${
                  section === 'terminal'
                    ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                    : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#141516]'
                }`}
              >
                <IconTerminal className="size-3.5" />
                <span>SSH Terminal</span>
              </button>
            </div>

            {section === 'terminal' ? (
              <SshTerminalPanel host={server.host} port={server.port} deviceName={server.hostname ?? server.alias} />
            ) : section === 'ports' ? (
              <DevicePortsPanel
                ports={ports}
                hostAddress={server.host}
                caption={`${server.hostname ?? server.alias} listening and Docker host ports`}
                subtitle={`Host daemon ports and Docker host-published bindings on ${server.hostname ?? server.alias}.`}
                networkMeta={[`Host ${server.host}`, `SSH :${server.port}`]}
              />
            ) : (
              <div className="space-y-6">
                <section className="space-y-3" aria-label="Non-Docker services and projects">
                  <div className="flex flex-wrap items-baseline justify-between gap-2">
                    <h2 className="text-lg font-semibold text-[#f7f8f8]">Non-Docker Services &amp; Projects</h2>
                    <span className="font-mono text-xs text-[#8a8f98] tabular-nums">
                      {activeHostServices} healthy / {hostServices.length} total
                    </span>
                  </div>

                  {hostServices.length === 0 ? (
                    <EmptyNotice
                      title="No host services reported"
                      description={`Tmux sessions, cron tasks, and host daemons on ${server.hostname ?? server.alias} will appear here once detected.`}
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
                                {svc.cwd && (
                                  <span className="font-mono break-all max-w-full">{svc.cwd}</span>
                                )}
                                {svc.uptimeText && (
                                  <span className="font-mono tabular-nums text-[#d0d6e0]">
                                    {svc.uptimeText}
                                  </span>
                                )}
                                {svc.memBytes !== null && (
                                  <span className="font-mono tabular-nums text-[#d0d6e0]">
                                    RAM {formatBytes(svc.memBytes)}
                                  </span>
                                )}
                              </div>

                              <p className="font-mono text-xs text-[#8a8f98] break-words">
                                {svc.detail}
                              </p>
                            </div>

                            {svc.hasLogs && (
                              <div className="flex flex-wrap items-center gap-2 shrink-0">
                                <button
                                  type="button"
                                  onClick={() => onOpenHostServiceLogs(svc.id, svc.name)}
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

                <div className="space-y-3">
                  <div className="flex items-baseline justify-between gap-2">
                    <h2 className="text-lg font-semibold text-[#f7f8f8]">Remote Docker Containers</h2>
                    <span className="font-mono text-xs text-[#8a8f98] tabular-nums">
                      {server.docker.runningCount} running / {server.docker.totalCount} total
                    </span>
                  </div>

                  <ContainerList
                    target="remote"
                    reachable={server.docker.reachable}
                    error={server.docker.error}
                    containers={server.docker.containers}
                    onRetry={onRefresh}
                    onRequestAction={onRequestAction}
                    onOpenLogs={onOpenLogs}
                  />
                </div>
              </div>
            )}
          </div>
        </>
      )}
    </div>
  );
}
