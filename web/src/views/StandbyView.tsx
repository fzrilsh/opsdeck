import { useState } from 'react';
import { triggerStandbySync } from '../lib/api';
import { formatBytes, formatDurationMs, formatGBRange, formatRelativeTime, formatUptime } from '../lib/format';
import type { StandbyDeviceInfo, StandbySyncStatus } from '../lib/types';
import { IconArchive, IconRefresh } from '../components/Icons';
import { MeterBar } from '../components/MeterBar';
import { EmptyNotice, ErrorNotice } from '../components/StateNotice';
import { StatusBadge } from '../components/StatusBadge';

interface StandbyViewProps {
  embedded?: boolean;
  standby: StandbyDeviceInfo | null | undefined;
  hubName?: string;
  onRefresh: () => void;
  onOpenBackup?: () => void;
}

function syncTone(state: StandbySyncStatus['state'] | undefined): 'green' | 'yellow' | 'red' | 'blue' | 'neutral' {
  switch (state) {
    case 'ok':
      return 'green';
    case 'running':
      return 'blue';
    case 'partial':
    case 'skipped_guard':
      return 'yellow';
    case 'error':
      return 'red';
    default:
      return 'neutral';
  }
}

function syncLabel(state: StandbySyncStatus['state'] | undefined): string {
  switch (state) {
    case 'ok':
      return 'Synced';
    case 'running':
      return 'Syncing';
    case 'partial':
      return 'Partial';
    case 'skipped_guard':
      return 'Guard Locked';
    case 'error':
      return 'Error';
    default:
      return 'Idle';
  }
}

export function StandbyView({
  embedded = false,
  standby,
  hubName = 'hub',
  onRefresh,
  onOpenBackup,
}: StandbyViewProps) {
  const [syncing, setSyncing] = useState(false);
  const [syncFeedback, setSyncFeedback] = useState<string | null>(null);
  const [syncError, setSyncError] = useState<string | null>(null);

  const info: StandbyDeviceInfo = standby ?? {
    deviceId: 'standby',
    label: 'Standby Node',
    connected: false,
    lastSeenAt: null,
    snapshot: null,
  };
  const snap = info.snapshot ?? null;
  const guardActive = Boolean(snap?.failover.failoverActive || snap?.failover.dbDirtyLock);
  const isRunning = syncing || Boolean(snap?.sync.running);

  async function handleTriggerSync() {
    setSyncing(true);
    setSyncError(null);
    setSyncFeedback(null);
    try {
      await triggerStandbySync(info.deviceId);
      setSyncFeedback(`Backup sync request delivered to ${info.label}.`);
      onRefresh();
    } catch (err) {
      setSyncError(err instanceof Error ? err.message : 'Failed to trigger backup sync.');
    } finally {
      setSyncing(false);
    }
  }

  const healthyCount = snap?.healthChecks.filter((c) => c.healthy).length ?? 0;
  const totalChecks = snap?.healthChecks.length ?? 0;
  const runningServices = snap?.services.filter((s) => s.state === 'run').length ?? 0;
  const totalServices = snap?.services.length ?? 0;

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-end justify-between gap-3">
        <div>
          {embedded ? (
            <h2 className="text-xl font-semibold tracking-tight text-[#f7f8f8]">{info.label}</h2>
          ) : (
            <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">{info.label}</h1>
          )}
          <p className="mt-1 font-mono text-xs text-[#8a8f98]">
            {snap
              ? `${snap.deviceId} · ${snap.osVersion} (${snap.arch}) · Uptime ${formatUptime(snap.uptimeSeconds)}`
              : info.lastSeenAt
                ? `${info.deviceId} · Last seen ${formatRelativeTime(info.lastSeenAt)}`
                : `${info.deviceId} · Termux standby server`}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <StatusBadge label={info.connected ? 'Online' : 'Offline'} tone={info.connected ? 'green' : 'neutral'} />
          {snap && (
            <StatusBadge
              label={snap.failover.failoverActive ? 'Failover Active' : 'Standby Ready'}
              tone={snap.failover.failoverActive ? 'yellow' : 'blue'}
            />
          )}
          {snap?.failover.dbDirtyLock && <StatusBadge label="DB Dirty Lock" tone="red" />}
          <a
            href="?tab=backup"
            onClick={(e) => {
              e.preventDefault();
              if (onOpenBackup) {
                onOpenBackup();
              } else {
                window.dispatchEvent(new CustomEvent('opsdeck:navigate', { detail: { tab: 'backup' } }));
              }
            }}
            className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconArchive className="size-3.5" />
            <span>Offsite Backup</span>
          </a>
          <button
            type="button"
            disabled={!info.connected || isRunning || guardActive}
            onClick={() => void handleTriggerSync()}
            title={
              guardActive
                ? 'Blocked while failover.active or db-dirty.lock is active'
                : `Pull incremental backups and pg_dump from ${hubName} to ${info.label}`
            }
            className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#5e6ad2]/60 bg-[#1c1c1f] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#23252a] disabled:opacity-45 disabled:cursor-not-allowed"
          >
            <IconRefresh className={`size-3.5 ${isRunning ? 'animate-spin' : ''}`} />
            <span>{isRunning ? 'Syncing...' : 'Sync Backup'}</span>
          </button>
        </div>
      </header>

      {syncError && <ErrorNotice title="Backup sync failed" message={syncError} />}
      {syncFeedback && (
        <div className="rounded-xl border border-[#27a644]/40 bg-[#27a644]/10 px-4 py-2.5 text-xs text-[#d0d6e0]">
          {syncFeedback}
        </div>
      )}

      {!snap ? (
        <EmptyNotice
          title={`No standby telemetry received yet for ${info.label}`}
          description={`Ensure opsdeck-hp-agent is running on ${info.label} and connected to the hub WebSocket endpoint.`}
          actionLabel="Refresh"
          onAction={onRefresh}
        />
      ) : (
        <div className="space-y-6">
          {/* Resource + Backup / Failover Summary */}
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
            <article className="surface-card p-5 space-y-4">
              <div className="flex items-center justify-between gap-2">
                <h3 className="text-sm font-semibold text-[#f7f8f8]">Device Resources</h3>
                <span className="font-mono text-xs text-[#8a8f98] tabular-nums">
                  {totalServices > 0 ? `sv ${runningServices}/${totalServices}` : 'Termux non-root'}
                </span>
              </div>

              <div className="space-y-3">
                <MeterBar
                  label="RAM"
                  valuePercent={snap.memoryUsedPercent}
                  detail={`${formatBytes(snap.memoryUsedBytes)} / ${formatBytes(snap.memoryTotalBytes)}`}
                />
                {snap.storage && (
                  <MeterBar
                    label={`Storage (${snap.storage.label})`}
                    valuePercent={snap.storage.usedPercent}
                    detail={formatGBRange(snap.storage.usedBytes, snap.storage.totalBytes)}
                  />
                )}
              </div>

              <dl className="grid grid-cols-2 gap-3 border-t border-[#23252a] pt-3 text-xs">
                <div>
                  <dt className="text-[#8a8f98]">Last Seen</dt>
                  <dd className="mt-0.5 font-mono text-[#d0d6e0] tabular-nums">
                    {info.lastSeenAt ? formatRelativeTime(info.lastSeenAt) : '-'}
                  </dd>
                </div>
                <div>
                  <dt className="text-[#8a8f98]">Health Probes</dt>
                  <dd className="mt-0.5 font-mono text-[#d0d6e0] tabular-nums">
                    {healthyCount}/{totalChecks} healthy
                  </dd>
                </div>
              </dl>
            </article>

            <article className="surface-card p-5 space-y-4">
              <div className="flex items-center justify-between gap-2">
                <h3 className="text-sm font-semibold text-[#f7f8f8]">Backup Sync &amp; Split-Brain Guard</h3>
                <StatusBadge label={syncLabel(snap.sync.state)} tone={syncTone(snap.sync.state)} />
              </div>

              {guardActive && (
                <div className="rounded-lg border border-[#f0bf00]/45 bg-[#f0bf00]/10 px-3 py-2 text-xs text-[#f7f8f8]">
                  Split-brain guard active ({snap.failover.failoverActive ? 'failover.active' : ''}
                  {snap.failover.failoverActive && snap.failover.dbDirtyLock ? ' + ' : ''}
                  {snap.failover.dbDirtyLock ? 'db-dirty.lock' : ''}). Automated and manual overwrites from {hubName} are blocked.
                </div>
              )}

              {snap.sync.guardReason && !guardActive && (
                <p className="text-xs text-[#f0bf00]">{snap.sync.guardReason}</p>
              )}
              {snap.sync.error && <p className="text-xs text-[#eb5757] break-all">{snap.sync.error}</p>}

              <dl className="grid grid-cols-2 gap-3 text-xs">
                <div>
                  <dt className="text-[#8a8f98]">Last Successful Sync</dt>
                  <dd className="mt-0.5 font-mono text-[#f7f8f8] tabular-nums">
                    {snap.sync.lastSuccessAt ? formatRelativeTime(snap.sync.lastSuccessAt) : 'Never'}
                  </dd>
                </div>
                <div>
                  <dt className="text-[#8a8f98]">Last Attempt</dt>
                  <dd className="mt-0.5 font-mono text-[#d0d6e0] tabular-nums">
                    {snap.sync.lastAttemptAt
                      ? `${formatRelativeTime(snap.sync.lastAttemptAt)} (${formatDurationMs(snap.sync.durationMs)})`
                      : '-'}
                  </dd>
                </div>
                <div>
                  <dt className="text-[#8a8f98]">Files Delta</dt>
                  <dd className="mt-0.5 font-mono text-[#d0d6e0] tabular-nums">
                    {snap.sync.filesUpdated} updated · {snap.sync.filesSkipped} skipped
                  </dd>
                </div>
                <div>
                  <dt className="text-[#8a8f98]">Transferred</dt>
                  <dd className="mt-0.5 font-mono text-[#d0d6e0] tabular-nums">
                    {formatBytes(snap.sync.bytesTransferred)}
                  </dd>
                </div>
              </dl>

              {snap.sync.pgDatabases && snap.sync.pgDatabases.length > 0 && (
                <div className="border-t border-[#23252a] pt-3 flex flex-wrap items-center gap-1.5 text-xs">
                  <span className="text-[#8a8f98]">Restored PG DBs:</span>
                  {snap.sync.pgDatabases.map((db) => (
                    <span
                      key={db}
                      className="rounded border border-[#23252a] bg-[#141516] px-2 py-0.5 font-mono text-[11px] text-[#d0d6e0]"
                    >
                      {db}
                    </span>
                  ))}
                </div>
              )}
            </article>
          </div>

          {/* Service Health Probes */}
          <section className="space-y-2.5">
            <h3 className="text-[11px] font-medium uppercase tracking-wider text-[#8a8f98]">
              Standby Service Health Probes
            </h3>
            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
              {snap.healthChecks.map((hc) => (
                <div key={hc.name} className="surface-card p-3.5 space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-sm font-medium text-[#f7f8f8] truncate">{hc.name}</span>
                    <StatusBadge label={hc.healthy ? 'Healthy' : 'Down'} tone={hc.healthy ? 'green' : 'red'} />
                  </div>
                  <p className="font-mono text-[11px] text-[#8a8f98] truncate">{hc.target}</p>
                  <p className="font-mono text-[11px] text-[#d0d6e0] tabular-nums">
                    {hc.latencyMs}ms · {hc.detail || (hc.healthy ? 'OK' : 'Failed')}
                  </p>
                </div>
              ))}
            </div>
          </section>

          {/* Backup Targets Breakdown */}
          {snap.sync.targets && snap.sync.targets.length > 0 && (
            <section className="space-y-2.5">
              <h3 className="text-[11px] font-medium uppercase tracking-wider text-[#8a8f98]">
                Sync Targets Breakdown
              </h3>
              <div className="surface-card overflow-hidden">
                <div className="overflow-x-auto">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-[#23252a] bg-[#141516] font-mono text-[11px] uppercase tracking-wider text-[#8a8f98]">
                      <tr>
                        <th className="px-4 py-2.5 font-medium">Target</th>
                        <th className="px-4 py-2.5 font-medium">Updated</th>
                        <th className="px-4 py-2.5 font-medium">Skipped</th>
                        <th className="px-4 py-2.5 font-medium">Bytes</th>
                        <th className="px-4 py-2.5 font-medium">Note</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[#23252a] font-mono">
                      {snap.sync.targets.map((t) => (
                        <tr key={t.name} className="hover:bg-[#141516]/70">
                          <td className="px-4 py-2.5 text-[#f7f8f8]">{t.name}</td>
                          <td className="px-4 py-2.5 text-[#d0d6e0] tabular-nums">{t.filesUpdated}</td>
                          <td className="px-4 py-2.5 text-[#8a8f98] tabular-nums">{t.filesSkipped}</td>
                          <td className="px-4 py-2.5 text-[#d0d6e0] tabular-nums">{formatBytes(t.bytesTransferred)}</td>
                          <td className="px-4 py-2.5 text-[#8a8f98]">{t.error || 'ok'}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            </section>
          )}

          {/* Termux runit services */}
          {snap.services && snap.services.length > 0 && (
            <section className="space-y-2.5">
              <h3 className="text-[11px] font-medium uppercase tracking-wider text-[#8a8f98]">
                Termux Services (sv status)
              </h3>
              <div className="surface-card overflow-hidden">
                <div className="overflow-x-auto">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-[#23252a] bg-[#141516] font-mono text-[11px] uppercase tracking-wider text-[#8a8f98]">
                      <tr>
                        <th className="px-4 py-2.5 font-medium">Service</th>
                        <th className="px-4 py-2.5 font-medium">State</th>
                        <th className="px-4 py-2.5 font-medium">PID</th>
                        <th className="px-4 py-2.5 font-medium">Uptime</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[#23252a] font-mono">
                      {snap.services.map((svc) => (
                        <tr key={svc.name} className="hover:bg-[#141516]/70">
                          <td className="px-4 py-2.5 text-[#f7f8f8]">{svc.name}</td>
                          <td className="px-4 py-2.5">
                            <StatusBadge
                              label={svc.state}
                              tone={svc.state === 'run' ? 'green' : svc.state === 'down' ? 'neutral' : 'red'}
                            />
                          </td>
                          <td className="px-4 py-2.5 text-[#d0d6e0] tabular-nums">{svc.pid ?? '-'}</td>
                          <td className="px-4 py-2.5 text-[#8a8f98] tabular-nums">
                            {svc.uptimeSeconds !== undefined ? formatUptime(svc.uptimeSeconds) : '-'}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            </section>
          )}
        </div>
      )}
    </div>
  );
}
