import { useState } from 'react';
import { controlPrBot, triggerStandbySync } from '../lib/api';
import {
  buildServiceUrl,
  formatBytes,
  formatDurationMs,
  formatGBRange,
  formatKindLabel,
  formatOsLabel,
  formatRelativeTime,
  formatUptime,
  formatUsd,
  normalizeDevices,
} from '../lib/format';
import type { AlertItem, ManagedDevice, OverviewPayload, TabId } from '../lib/types';
import { IconExternalLink, IconPlay, IconRefresh } from '../components/Icons';
import { MeterBar } from '../components/MeterBar';
import { CiStatusIcon, StatusBadge } from '../components/StatusBadge';

interface OverviewViewProps {
  data: OverviewPayload;
  onNavigate: (tab: TabId, deviceId?: string, section?: 'workloads' | 'ports' | 'terminal' | 'vnc' | 'standby') => void;
  onRefresh: () => Promise<void>;
}

function deviceBadge(dev: ManagedDevice): { label: string; tone: 'green' | 'yellow' | 'red' | 'neutral' } {
  if (!dev.enabled) return { label: 'Disabled', tone: 'neutral' };
  if (dev.standby) {
    if (!dev.online) return { label: 'Offline', tone: 'neutral' };
    if (dev.standby.failover.failoverActive) return { label: 'Failover Active', tone: 'yellow' };
    return { label: 'Standby Ready', tone: 'green' };
  }
  if (dev.transport === 'local') {
    return { label: dev.online ? 'Hub Online' : 'Offline', tone: dev.online ? 'green' : 'red' };
  }
  if (!dev.online) return { label: 'Offline', tone: 'neutral' };
  return { label: 'Online', tone: 'green' };
}

export function OverviewView({ data, onNavigate, onRefresh }: OverviewViewProps) {
  const { alerts, github, prAutomation } = data;
  const devices = normalizeDevices(data);
  const hubDevice =
    devices.find((d) => d.id === data.hubDeviceId || d.transport === 'local') ?? devices[0];
  const onlineDevices = devices.filter((d) => d.online).length;

  const allPrs = github.openPrs?.length ? github.openPrs : [...github.reviewRequests, ...github.authoredPrs];
  const [startingPrBot, setStartingPrBot] = useState(false);
  const [syncingStandbyId, setSyncingStandbyId] = useState<string | null>(null);

  const prEnabled = prAutomation.enabled !== false;
  const prBot = prAutomation.status?.bot;
  const prSurfing = prAutomation.status?.surfing;
  const prAnalytics = prAutomation.status?.analytics;
  const prAccounts = prAutomation.insights?.accounts ?? {};
  const prBalance = Object.values(prAccounts).reduce(
    (sum, a) => sum + (typeof a.pr?.balance === 'number' ? a.pr.balance : 0),
    0,
  );
  const hasPrBalance = Object.values(prAccounts).some((a) => typeof a.pr?.balance === 'number');
  const prDisplayHost = (() => {
    const raw = prAutomation.publicUrl || prAutomation.baseUrl || '';
    if (!raw) return 'PR Automation';
    try {
      return new URL(raw).host || raw;
    } catch {
      return raw;
    }
  })();

  const totalRunningContainers = devices.reduce(
    (sum, dev) => sum + (dev.docker?.runningCount ?? 0),
    0,
  );

  async function handleQuickStartPrBot() {
    setStartingPrBot(true);
    try {
      await controlPrBot('start');
      await onRefresh();
    } finally {
      setStartingPrBot(false);
    }
  }

  async function handleQuickSyncStandby(deviceId: string) {
    setSyncingStandbyId(deviceId);
    try {
      await triggerStandbySync(deviceId);
      await onRefresh();
    } finally {
      setSyncingStandbyId(null);
    }
  }

  function resolveAlertTargetDeviceId(alert: AlertItem): string | undefined {
    if (alert.deviceId) return alert.deviceId;
    if (alert.link) {
      try {
        const u = new URL(alert.link, 'http://localhost');
        const dev = u.searchParams.get('device');
        if (dev) return dev;
      } catch {
        // ignore malformed link
      }
    }
    if (alert.source === 'server') return hubDevice?.id;
    if (alert.source === 'local' || alert.source === 'docker') {
      return devices.find((d) => d.kind === 'workstation')?.id ?? hubDevice?.id;
    }
    return undefined;
  }

  return (
    <div className="space-y-8">
      {/* Header + Status */}
      <header className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">Overview</h1>
            <p className="mt-1 text-sm text-[#8a8f98]">
              Hub: {hubDevice?.name ?? data.hubDeviceId ?? 'Local'} · {onlineDevices}/{devices.length} devices online
              {github.account ? ` · @${github.account}` : ''}
            </p>
          </div>
          {alerts.length === 0 && (
            <div className="flex items-center gap-2.5">
              <StatusBadge label="Nominal" tone="green" />
              <span className="font-mono text-xs text-[#8a8f98] tabular-nums">
                {totalRunningContainers} active containers
              </span>
            </div>
          )}
        </div>

        {alerts.length > 0 && (
          <section className="space-y-2" aria-label="Active system alerts">
            {alerts.map((alert) => (
              <div
                key={alert.id}
                role="alert"
                className={`rounded-xl border px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-2 bg-[#0f1011] ${
                  alert.severity === 'critical' ? 'border-[#eb5757]/45' : 'border-[#f0bf00]/45'
                }`}
              >
                <div className="space-y-0.5">
                  <div className="flex items-center gap-2">
                    <StatusBadge
                      label={alert.severity === 'critical' ? 'Critical' : 'Warning'}
                      tone={alert.severity === 'critical' ? 'red' : 'yellow'}
                    />
                    <span className="text-sm font-medium text-[#f7f8f8]">{alert.title}</span>
                  </div>
                  <p className="text-xs text-[#8a8f98]">{alert.detail}</p>
                </div>
                <button
                  type="button"
                  onClick={() =>
                    onNavigate(
                      alert.source === 'prbot' && prEnabled
                        ? 'prbot'
                        : alert.source === 'backup'
                          ? 'backup'
                          : 'devices',
                      resolveAlertTargetDeviceId(alert),
                    )
                  }
                  className="tap-target self-start sm:self-center rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  Inspect
                </button>
              </div>
            ))}
          </section>
        )}
      </header>

      {/* Devices Section */}
      <section className="space-y-3" aria-label="Managed devices">
        <div className="flex items-baseline justify-between gap-2">
          <h2 className="text-[11px] font-medium uppercase tracking-wider text-[#8a8f98]">Devices</h2>
          <button
            type="button"
            onClick={() => onNavigate('devices', devices[0]?.id)}
            className="text-xs font-medium text-[#4ea7fc] hover:underline"
          >
            Manage devices
          </button>
        </div>

        {devices.length === 0 ? (
          <div className="surface-card p-5 text-xs text-[#8a8f98]">
            No devices registered yet. Open Devices to register and enroll a node.
          </div>
        ) : (
          <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
            {devices.map((dev) => {
              const badge = deviceBadge(dev);
              const host = dev.host ?? null;
              const docker = dev.docker ?? null;
              const ports = dev.ports ?? [];
              const hostServices = dev.hostServices ?? [];
              const standbySnap = dev.standby ?? null;
              const openableActive = ports.filter((p) => p.status === 'running' && p.openableHttp);
              const activeNative = hostServices.filter((s) => s.status === 'running').length;
              const standbyGuard = Boolean(
                standbySnap?.failover.failoverActive || standbySnap?.failover.dbDirtyLock,
              );
              const standbyHealthy = standbySnap?.healthChecks.filter((c) => c.healthy).length ?? 0;
              const standbyChecksTotal = standbySnap?.healthChecks.length ?? 0;
              const isStandby = dev.kind === 'standby' || dev.capabilities.includes('standbySync');
              const isSyncing = syncingStandbyId === dev.id;

              return (
                <article key={dev.id} className="surface-card p-5 flex flex-col justify-between gap-4">
                  <div className="space-y-4">
                    <div className="flex items-start justify-between gap-3">
                      <div className="min-w-0">
                        <p className="text-[11px] font-mono uppercase tracking-wider text-[#8a8f98]">
                          {formatKindLabel(dev.kind)} · {formatOsLabel(dev.os)}
                          {dev.transport === 'local' ? ' · Hub' : ''}
                        </p>
                        <h3 className="mt-1 text-lg font-semibold tracking-tight text-[#f7f8f8] truncate">
                          {dev.name}
                        </h3>
                        <p className="mt-0.5 text-xs text-[#8a8f98] truncate">
                          {!dev.online
                            ? dev.lastSeenAt
                              ? `Offline · last seen ${formatRelativeTime(dev.lastSeenAt)}`
                              : 'Waiting for agent connection'
                            : host
                              ? [
                                  host.chip || host.osVersion,
                                  host.uptimeSeconds > 0 ? `up ${formatUptime(host.uptimeSeconds)}` : null,
                                ]
                                  .filter(Boolean)
                                  .join(' · ')
                              : standbySnap
                                ? `${standbySnap.osVersion} · up ${formatUptime(standbySnap.uptimeSeconds)}`
                                : 'Connected'}
                        </p>
                      </div>
                      <div className="flex flex-wrap items-center justify-end gap-1.5">
                        <StatusBadge label={badge.label} tone={badge.tone} />
                        {dev.online && docker?.reachable && (
                          <StatusBadge label="Docker" tone="green" />
                        )}
                      </div>
                    </div>

                    {host ? (
                      <div className="space-y-3">
                        <MeterBar
                          label="CPU"
                          valuePercent={host.cpuUsagePercent}
                          detail={
                            host.cpuUsagePercent !== null
                              ? `${host.cpuUsagePercent}% · ${host.cpuCores} cores`
                              : `${host.cpuCores} cores`
                          }
                        />
                        <MeterBar
                          label="RAM"
                          valuePercent={host.memoryUsedPercent}
                          detail={`${formatBytes(host.memoryUsedBytes)} / ${formatBytes(host.memoryTotalBytes)}`}
                        />
                        {host.disks.length === 1 ? (
                          <MeterBar
                            label={`Storage (${host.disks[0].label})`}
                            valuePercent={host.disks[0].usedPercent}
                            detail={formatGBRange(host.disks[0].usedBytes, host.disks[0].totalBytes)}
                          />
                        ) : host.disks.length > 1 ? (
                          <div className="grid grid-cols-2 gap-3">
                            {host.disks.slice(0, 4).map((d) => (
                              <MeterBar
                                key={d.mount}
                                label={d.label}
                                valuePercent={d.usedPercent}
                                detail={formatGBRange(d.usedBytes, d.totalBytes)}
                                stackOnMobile
                              />
                            ))}
                          </div>
                        ) : null}
                      </div>
                    ) : standbySnap ? (
                      <div className="space-y-3">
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
                        <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-xs text-[#8a8f98] tabular-nums">
                          <span>
                            Probes {standbyHealthy}/{standbyChecksTotal}
                          </span>
                          <span>
                            Sync{' '}
                            {standbySnap.sync.lastSuccessAt
                              ? formatRelativeTime(standbySnap.sync.lastSuccessAt)
                              : standbySnap.sync.state}
                          </span>
                        </div>
                      </div>
                    ) : (
                      <p className="text-xs text-[#8a8f98]">
                        Telemetry populates automatically once this agent connects.
                      </p>
                    )}
                  </div>

                  <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[#23252a] pt-3 text-xs">
                    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[#8a8f98] tabular-nums">
                      {isStandby && standbySnap ? (
                        <span>
                          {standbySnap.failover.dbDirtyLock
                            ? 'db-dirty.lock active'
                            : standbySnap.failover.failoverActive
                              ? 'failover.active'
                              : `${standbySnap.sync.filesUpdated} updated · ${standbySnap.sync.filesSkipped} skipped`}
                        </span>
                      ) : (
                        <>
                          {host?.network?.lanIp && <span>LAN {host.network.lanIp}</span>}
                          {docker && (docker.totalCount > 0 || dev.capabilities.includes('docker')) && (
                            <span>
                              Docker {docker.runningCount}/{docker.totalCount}
                            </span>
                          )}
                          {hostServices.length > 0 && (
                            <span>
                              Services {activeNative}/{hostServices.length}
                            </span>
                          )}
                          {(ports.length > 0 || dev.capabilities.includes('ports')) && (
                            <button
                              type="button"
                              onClick={() => onNavigate('devices', dev.id, 'ports')}
                              className="text-[#4ea7fc] hover:underline"
                            >
                              {ports.length} ports
                            </button>
                          )}
                        </>
                      )}
                    </div>

                    <div className="flex items-center gap-2">
                      {isStandby && (
                        <button
                          type="button"
                          disabled={!dev.online || isSyncing || standbyGuard}
                          onClick={() => void handleQuickSyncStandby(dev.id)}
                          className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-2.5 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] disabled:opacity-45 disabled:cursor-not-allowed"
                        >
                          <IconRefresh className={`size-3.5 ${isSyncing ? 'animate-spin' : ''}`} />
                          <span>{isSyncing ? 'Syncing' : 'Sync'}</span>
                        </button>
                      )}
                      {openableActive.slice(0, 1).map((entry) => (
                        <a
                          key={entry.port}
                          href={buildServiceUrl(entry.port, entry.path, host?.network?.lanIp)}
                          target="_blank"
                          rel="noreferrer"
                          aria-label={`Open ${entry.project} on port ${entry.port}`}
                          title={`Open :${entry.port} (${entry.project})`}
                          className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-2.5 font-mono text-xs text-[#4ea7fc] hover:bg-[#1c1c1f]"
                        >
                          <span>:{entry.port}</span>
                          <IconExternalLink className="size-3.5" />
                        </a>
                      ))}
                      <button
                        type="button"
                        onClick={() => onNavigate('devices', dev.id)}
                        className="tap-target rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                      >
                        Inspect
                      </button>
                    </div>
                  </div>
                </article>
              );
            })}
          </div>
        )}
      </section>

      {/* Operations & Activity Section */}
      <section className="space-y-3" aria-label="Operations and activity">
        <h2 className="text-[11px] font-medium uppercase tracking-wider text-[#8a8f98]">
          Operations &amp; Activity
        </h2>

        <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
          {prEnabled && (
            <article className="surface-card p-5 lg:col-span-5 flex flex-col justify-between gap-4">
              <div className="space-y-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <p className="text-[11px] font-mono uppercase tracking-wider text-[#8a8f98] truncate">
                      {prDisplayHost}
                    </p>
                    <h3 className="mt-1 text-lg font-semibold tracking-tight text-[#f7f8f8]">PR Bot</h3>
                    <p className="mt-0.5 text-xs text-[#8a8f98] font-mono tabular-nums">
                      {prAutomation.sessionExpired
                        ? 'Session expired'
                        : !prAutomation.reachable
                          ? 'Service unreachable'
                          : prBot?.running
                            ? `Up ${formatDurationMs(prBot.uptimeMs)} · restarts ${prBot.restarts ?? 0}`
                            : 'Bot is stopped'}
                    </p>
                  </div>
                  <StatusBadge
                    label={
                      prAutomation.sessionExpired
                        ? 'Auth'
                        : !prAutomation.reachable
                          ? 'Offline'
                          : prBot?.running
                            ? 'Running'
                            : 'Stopped'
                    }
                    tone={
                      prAutomation.sessionExpired
                        ? 'yellow'
                        : !prAutomation.reachable
                          ? 'red'
                          : prBot?.running
                            ? 'green'
                            : 'red'
                    }
                  />
                </div>

                <dl className="grid grid-cols-2 gap-4 rounded-lg border border-[#23252a] bg-[#141516] p-3.5">
                  <div>
                    <dt className="text-[11px] font-medium uppercase tracking-wider text-[#8a8f98]">
                      Balance
                    </dt>
                    <dd className="mt-1 font-mono text-xl font-semibold text-[#f7f8f8] tabular-nums">
                      {hasPrBalance ? formatUsd(prBalance, 4) : '-'}
                    </dd>
                  </div>
                  <div>
                    <dt className="text-[11px] font-medium uppercase tracking-wider text-[#8a8f98]">
                      Today Tasks
                    </dt>
                    <dd className="mt-1 font-mono text-xl font-semibold text-[#f7f8f8] tabular-nums">
                      {prAnalytics ? `${prAnalytics.follow.day}F / ${prAnalytics.like.day}L` : '-'}
                    </dd>
                  </div>
                </dl>

                <dl className="space-y-1.5 text-xs">
                  <div className="flex items-center justify-between gap-2">
                    <dt className="text-[#8a8f98]">Surfing Mode</dt>
                    <dd className="font-mono text-[#d0d6e0] tabular-nums">
                      {prSurfing?.running
                        ? `Running · ${prSurfing.sessionVisits} visits`
                        : prSurfing?.enabled
                          ? 'Idle'
                          : 'Disabled'}
                    </dd>
                  </div>
                  <div className="flex items-center justify-between gap-2">
                    <dt className="text-[#8a8f98]">Active Accounts</dt>
                    <dd className="font-mono text-[#d0d6e0] tabular-nums">
                      {prAutomation.status?.accounts?.totalAccounts ?? Object.keys(prAccounts).length}
                    </dd>
                  </div>
                </dl>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[#23252a] pt-3 text-xs">
                {prAutomation.reachable && !prAutomation.sessionExpired && !prBot?.running ? (
                  <button
                    type="button"
                    disabled={startingPrBot}
                    onClick={() => void handleQuickStartPrBot()}
                    className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#27a644]/50 bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                  >
                    <IconPlay className="size-3.5" />
                    <span>{startingPrBot ? 'Starting...' : 'Start Bot'}</span>
                  </button>
                ) : (
                  <span className="font-mono text-[#8a8f98] tabular-nums">
                    {prAutomation.version?.currentVersion
                      ? `v${prAutomation.version.currentVersion}`
                      : 'Automation worker'}
                  </span>
                )}
                <button
                  type="button"
                  onClick={() => onNavigate('prbot')}
                  className="tap-target rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  Open PR Bot
                </button>
              </div>
            </article>
          )}

          {/* GitHub Activity */}
          <article
            className={`surface-card p-5 ${
              prEnabled ? 'lg:col-span-7' : 'lg:col-span-12'
            } flex flex-col justify-between gap-4`}
          >
            <div className="space-y-3">
              <div className="flex items-baseline justify-between gap-2">
                <div className="flex flex-wrap items-baseline gap-2">
                  <h3 className="text-base font-semibold tracking-tight text-[#f7f8f8]">
                    GitHub Activity
                  </h3>
                  <span className="font-mono text-xs text-[#8a8f98]">
                    {github.account ? `@${github.account} · ` : ''}
                    {allPrs.length} open PRs
                  </span>
                </div>
                <button
                  type="button"
                  onClick={() => onNavigate('github')}
                  className="text-xs font-medium text-[#4ea7fc] hover:underline shrink-0"
                >
                  View all
                </button>
              </div>

              {!github.reachable ? (
                <p className="text-xs text-[#8a8f98]">
                  GitHub unavailable: {github.error ?? 'Check GitHub token configuration.'}
                </p>
              ) : allPrs.length === 0 && github.workflowRuns.length === 0 ? (
                <p className="text-xs text-[#8a8f98]">
                  No open pull requests or recent workflow runs found{github.account ? ` for ${github.account}` : ''}.
                </p>
              ) : (
                <div className="space-y-3">
                  {allPrs.length > 0 && (
                    <div className="rounded-lg border border-[#23252a] bg-[#141516] divide-y divide-[#23252a] overflow-hidden">
                      {allPrs.slice(0, 4).map((pr) => (
                        <a
                          key={`${pr.repo}-${pr.number}`}
                          href={pr.url}
                          target="_blank"
                          rel="noreferrer"
                          className="block px-3.5 py-2.5 hover:bg-[#1c1c1f] transition-colors"
                        >
                          <p className="text-sm font-medium text-[#f7f8f8] leading-snug">
                            {pr.title}
                          </p>
                          <div className="mt-1 flex flex-wrap items-center justify-between gap-2">
                            <span className="font-mono text-xs text-[#8a8f98] break-all">
                              {pr.repo} #{pr.number}
                              {pr.author ? ` · @${pr.author}` : ''}
                            </span>
                            <div className="flex items-center gap-2">
                              <StatusBadge
                                label={
                                  pr.kind === 'review_requested'
                                    ? 'Review'
                                    : pr.isDraft
                                      ? 'Draft'
                                      : pr.kind === 'authored'
                                        ? 'Yours'
                                        : 'Open'
                                }
                                tone={
                                  pr.kind === 'review_requested'
                                    ? 'yellow'
                                    : pr.isDraft
                                      ? 'neutral'
                                      : pr.kind === 'authored'
                                        ? 'green'
                                        : 'blue'
                                }
                              />
                              <span className="font-mono text-[11px] text-[#8a8f98] tabular-nums">
                                {formatRelativeTime(pr.updatedAt)}
                              </span>
                            </div>
                          </div>
                        </a>
                      ))}
                    </div>
                  )}

                  {github.workflowRuns.length > 0 && (
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                      {github.workflowRuns.slice(0, 2).map((run) => (
                        <a
                          key={run.id}
                          href={run.url}
                          target="_blank"
                          rel="noreferrer"
                          className="flex items-center justify-between gap-3 rounded-lg border border-[#23252a] bg-[#141516] px-3.5 py-2 hover:bg-[#1c1c1f] transition-colors"
                        >
                          <div className="min-w-0">
                            <p className="text-xs font-medium text-[#f7f8f8] truncate">
                              {run.repo} · {run.name}
                            </p>
                            <p className="font-mono text-[11px] text-[#8a8f98] truncate">
                              {run.branch} · {formatRelativeTime(run.updatedAt)}
                            </p>
                          </div>
                          <CiStatusIcon status={run.status} conclusion={run.conclusion} />
                        </a>
                      ))}
                    </div>
                  )}
                </div>
              )}
            </div>
          </article>
        </div>
      </section>
    </div>
  );
}
