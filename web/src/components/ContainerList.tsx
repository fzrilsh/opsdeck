import { useMemo, useState } from 'react';
import { buildServiceUrl, formatBytes } from '../lib/format';
import type { ContainerAction, DockerContainerInfo } from '../lib/types';
import { IconPlay, IconRestart, IconStop, IconTerminal } from './Icons';
import { StatusBadge } from './StatusBadge';
import { EmptyNotice, ErrorNotice } from './StateNotice';

interface ContainerListProps {
  target: 'local' | 'remote';
  reachable: boolean;
  error: string | null;
  containers: DockerContainerInfo[];
  lanIp?: string | null;
  controlsDisabled?: boolean;
  onRetry: () => void;
  onRequestAction: (target: 'local' | 'remote', containerName: string, action: ContainerAction) => void;
  onOpenLogs: (target: 'local' | 'remote', containerName: string) => void;
}

type StateFilter = 'all' | 'running' | 'stopped';

function statusTone(c: DockerContainerInfo): 'green' | 'red' | 'yellow' | 'neutral' {
  if ((c.state === 'running' && c.health === 'unhealthy') || c.state === 'restarting' || c.state === 'dead') {
    return 'red';
  }
  if (c.state === 'running') return 'green';
  if (c.state === 'paused') return 'yellow';
  return 'neutral';
}

function statusLabel(c: DockerContainerInfo): string {
  if (c.state === 'running' && c.health === 'unhealthy') return 'Unhealthy';
  if (c.state === 'running' && c.health === 'healthy') return 'Healthy';
  if (c.state === 'running') return 'Running';
  if (c.state === 'created') return 'Stopped';
  if (c.state === 'exited') return 'Exited';
  return c.state.charAt(0).toUpperCase() + c.state.slice(1);
}

export function ContainerList({
  target,
  reachable,
  error,
  containers,
  lanIp,
  controlsDisabled = false,
  onRetry,
  onRequestAction,
  onOpenLogs,
}: ContainerListProps) {
  const [query, setQuery] = useState('');
  const [filter, setFilter] = useState<StateFilter>('all');

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return containers.filter((c) => {
      if (filter === 'running' && c.state !== 'running') return false;
      if (filter === 'stopped' && c.state === 'running') return false;
      if (!q) return true;
      return (
        c.name.toLowerCase().includes(q) ||
        c.project.toLowerCase().includes(q) ||
        c.image.toLowerCase().includes(q)
      );
    });
  }, [containers, filter, query]);

  const grouped = useMemo(() => {
    const map = new Map<string, DockerContainerInfo[]>();
    for (const c of filtered) {
      const list = map.get(c.project) ?? [];
      list.push(c);
      map.set(c.project, list);
    }
    return Array.from(map.entries());
  }, [filtered]);

  if (!reachable) {
    return (
      <ErrorNotice
        title={target === 'local' ? 'Local Docker unavailable' : 'Remote Docker unavailable'}
        message={error ?? 'Daemon did not respond.'}
        onRetry={onRetry}
      />
    );
  }

  return (
    <section className="space-y-4" aria-label="Docker containers">
      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <div className="flex-1 min-w-0">
          <label htmlFor={`search-${target}`} className="sr-only">
            Filter containers
          </label>
          <input
            id={`search-${target}`}
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Filter by container, stack, or image..."
            className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-sm text-[#f7f8f8] placeholder:text-[#8a8f98]"
          />
        </div>

        <div className="flex items-center gap-2" role="group" aria-label="Container state filter">
          {(['all', 'running', 'stopped'] as StateFilter[]).map((mode) => {
            const active = filter === mode;
            const label = mode.charAt(0).toUpperCase() + mode.slice(1);
            return (
              <button
                key={mode}
                type="button"
                aria-pressed={active}
                onClick={() => setFilter(mode)}
                className={`tap-target rounded-md border px-3.5 text-xs font-medium transition-colors ${
                  active
                    ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                    : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#141516]'
                }`}
              >
                {label}
              </button>
            );
          })}
        </div>
      </div>

      {grouped.length === 0 ? (
        <EmptyNotice
          title="No containers match the current filter"
          description={
            query || filter !== 'all'
              ? 'Clear the search text or switch back to All containers.'
              : 'No containers were reported by the Docker daemon.'
          }
          actionLabel={query || filter !== 'all' ? 'Reset filters' : 'Refresh'}
          onAction={() => {
            setQuery('');
            setFilter('all');
            if (!query && filter === 'all') onRetry();
          }}
        />
      ) : (
        <div className="space-y-5">
          {grouped.map(([project, list]) => {
            const runningInStack = list.filter((c) => c.state === 'running').length;
            return (
              <div key={project} className="space-y-2.5">
                <div className="flex items-center justify-between gap-2 px-1">
                  <h3 className="text-sm font-semibold text-[#f7f8f8] tracking-tight">
                    {project === 'standalone' ? 'Standalone' : project}
                  </h3>
                  <span className="font-mono text-xs text-[#8a8f98] tabular-nums">
                    {runningInStack}/{list.length} running
                  </span>
                </div>

                <div className="space-y-2">
                  {list.map((c) => {
                    const isRunning = c.state === 'running';
                    return (
                      <article
                        key={c.name}
                        className="surface-card p-4 flex flex-col lg:flex-row lg:items-center justify-between gap-4 hover:bg-[#141516] transition-colors"
                      >
                        <div className="min-w-0 space-y-2">
                          <div className="flex flex-wrap items-center gap-2.5">
                            <span className="font-mono text-sm font-medium text-[#f7f8f8]">
                              {c.name}
                            </span>
                            <StatusBadge label={statusLabel(c)} tone={statusTone(c)} />
                            <span className="rounded bg-[#141516] border border-[#23252a] px-2 py-0.5 font-mono text-[11px] text-[#8a8f98]">
                              auto-start: {c.restartPolicy}
                            </span>
                          </div>

                          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-[#8a8f98]">
                            <span className="font-mono truncate max-w-full">{c.image}</span>
                            <span>{c.status}</span>
                            {isRunning && c.cpuPercent !== null && (
                              <span className="font-mono tabular-nums text-[#d0d6e0]">
                                CPU {c.cpuPercent.toFixed(1)}%
                              </span>
                            )}
                            {isRunning && c.memUsageBytes !== null && (
                              <span className="font-mono tabular-nums text-[#d0d6e0]">
                                RAM {formatBytes(c.memUsageBytes)}
                              </span>
                            )}
                          </div>

                          {c.ports.length > 0 && (
                            <div className="flex flex-wrap items-center gap-2 pt-0.5">
                              {c.ports.map((p) => {
                                const canOpen = target === 'local' && isRunning && p.hostPort !== 5432;
                                const label = `${p.hostIp}:${p.hostPort}->${p.containerPort}`;
                                return canOpen ? (
                                  <a
                                    key={`${c.name}-${p.hostPort}-${p.containerPort}`}
                                    href={buildServiceUrl(p.hostPort, '/', lanIp)}
                                    target="_blank"
                                    rel="noreferrer"
                                    className="inline-flex items-center rounded border border-[#23252a] bg-[#141516] px-2 py-0.5 font-mono text-xs text-[#4ea7fc] hover:bg-[#1c1c1f]"
                                  >
                                    {label}
                                  </a>
                                ) : (
                                  <span
                                    key={`${c.name}-${p.hostPort}-${p.containerPort}`}
                                    className="inline-flex items-center rounded border border-[#23252a] bg-[#141516] px-2 py-0.5 font-mono text-xs text-[#d0d6e0]"
                                  >
                                    {label}
                                  </span>
                                );
                              })}
                            </div>
                          )}
                        </div>

                        <div className="flex flex-wrap items-center gap-2 shrink-0">
                          <button
                            type="button"
                            disabled={controlsDisabled}
                            onClick={() => onOpenLogs(target, c.name)}
                            className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8] disabled:opacity-45"
                          >
                            <IconTerminal className="size-3.5" />
                            <span>Logs</span>
                          </button>

                          {!isRunning ? (
                            <button
                              type="button"
                              disabled={controlsDisabled}
                              onClick={() => onRequestAction(target, c.name, 'start')}
                              className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#27a644]/50 bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f] disabled:opacity-45"
                            >
                              <IconPlay className="size-3.5" />
                              <span>Start</span>
                            </button>
                          ) : (
                            <>
                              <button
                                type="button"
                                disabled={controlsDisabled}
                                onClick={() => onRequestAction(target, c.name, 'restart')}
                                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#34343a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f] disabled:opacity-45"
                              >
                                <IconRestart className="size-3.5" />
                                <span>Restart</span>
                              </button>
                              <button
                                type="button"
                                disabled={controlsDisabled}
                                onClick={() => onRequestAction(target, c.name, 'stop')}
                                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#eb5757]/50 bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f] disabled:opacity-45"
                              >
                                <IconStop className="size-3.5" />
                                <span>Stop</span>
                              </button>
                            </>
                          )}
                        </div>
                      </article>
                    );
                  })}
                </div>
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}
