import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react';
import {
  controlPrBot,
  controlPrSurf,
  fetchPrLogs,
  loginPrAutomation,
} from '../lib/api';
import { formatDurationMs, formatUsd } from '../lib/format';
import type {
  ContainerAction,
  PrAutomationSummary,
  PrLogEntry,
} from '../lib/types';
import {
  IconCheck,
  IconCopy,
  IconExternalLink,
  IconPlay,
  IconRefresh,
  IconRestart,
  IconSettings,
  IconStop,
} from '../components/Icons';
import { EmptyNotice, ErrorNotice } from '../components/StateNotice';
import { StatusBadge } from '../components/StatusBadge';

export interface PendingPrAction {
  runner: 'bot' | 'surf';
  action: ContainerAction;
  accountId?: string;
  accountLabel?: string;
}

interface PrAutomationViewProps {
  data: PrAutomationSummary;
  onRefresh: (force?: boolean) => Promise<void>;
  onRequestConfirm: (pending: PendingPrAction) => void;
  onOpenSettings?: () => void;
}

function logTone(level: string): 'red' | 'yellow' | 'green' | 'blue' | 'neutral' {
  const lv = level.toUpperCase();
  if (lv === 'ERROR' || lv === 'FATAL') return 'red';
  if (lv === 'WARN') return 'yellow';
  if (lv === 'SUCCESS') return 'green';
  if (lv === 'INFO') return 'blue';
  return 'neutral';
}

export function PrAutomationView({
  data,
  onRefresh,
  onRequestConfirm,
  onOpenSettings,
}: PrAutomationViewProps) {
  const [password, setPassword] = useState('');
  const [loggingIn, setLoggingIn] = useState(false);
  const [loginError, setLoginError] = useState<string | null>(null);
  const [quickBusy, setQuickBusy] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  const [levelFilter, setLevelFilter] = useState('ALL');
  const [logQuery, setLogQuery] = useState('');
  const [logs, setLogs] = useState<PrLogEntry[]>(data.recentLogs ?? []);
  const [logsLoading, setLogsLoading] = useState(false);
  const [copiedLogs, setCopiedLogs] = useState(false);

  useEffect(() => {
    if (levelFilter === 'ALL' && !logQuery.trim()) {
      setLogs(data.recentLogs ?? []);
    }
  }, [data.recentLogs, levelFilter, logQuery]);

  const loadFilteredLogs = useCallback(async (level: string, q: string) => {
    setLogsLoading(true);
    try {
      const res = await fetchPrLogs({ level, q, limit: 80 });
      setLogs(Array.isArray(res.entries) ? res.entries : []);
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Unable to fetch PR Bot logs.');
    } finally {
      setLogsLoading(false);
    }
  }, []);

  async function handleLogin(e: FormEvent) {
    e.preventDefault();
    if (!password.trim()) {
      setLoginError('Enter your PR Automation dashboard password.');
      return;
    }
    setLoggingIn(true);
    setLoginError(null);
    try {
      await loginPrAutomation(password);
      setPassword('');
      await onRefresh(true);
    } catch (err) {
      setLoginError(err instanceof Error ? err.message : 'Sign-in failed.');
    } finally {
      setLoggingIn(false);
    }
  }

  async function handleDirectStart(runner: 'bot' | 'surf', accountId?: string) {
    const key = `${runner}:${accountId ?? 'all'}`;
    setQuickBusy(key);
    setActionError(null);
    try {
      const res =
        runner === 'bot'
          ? await controlPrBot('start', accountId)
          : await controlPrSurf('start', accountId);
      if (res.error) {
        setActionError(res.error);
      }
      await onRefresh(true);
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Failed to start runner.');
    } finally {
      setQuickBusy(null);
    }
  }

  async function handleCopyLogs() {
    if (logs.length === 0) return;
    const text = logs
      .map((l) => `${new Date(l.ts).toISOString()} [${l.level}] ${l.account || l.source}: ${l.message}`)
      .join('\n');
    try {
      await navigator.clipboard.writeText(text);
      setCopiedLogs(true);
      setTimeout(() => setCopiedLogs(false), 1600);
    } catch {
      // ignore
    }
  }

  const bot = data.status?.bot;
  const surf = data.status?.surfing;
  const accounts = data.status?.accounts?.items ?? [];
  const analytics = data.status?.analytics;
  const insightAccounts = data.insights?.accounts ?? {};

  const primaryInsight = useMemo(() => {
    const firstAcc = accounts[0]?.id;
    if (firstAcc && insightAccounts[firstAcc]) return insightAccounts[firstAcc];
    const firstKey = Object.keys(insightAccounts)[0];
    return firstKey ? insightAccounts[firstKey] : undefined;
  }, [accounts, insightAccounts]);

  const totalBalance = useMemo(() => {
    const vals = Object.values(insightAccounts)
      .map((a) => a.pr?.balance)
      .filter((v): v is number => typeof v === 'number' && Number.isFinite(v));
    if (vals.length === 0) return null;
    return vals.reduce((acc, v) => acc + v, 0);
  }, [insightAccounts]);

  const activeDays = useMemo(() => {
    const days = primaryInsight?.pr?.days ?? [];
    return days.slice(-7).reverse();
  }, [primaryInsight]);

  const externalHref = data.publicUrl || data.baseUrl;

  if (data.enabled === false) {
    return (
      <div className="space-y-4">
        <header className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">PR Automation</h1>
            <p className="mt-1 text-xs text-[#8a8f98]">Integration is currently disabled.</p>
          </div>
          {onOpenSettings && (
            <button
              type="button"
              onClick={onOpenSettings}
              className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
            >
              <IconSettings className="size-3.5" />
              <span>Configure</span>
            </button>
          )}
        </header>
        <EmptyNotice
          title="PR Bot integration is disabled"
          description="Enable PR Bot and configure its Base URL to monitor accounts, surfing workers, and logs."
          actionLabel={onOpenSettings ? 'Configure PR Bot' : undefined}
          onAction={onOpenSettings}
        />
      </div>
    );
  }

  if (data.sessionExpired) {
    return (
      <div className="space-y-6">
        <header className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">PR Automation</h1>
            <p className="mt-1 font-mono text-xs text-[#8a8f98]">{externalHref}</p>
          </div>
          <div className="flex items-center gap-2">
            {onOpenSettings && (
              <button
                type="button"
                onClick={onOpenSettings}
                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f]"
              >
                <IconSettings className="size-3.5" />
                <span>Configure</span>
              </button>
            )}
            {externalHref && (
              <a
                href={externalHref}
                target="_blank"
                rel="noreferrer"
                aria-label="Open PR Automation in new tab"
                title="Open PR Automation"
                className="tap-target inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#4ea7fc] hover:bg-[#1c1c1f]"
              >
                <IconExternalLink className="size-4" />
              </a>
            )}
          </div>
        </header>

        <section className="surface-card max-w-md p-6 space-y-4">
          <div>
            <StatusBadge label="Session Expired" tone="yellow" />
            <h2 className="mt-2 text-lg font-semibold text-[#f7f8f8]">Reconnect PR Automation</h2>
            <p className="mt-1 text-xs text-[#8a8f98]">
              The saved <code className="font-mono text-[#d0d6e0]">prbot_sid</code> cookie is no longer valid.
              Sign in with your PR Automation password to renew the session on OpsDeck.
            </p>
          </div>

          <form onSubmit={handleLogin} className="space-y-3">
            <div>
              <label htmlFor="pr-bot-password" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Dashboard Password
              </label>
              <input
                id="pr-bot-password"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="PR Automation password"
                className="w-full min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-sm text-[#f7f8f8] placeholder:text-[#8a8f98]"
              />
            </div>

            {loginError && (
              <div role="alert" className="rounded-md border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2 text-xs text-[#f7f8f8]">
                {loginError}
              </div>
            )}

            <button type="submit" disabled={loggingIn} className="btn-primary text-sm">
              {loggingIn ? 'Signing in...' : 'Sign in'}
            </button>
          </form>
        </section>
      </div>
    );
  }

  if (!data.reachable || !data.status) {
    return (
      <div className="space-y-4">
        <div className="flex items-center justify-between gap-3">
          <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">PR Automation</h1>
          <div className="flex items-center gap-2">
            {onOpenSettings && (
              <button
                type="button"
                onClick={onOpenSettings}
                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f]"
              >
                <IconSettings className="size-3.5" />
                <span>Configure</span>
              </button>
            )}
            {externalHref && (
              <a
                href={externalHref}
                target="_blank"
                rel="noreferrer"
                aria-label="Open PR Automation in new tab"
                className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#4ea7fc] hover:bg-[#1c1c1f]"
              >
                <IconExternalLink className="size-4" />
              </a>
            )}
          </div>
        </div>
        <ErrorNotice
          title="PR Automation unreachable"
          message={data.error ?? `Failed to reach ${data.baseUrl || 'configured PR Bot URL'}`}
          onRetry={() => void onRefresh(true)}
        />
      </div>
    );
  }

  const botRunning = Boolean(bot?.running);
  const surfRunning = Boolean(surf?.running);
  const botStartBusy = quickBusy === 'bot:all';
  const surfStartBusy = quickBusy === 'surf:all';

  return (
    <div className="space-y-6">
      {/* Header */}
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">PR Automation</h1>
            {data.version?.currentVersion && (
              <span className="rounded border border-[#23252a] bg-[#141516] px-2 py-0.5 font-mono text-xs text-[#d0d6e0]">
                v{data.version.currentVersion}
              </span>
            )}
            {data.version?.updateAvailable && data.version?.latestVersion && (
              <StatusBadge label={`Update v${data.version.latestVersion}`} tone="blue" />
            )}
          </div>
          <p className="mt-1 font-mono text-xs text-[#8a8f98]">
            {externalHref || data.baseUrl} · {data.status.settingsSummary?.PR_ACCOUNT_MODE || 'active'}
          </p>
        </div>

        <div className="flex items-center gap-2">
          {onOpenSettings && (
            <button
              type="button"
              onClick={onOpenSettings}
              className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              <IconSettings className="size-3.5" />
              <span>Configure</span>
            </button>
          )}
          <button
            type="button"
            onClick={() => void onRefresh(true)}
            aria-label="Refresh PR Automation telemetry"
            title="Refresh"
            className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
          >
            <IconRefresh className="size-4" />
          </button>
          {externalHref && (
            <a
              href={externalHref}
              target="_blank"
              rel="noreferrer"
              aria-label="Open full PR Automation site"
              title="Open PR Automation"
              className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#4ea7fc] hover:bg-[#1c1c1f]"
            >
              <IconExternalLink className="size-4" />
            </a>
          )}
        </div>
      </header>

      {/* Alerts */}
      {(actionError || bot?.lastError || surf?.lastError || (surf?.captchaWaiting ?? 0) > 0) && (
        <section className="space-y-2" aria-label="PR Bot warnings">
          {actionError && (
            <ErrorNotice title="Action failed" message={actionError} />
          )}
          {bot?.lastError && (
            <ErrorNotice title="Bot Runner Error" message={bot.lastError} />
          )}
          {surf?.lastError && (
            <ErrorNotice title="Surfing Runner Error" message={surf.lastError} />
          )}
          {(surf?.captchaWaiting ?? 0) > 0 && (
            <div role="alert" className="rounded-xl border border-[#f0bf00]/45 bg-[#0f1011] px-4 py-3 text-xs">
              <StatusBadge label="Captcha Waiting" tone="yellow" />
              <span className="ml-2.5 text-[#f7f8f8]">
                {surf?.captchaWaiting} surfing worker(s) waiting for captcha resolution on the main site.
              </span>
            </div>
          )}
        </section>
      )}

      {/* Primary Controls: Bot & Surfing Runners */}
      <section className="grid grid-cols-1 lg:grid-cols-2 gap-4" aria-label="Runner controls">
        <article className="surface-card p-5 space-y-4">
          <div className="flex items-start justify-between gap-3">
            <div>
              <p className="font-mono text-xs text-[#8a8f98]">Instagram Runner</p>
              <h2 className="mt-0.5 text-lg font-semibold text-[#f7f8f8]">Main Bot</h2>
              <p className="mt-1 font-mono text-xs text-[#8a8f98] tabular-nums">
                {botRunning
                  ? `PID ${bot?.pid ?? '-'} · up ${formatDurationMs(bot?.uptimeMs)} · restarts ${bot?.restarts ?? 0}`
                  : bot?.manualStop
                    ? 'Stopped manually'
                    : `Stopped · restarts ${bot?.restarts ?? 0}`}
              </p>
            </div>
            <StatusBadge
              label={botRunning ? 'Running' : 'Stopped'}
              tone={botRunning ? 'green' : bot?.manualStop ? 'neutral' : 'red'}
            />
          </div>

          <div className="flex flex-wrap items-center gap-2.5">
            {!botRunning ? (
              <button
                type="button"
                disabled={botStartBusy}
                onClick={() => void handleDirectStart('bot')}
                className="btn-primary inline-flex items-center gap-2 text-xs"
              >
                <IconPlay className="size-3.5" />
                <span>{botStartBusy ? 'Starting...' : 'Start Bot'}</span>
              </button>
            ) : (
              <>
                <button
                  type="button"
                  onClick={() => onRequestConfirm({ runner: 'bot', action: 'restart' })}
                  className="tap-target inline-flex items-center gap-2 rounded-md border border-[#34343a] bg-[#141516] px-3.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  <IconRestart className="size-3.5" />
                  <span>Restart Bot</span>
                </button>
                <button
                  type="button"
                  onClick={() => onRequestConfirm({ runner: 'bot', action: 'stop' })}
                  className="tap-target inline-flex items-center gap-2 rounded-md border border-[#eb5757]/50 bg-[#141516] px-3.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  <IconStop className="size-3.5" />
                  <span>Stop Bot</span>
                </button>
              </>
            )}
          </div>
        </article>

        <article className="surface-card p-5 space-y-4">
          <div className="flex items-start justify-between gap-3">
            <div>
              <p className="font-mono text-xs text-[#8a8f98]">24h Surfing Runner</p>
              <h2 className="mt-0.5 text-lg font-semibold text-[#f7f8f8]">Surfing Mode</h2>
              <p className="mt-1 font-mono text-xs text-[#8a8f98] tabular-nums">
                Visits {surf?.sessionVisits ?? 0} · Earned {formatUsd(surf?.sessionEarned, 4)} · Held {surf?.heldVisits ?? 0}
              </p>
            </div>
            <StatusBadge
              label={
                !surf?.enabled
                  ? 'Disabled'
                  : (surf.captchaWaiting ?? 0) > 0
                    ? 'Captcha'
                    : surfRunning
                      ? 'Running'
                      : 'Stopped'
              }
              tone={
                !surf?.enabled
                  ? 'neutral'
                  : (surf.captchaWaiting ?? 0) > 0
                    ? 'yellow'
                    : surfRunning
                      ? 'green'
                      : 'red'
              }
            />
          </div>

          <div className="flex flex-wrap items-center gap-2.5">
            {!surfRunning ? (
              <button
                type="button"
                disabled={surfStartBusy || !surf?.enabled}
                onClick={() => void handleDirectStart('surf')}
                className="btn-primary inline-flex items-center gap-2 text-xs"
              >
                <IconPlay className="size-3.5" />
                <span>{surfStartBusy ? 'Starting...' : 'Start Surfing'}</span>
              </button>
            ) : (
              <>
                <button
                  type="button"
                  onClick={() => onRequestConfirm({ runner: 'surf', action: 'restart' })}
                  className="tap-target inline-flex items-center gap-2 rounded-md border border-[#34343a] bg-[#141516] px-3.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  <IconRestart className="size-3.5" />
                  <span>Restart Surfing</span>
                </button>
                <button
                  type="button"
                  onClick={() => onRequestConfirm({ runner: 'surf', action: 'stop' })}
                  className="tap-target inline-flex items-center gap-2 rounded-md border border-[#eb5757]/50 bg-[#141516] px-3.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                >
                  <IconStop className="size-3.5" />
                  <span>Stop Surfing</span>
                </button>
              </>
            )}
          </div>
        </article>
      </section>

      {/* KPI Summary */}
      <section className="grid grid-cols-2 lg:grid-cols-4 gap-3 sm:gap-4" aria-label="PR Automation KPIs">
        <article className="surface-card p-4">
          <p className="text-xs text-[#8a8f98]">PR Balance</p>
          <p className="mt-1 font-mono text-xl font-semibold text-[#f7f8f8] tabular-nums">
            {formatUsd(totalBalance, 4)}
          </p>
          <p className="mt-1 text-xs text-[#8a8f98]">{accounts.length} configured account(s)</p>
        </article>

        <article className="surface-card p-4">
          <p className="text-xs text-[#8a8f98]">Follows Today / Hour</p>
          <p className="mt-1 font-mono text-xl font-semibold text-[#f7f8f8] tabular-nums">
            {analytics?.follow.day ?? 0}
            <span className="text-sm font-normal text-[#8a8f98]"> / {analytics?.follow.hour ?? 0}</span>
          </p>
          <p className="mt-1 font-mono text-xs text-[#8a8f98] tabular-nums">
            Total {analytics?.follow.total ?? 0} · Unfollowed {analytics?.unfollowed ?? 0}
          </p>
        </article>

        <article className="surface-card p-4">
          <p className="text-xs text-[#8a8f98]">Likes Today / Hour</p>
          <p className="mt-1 font-mono text-xl font-semibold text-[#f7f8f8] tabular-nums">
            {analytics?.like.day ?? 0}
            <span className="text-sm font-normal text-[#8a8f98]"> / {analytics?.like.hour ?? 0}</span>
          </p>
          <p className="mt-1 font-mono text-xs text-[#8a8f98] tabular-nums">
            Total {analytics?.like.total ?? 0}
          </p>
        </article>

        <article className="surface-card p-4">
          <p className="text-xs text-[#8a8f98]">Weekly Contest</p>
          <p className="mt-1 font-mono text-xl font-semibold text-[#f7f8f8] tabular-nums">
            {primaryInsight?.pr?.board?.me?.place ? `#${primaryInsight.pr.board.me.place}` : '-'}
          </p>
          <p className="mt-1 font-mono text-xs text-[#8a8f98] tabular-nums">
            {primaryInsight?.pr?.board?.me?.tasks ?? 0} weekly tasks
          </p>
        </article>
      </section>

      {/* Account Cards */}
      {accounts.length > 0 && (
        <section className="space-y-3" aria-label="Configured bot accounts">
          <h2 className="text-lg font-semibold text-[#f7f8f8]">Accounts</h2>
          <div className="grid grid-cols-1 gap-4">
            {accounts.map((acc) => {
              const ins = insightAccounts[acc.id];
              const surfAcc = surf?.accounts.find((s) => s.accountId === acc.id);
              const accBusy = quickBusy === `bot:${acc.id}`;
              return (
                <article key={acc.id} className="surface-card p-5 space-y-4">
                  <div className="flex flex-col sm:flex-row sm:items-start justify-between gap-3">
                    <div className="space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <h3 className="text-base font-semibold text-[#f7f8f8]">{acc.name || acc.id}</h3>
                        <StatusBadge
                          label={acc.loggedOut ? 'Logged Out' : acc.running ? 'Running' : 'Stopped'}
                          tone={acc.loggedOut ? 'red' : acc.running ? 'green' : 'neutral'}
                        />
                        {acc.analytics?.blocked && <StatusBadge label="Blocked" tone="red" />}
                        {acc.analytics?.rateLimited && <StatusBadge label="Rate Limited" tone="yellow" />}
                        {acc.watchdog?.kind && <StatusBadge label={`Watchdog: ${acc.watchdog.kind}`} tone="yellow" />}
                      </div>
                      <p className="font-mono text-xs text-[#8a8f98]">
                        {acc.email || acc.id} · {acc.provider || 'local'} ({acc.localProfile || acc.kernelProfile || 'default'})
                        {acc.localProxy ? ` · ${acc.localProxy}` : ''}
                      </p>
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                      {!acc.running ? (
                        <button
                          type="button"
                          disabled={accBusy}
                          onClick={() => void handleDirectStart('bot', acc.id)}
                          className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#27a644]/50 bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                        >
                          <IconPlay className="size-3.5" />
                          <span>{accBusy ? 'Starting...' : 'Start'}</span>
                        </button>
                      ) : (
                        <>
                          <button
                            type="button"
                            onClick={() =>
                              onRequestConfirm({
                                runner: 'bot',
                                action: 'restart',
                                accountId: acc.id,
                                accountLabel: acc.name || acc.id,
                              })
                            }
                            className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#34343a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                          >
                            <IconRestart className="size-3.5" />
                            <span>Restart</span>
                          </button>
                          <button
                            type="button"
                            onClick={() =>
                              onRequestConfirm({
                                runner: 'bot',
                                action: 'stop',
                                accountId: acc.id,
                                accountLabel: acc.name || acc.id,
                              })
                            }
                            className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#eb5757]/50 bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
                          >
                            <IconStop className="size-3.5" />
                            <span>Stop</span>
                          </button>
                        </>
                      )}
                    </div>
                  </div>

                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 border-t border-[#23252a] pt-3 text-xs">
                    <div>
                      <p className="text-[#8a8f98]">Bot Runtime</p>
                      <p className="mt-0.5 font-mono text-[#d0d6e0] tabular-nums">
                        {acc.running ? `PID ${acc.pid ?? '-'} · up ${formatDurationMs(acc.uptimeMs)}` : 'Stopped'}
                      </p>
                    </div>
                    <div>
                      <p className="text-[#8a8f98]">Browser Session</p>
                      <p className="mt-0.5 font-mono text-[#d0d6e0]">
                        {ins?.kernel
                          ? ins.kernel.running
                            ? `Active (${ins.kernel.activeSessions ?? 1} session)`
                            : ins.kernel.error || ins.kernel.status || 'Idle'
                          : 'Unavailable'}
                      </p>
                    </div>
                    <div>
                      <p className="text-[#8a8f98]">Surfing Worker</p>
                      <p className="mt-0.5 font-mono text-[#d0d6e0]">
                        {surfAcc
                          ? `${surfAcc.phase}${surfAcc.currentDomain ? ` · ${surfAcc.currentDomain}` : ''}`
                          : 'Idle'}
                      </p>
                    </div>
                  </div>
                </article>
              );
            })}
          </div>
        </section>
      )}

      {/* 7-Day Earnings Table + Recent Logs */}
      <section className="grid grid-cols-1 lg:grid-cols-12 gap-4">
        <div className="lg:col-span-5 space-y-3">
          <h2 className="text-lg font-semibold text-[#f7f8f8]">Recent 7 Days</h2>
          {activeDays.length === 0 ? (
            <EmptyNotice
              title="No daily stats yet"
              description="Daily task and earnings rows appear once pr.social returns insights."
            />
          ) : (
            <div tabIndex={0} role="region" aria-label="PR Bot 7-day summary" className="ops-table-wrap ops-table-keep surface-card overflow-hidden">
              <table className="ops-table text-sm">
                <thead>
                  <tr className="text-left text-xs font-medium text-[#8a8f98]">
                    <th>Day</th>
                    <th className="text-right">Tasks</th>
                    <th className="text-right">Earned</th>
                  </tr>
                </thead>
                <tbody>
                  {activeDays.map((row) => (
                    <tr key={row.day}>
                      <th scope="row" className="text-left font-mono text-xs font-medium text-[#f7f8f8] whitespace-nowrap">
                        {row.day}
                      </th>
                      <td className="text-right font-mono text-xs text-[#d0d6e0] tabular-nums whitespace-nowrap">
                        {row.tasks}
                      </td>
                      <td className="text-right font-mono text-xs text-[#f7f8f8] tabular-nums whitespace-nowrap">
                        {formatUsd(row.earned, 4)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>

        <div className="lg:col-span-7 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 className="text-lg font-semibold text-[#f7f8f8]">Recent Logs</h2>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => void loadFilteredLogs(levelFilter, logQuery)}
                disabled={logsLoading}
                aria-label="Refresh logs"
                title="Refresh logs"
                className="inline-flex size-9 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f]"
              >
                <IconRefresh className={`size-4 ${logsLoading ? 'animate-spin' : ''}`} />
              </button>
              <button
                type="button"
                onClick={() => void handleCopyLogs()}
                disabled={logs.length === 0}
                aria-label="Copy visible logs"
                title={copiedLogs ? 'Copied' : 'Copy logs'}
                className="inline-flex size-9 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f]"
              >
                {copiedLogs ? <IconCheck className="size-4 text-[#27a644]" /> : <IconCopy className="size-4" />}
              </button>
            </div>
          </div>

          <div className="flex flex-col sm:flex-row gap-2">
            <label htmlFor="pr-log-search" className="sr-only">
              Search PR Bot logs
            </label>
            <input
              id="pr-log-search"
              type="search"
              value={logQuery}
              onChange={(e) => {
                const next = e.target.value;
                setLogQuery(next);
                void loadFilteredLogs(levelFilter, next);
              }}
              placeholder="Search log messages..."
              className="flex-1 min-h-[40px] rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs text-[#f7f8f8] placeholder:text-[#8a8f98]"
            />

            <label htmlFor="pr-log-level" className="sr-only">
              Filter log level
            </label>
            <select
              id="pr-log-level"
              value={levelFilter}
              onChange={(e) => {
                const next = e.target.value;
                setLevelFilter(next);
                void loadFilteredLogs(next, logQuery);
              }}
              className="min-h-[40px] rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-mono text-[#f7f8f8]"
            >
              <option value="ALL">All levels</option>
              <option value="ERROR">ERROR</option>
              <option value="WARN">WARN</option>
              <option value="SUCCESS">SUCCESS</option>
              <option value="INFO">INFO</option>
            </select>
          </div>

          {logs.length === 0 ? (
            <EmptyNotice
              title="No matching log entries"
              description="Adjust the level filter or search text."
              actionLabel="Reset filters"
              onAction={() => {
                setLevelFilter('ALL');
                setLogQuery('');
                setLogs(data.recentLogs ?? []);
              }}
            />
          ) : (
            <div className="surface-card divide-y divide-[#23252a] max-h-[420px] overflow-y-auto">
              {logs.slice(0, 30).map((entry) => (
                <div key={entry.id || entry.n} className="px-4 py-2.5 space-y-1">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <StatusBadge label={entry.level} tone={logTone(entry.level)} />
                      <span className="font-mono text-[11px] text-[#8a8f98]">
                        {entry.account || entry.source}
                      </span>
                    </div>
                    <span className="font-mono text-[11px] text-[#8a8f98] tabular-nums">
                      {new Date(entry.ts).toLocaleTimeString()}
                    </span>
                  </div>
                  <p className="font-mono text-xs text-[#d0d6e0] leading-relaxed">{entry.message}</p>
                </div>
              ))}
            </div>
          )}
        </div>
      </section>
    </div>
  );
}
