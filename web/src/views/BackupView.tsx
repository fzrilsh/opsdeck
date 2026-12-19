import { memo, useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import {
  UnauthorizedError,
  fetchBackupSnapshots,
  fetchBackupStatus,
  initBackupRepo,
  pruneBackupSnapshots,
  testBackupDrive,
  triggerOffsiteBackup,
  updateBackupConfig,
  verifyBackupIntegrity,
} from '../lib/api';
import { formatBytes, formatRelativeTime } from '../lib/format';
import type {
  BackupRunnerId,
  BackupSnapshotInfo,
  BackupStatusView,
  ManagedDevice,
} from '../lib/types';
import {
  IconCheck,
  IconDownload,
  IconPlay,
  IconRefresh,
  IconShield,
  IconTrash,
} from '../components/Icons';
import { RecoveryKitDialog } from '../components/RecoveryKitDialog';
import { EmptyNotice, ErrorNotice, LoadingNotice } from '../components/StateNotice';
import { StatusBadge } from '../components/StatusBadge';

interface BackupViewProps {
  devices?: ManagedDevice[];
  hubDeviceId?: string;
  onBackupChanged?: () => void;
  onSessionExpired?: () => void;
}

const PIPELINE_STEPS: Array<{ key: string; label: string }> = [
  { key: 'idle', label: 'Idle' },
  { key: 'dumping_db', label: 'Dump DB' },
  { key: 'staging', label: 'Stage' },
  { key: 'verifying', label: 'Verify' },
  { key: 'uploading', label: 'Upload' },
  { key: 'pruning', label: 'Prune' },
  { key: 'done', label: 'Done' },
];

const WEEKDAYS = [
  'Sunday',
  'Monday',
  'Tuesday',
  'Wednesday',
  'Thursday',
  'Friday',
  'Saturday',
];

const FORBIDDEN_METACHARS = /[;|&$`"\\\n\r\0\t()<>?*{}[\]!#~]/;

function validateRootPath(raw: string): string | null {
  if (!raw) return 'Backup root path is required (format: remote:path).';
  if (raw.length > 256) return 'Backup root path must not exceed 256 characters.';
  if (raw !== raw.trim()) return 'Backup root path must not have leading or trailing spaces.';
  if (raw.startsWith('-')) return 'Backup root path must not start with "-".';
  if (FORBIDDEN_METACHARS.test(raw)) return 'Backup root path contains disallowed characters.';
  const colonIdx = raw.indexOf(':');
  if (colonIdx <= 0 || colonIdx === raw.length - 1) {
    return 'Use rclone format <remote>:<path>, for example gdrive:opsdeck-backups.';
  }
  const remote = raw.slice(0, colonIdx);
  const relPath = raw.slice(colonIdx + 1);
  if (relPath.includes(':')) {
    return 'Path after remote must not contain ":".';
  }
  if (!/^[a-zA-Z0-9_][a-zA-Z0-9_-]{0,63}$/.test(remote)) {
    return 'Remote name must be 1 to 64 alphanumeric, dash, or underscore characters without a leading "-".';
  }
  if (relPath !== relPath.trim()) {
    return 'Path must not have leading or trailing spaces.';
  }
  if (relPath.startsWith('-') || relPath.startsWith('/')) {
    return 'Path must be relative and must not start with "/" or "-".';
  }
  if (relPath.includes('..')) {
    return 'Path must not contain ".." traversal segments.';
  }
  const segments = relPath.split('/').filter((s) => s.length > 0);
  if (segments.length === 0) {
    return 'Specify a non-empty folder path after the remote name.';
  }
  if (segments.some((seg) => seg === '.')) {
    return 'Path must not contain "." segments.';
  }
  return null;
}

function validateScheduleTime(raw: string): string | null {
  if (!/^([01]\d|2[0-3]):[0-5]\d$/.test(raw.trim())) {
    return 'Schedule time must use 24-hour HH:MM format (00:00 to 23:59).';
  }
  return null;
}

function validateBwLimit(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  if (!/^(off|0|[0-9]+(\.[0-9]+)?(B|K|M|G|T|Ki|Mi|Gi|Ti)?)$/i.test(trimmed)) {
    return 'Bandwidth limit must be off, 0, or a rate such as 2M, 512K, or 1.5Mi.';
  }
  return null;
}

function formatRunnerLabel(runner: string | undefined, hubLabel = 'Hub Server', standbyLabel = 'Standby Node'): string {
  if (!runner) return 'Unknown';
  const lower = runner.toLowerCase();
  if (lower === 'biznet' || lower === 'neolite' || lower === 'hub') return hubLabel;
  if (lower === 'oppo-a58' || lower === 'hp' || lower === 'standby') return standbyLabel;
  return runner;
}

function runnerTone(runner: string | undefined): 'blue' | 'yellow' | 'neutral' {
  if (!runner) return 'neutral';
  const lower = runner.toLowerCase();
  if (lower === 'biznet' || lower === 'neolite' || lower === 'hub') return 'blue';
  if (lower === 'oppo-a58' || lower === 'hp' || lower === 'standby') return 'yellow';
  return 'neutral';
}

function pipelineBadgeTone(state: string): 'green' | 'blue' | 'red' | 'neutral' {
  if (state === 'done') return 'green';
  if (state === 'failed') return 'red';
  if (state === 'idle' || !state) return 'neutral';
  return 'blue';
}

function pipelineStateLabel(state: string): string {
  switch (state) {
    case 'dumping_db':
      return 'Dumping DB';
    case 'staging':
      return 'Staging Files';
    case 'verifying':
      return 'Verifying Dumps';
    case 'uploading':
      return 'Uploading to Drive';
    case 'pruning':
      return 'Pruning Snapshots';
    case 'done':
      return 'Completed';
    case 'failed':
      return 'Failed';
    default:
      return 'Idle';
  }
}

function formatEta(seconds: number | undefined): string | null {
  if (!seconds || !Number.isFinite(seconds) || seconds <= 0) return null;
  const s = Math.round(seconds);
  if (s < 60) return `~${s}s left`;
  const m = Math.floor(s / 60);
  const rem = s % 60;
  return rem > 0 ? `~${m}m ${rem}s left` : `~${m}m left`;
}

export const BackupView = memo(function BackupView({
  devices = [],
  hubDeviceId,
  onBackupChanged,
  onSessionExpired,
}: BackupViewProps) {
  const hubDev = devices.find((d) => d.id === hubDeviceId || d.transport === 'local');
  const standbyDev = devices.find((d) => d.kind === 'standby');
  const hubLabel = hubDev?.name || 'Primary Hub';
  const standbyLabel = standbyDev?.name || 'Standby Node';
  const [status, setStatus] = useState<BackupStatusView | null>(null);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);

  const [snapshots, setSnapshots] = useState<BackupSnapshotInfo[]>([]);
  const [repoInitialized, setRepoInitialized] = useState<boolean>(true);
  const [snapshotsLoading, setSnapshotsLoading] = useState(false);
  const [snapshotsError, setSnapshotsError] = useState<string | null>(null);
  const [runnerFilter, setRunnerFilter] = useState<'all' | 'biznet' | 'oppo-a58'>('all');

  const [selectedRunner, setSelectedRunner] = useState<BackupRunnerId>('auto');
  const [busyAction, setBusyAction] = useState<null | 'run' | 'verify' | 'prune' | 'save' | 'test' | 'init'>(null);
  const [actionMessage, setActionMessage] = useState<{ tone: 'ok' | 'err'; title: string; detail?: string } | null>(
    null,
  );

  const [recoveryOpen, setRecoveryOpen] = useState(false);

  // Configuration form state
  const [enabled, setEnabled] = useState(true);
  const [rootPath, setRootPath] = useState('gdrive:opsdeck-backups');
  const [scheduleTime, setScheduleTime] = useState('03:00');
  const [timezone, setTimezone] = useState('Asia/Jakarta');
  const [keepDaily, setKeepDaily] = useState('7');
  const [keepWeekly, setKeepWeekly] = useState('4');
  const [keepMonthly, setKeepMonthly] = useState('3');
  const [hpBwLimit, setHpBwLimit] = useState('2M');
  const [weeklyVerifyDay, setWeeklyVerifyDay] = useState('Sunday');
  const [excludesText, setExcludesText] = useState('');
  const [rcloneConf, setRcloneConf] = useState('');
  const [configError, setConfigError] = useState<string | null>(null);
  const [configNotice, setConfigNotice] = useState<string | null>(null);

  const formInitializedRef = useRef(false);
  const wasRunningRef = useRef(false);
  const runnerFilterRef = useRef(runnerFilter);
  runnerFilterRef.current = runnerFilter;
  const onBackupChangedRef = useRef(onBackupChanged);
  onBackupChangedRef.current = onBackupChanged;
  const onSessionExpiredRef = useRef(onSessionExpired);
  onSessionExpiredRef.current = onSessionExpired;

  const applyConfigToForm = useCallback((st: BackupStatusView) => {
    setEnabled(st.config.enabled);
    setRootPath(st.config.rootPath || 'gdrive:opsdeck-backups');
    setScheduleTime(st.config.scheduleTime || '03:00');
    setTimezone(st.config.timezone || 'Asia/Jakarta');
    setKeepDaily(String(st.config.retention?.keepDaily ?? 7));
    setKeepWeekly(String(st.config.retention?.keepWeekly ?? 4));
    setKeepMonthly(String(st.config.retention?.keepMonthly ?? 3));
    setHpBwLimit(st.config.hpBwLimit || '2M');
    setWeeklyVerifyDay(st.config.weeklyVerifyDay || 'Sunday');
    setExcludesText((st.config.excludes ?? []).join('\n'));
  }, []);

  const loadSnapshots = useCallback(async (filter: 'all' | 'biznet' | 'oppo-a58') => {
    setSnapshotsLoading(true);
    setSnapshotsError(null);
    try {
      const res = await fetchBackupSnapshots({
        limit: 20,
        runner: filter === 'all' ? undefined : filter,
      });
      setSnapshots(Array.isArray(res.snapshots) ? res.snapshots : []);
      setRepoInitialized(res.repoInitialized !== false);
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onSessionExpiredRef.current?.();
        return;
      }
      setSnapshotsError(err instanceof Error ? err.message : 'Failed to load snapshots.');
    } finally {
      setSnapshotsLoading(false);
    }
  }, []);

  const loadStatus = useCallback(
    async (opts?: { silent?: boolean; syncForm?: boolean }) => {
      if (!opts?.silent) {
        setRefreshing(true);
      }
      setLoadError(null);
      try {
        const data = await fetchBackupStatus();
        setStatus(data);
        if (opts?.syncForm || !formInitializedRef.current) {
          applyConfigToForm(data);
          formInitializedRef.current = true;
        }
        if (wasRunningRef.current && !data.pipeline.running) {
          void loadSnapshots(runnerFilterRef.current);
          onBackupChangedRef.current?.();
        }
        wasRunningRef.current = Boolean(data.pipeline.running);
      } catch (err) {
        if (err instanceof UnauthorizedError) {
          onSessionExpiredRef.current?.();
          return;
        }
        setLoadError(err instanceof Error ? err.message : 'Failed to load offsite backup status.');
      } finally {
        setLoading(false);
        setRefreshing(false);
      }
    },
    [applyConfigToForm, loadSnapshots],
  );

  useEffect(() => {
    void loadStatus({ syncForm: true });
  }, [loadStatus]);

  useEffect(() => {
    void loadSnapshots(runnerFilter);
  }, [runnerFilter, loadSnapshots]);

  // Auto-poll every 1.5s while pipeline.running === true
  useEffect(() => {
    if (!status?.pipeline.running) return;
    const timer = window.setInterval(() => {
      void loadStatus({ silent: true });
    }, 1500);
    return () => window.clearInterval(timer);
  }, [status?.pipeline.running, loadStatus]);

  const handleCloseRecovery = useCallback(() => setRecoveryOpen(false), []);
  const handleRecoveryDownloaded = useCallback(() => {
    void loadStatus({ silent: true });
    onBackupChangedRef.current?.();
  }, [loadStatus]);

  async function handleRunBackup() {
    setBusyAction('run');
    setActionMessage(null);
    try {
      const res = await triggerOffsiteBackup(selectedRunner);
      setActionMessage({
        tone: 'ok',
        title: `Backup triggered on ${formatRunnerLabel(res.runner || selectedRunner, hubLabel, standbyLabel)}`,
        detail: res.message || 'Pipeline status will update automatically every 3 seconds.',
      });
      await loadStatus({ silent: true });
      onBackupChanged?.();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onSessionExpired?.();
        return;
      }
      setActionMessage({
        tone: 'err',
        title: 'Backup trigger failed',
        detail: err instanceof Error ? err.message : 'Unable to start offsite backup.',
      });
    } finally {
      setBusyAction(null);
    }
  }

  async function handleVerifyIntegrity() {
    setBusyAction('verify');
    setActionMessage(null);
    try {
      const res = await verifyBackupIntegrity();
      setActionMessage({
        tone: res.ok ? 'ok' : 'err',
        title: res.ok ? 'Repository integrity verified' : 'Integrity verification failed',
        detail: res.output || (res.verifiedAt ? `Verified at ${new Date(res.verifiedAt).toLocaleString()}` : undefined),
      });
      await loadStatus({ silent: true });
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onSessionExpired?.();
        return;
      }
      setActionMessage({
        tone: 'err',
        title: 'Integrity verification error',
        detail: err instanceof Error ? err.message : 'Verification request failed.',
      });
    } finally {
      setBusyAction(null);
    }
  }

  async function handlePruneNow() {
    setBusyAction('prune');
    setActionMessage(null);
    try {
      const res = await pruneBackupSnapshots();
      setActionMessage({
        tone: res.ok ? 'ok' : 'err',
        title: res.ok ? 'Retention prune completed' : 'Prune finished with errors',
        detail: res.output || 'Expired snapshots were cleaned according to your retention policy.',
      });
      await loadStatus({ silent: true });
      await loadSnapshots(runnerFilter);
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onSessionExpired?.();
        return;
      }
      setActionMessage({
        tone: 'err',
        title: 'Prune failed',
        detail: err instanceof Error ? err.message : 'Prune request failed.',
      });
    } finally {
      setBusyAction(null);
    }
  }

  async function handleSaveConfig(e: FormEvent) {
    e.preventDefault();
    setConfigError(null);
    setConfigNotice(null);

    const pathErr = validateRootPath(rootPath);
    if (pathErr) {
      setConfigError(pathErr);
      return;
    }
    const timeErr = validateScheduleTime(scheduleTime);
    if (timeErr) {
      setConfigError(timeErr);
      return;
    }
    const bwErr = validateBwLimit(hpBwLimit);
    if (bwErr) {
      setConfigError(bwErr);
      return;
    }

    const daily = Number.parseInt(keepDaily, 10);
    const weekly = Number.parseInt(keepWeekly, 10);
    const monthly = Number.parseInt(keepMonthly, 10);
    if (
      !Number.isFinite(daily) ||
      !Number.isFinite(weekly) ||
      !Number.isFinite(monthly) ||
      daily < 0 ||
      weekly < 0 ||
      monthly < 0
    ) {
      setConfigError('Retention counts must be non-negative whole numbers.');
      return;
    }
    if (daily === 0 && weekly === 0 && monthly === 0) {
      setConfigError('At least one retention count (daily, weekly, or monthly) must be greater than 0.');
      return;
    }

    const excludes = excludesText
      .split('\n')
      .map((line) => line.trim())
      .filter((line) => line.length > 0);

    setBusyAction('save');
    try {
      const updated = await updateBackupConfig({
        enabled,
        rootPath: rootPath.trim(),
        scheduleTime: scheduleTime.trim(),
        timezone: timezone.trim() || 'Asia/Jakarta',
        retention: {
          keepDaily: daily,
          keepWeekly: weekly,
          keepMonthly: monthly,
        },
        excludes,
        hpBwLimit: hpBwLimit.trim(),
        weeklyVerifyDay,
        ...(rcloneConf.trim() ? { rcloneConf } : {}),
      });
      setStatus(updated);
      applyConfigToForm(updated);
      setRcloneConf('');
      setConfigNotice(`Configuration saved and synced to ${standbyLabel} if connected.`);
      void loadSnapshots(runnerFilter);
      onBackupChanged?.();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onSessionExpired?.();
        return;
      }
      setConfigError(err instanceof Error ? err.message : 'Failed to save configuration.');
    } finally {
      setBusyAction(null);
    }
  }

  async function handleTestDrive() {
    setBusyAction('test');
    setConfigError(null);
    setConfigNotice(null);
    try {
      const res = await testBackupDrive();
      if (res.ok) {
        setConfigNotice(res.message || 'Google Drive remote is reachable.');
      } else {
        setConfigError(res.message || 'Google Drive connection check failed.');
      }
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onSessionExpired?.();
        return;
      }
      setConfigError(err instanceof Error ? err.message : 'Connection test failed.');
    } finally {
      setBusyAction(null);
    }
  }

  async function handleInitRepo() {
    setBusyAction('init');
    setConfigError(null);
    setConfigNotice(null);
    try {
      const res = await initBackupRepo();
      if (res.ok) {
        const msg = res.alreadyInitialized
          ? res.message || 'Restic repository is already initialized at this path.'
          : res.message || 'Restic repository initialized successfully.';
        setConfigNotice(msg);
        setActionMessage({
          tone: 'ok',
          title: res.alreadyInitialized ? 'Repository already initialized' : 'Repository initialized',
          detail: msg,
        });
        await loadStatus({ silent: true });
        await loadSnapshots(runnerFilter);
      } else {
        const errMsg = res.message || 'Repository initialization failed.';
        setConfigError(errMsg);
        setActionMessage({
          tone: 'err',
          title: 'Repository initialization failed',
          detail: errMsg,
        });
      }
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onSessionExpired?.();
        return;
      }
      setConfigError(err instanceof Error ? err.message : 'Failed to initialize repository.');
    } finally {
      setBusyAction(null);
    }
  }

  if (loading && !status) {
    return <LoadingNotice label="Loading offsite backup status..." />;
  }

  if (loadError && !status) {
    return (
      <ErrorNotice
        title="Unable to load offsite backup status"
        message={loadError}
        onRetry={() => void loadStatus({ syncForm: true })}
      />
    );
  }

  if (!status) {
    return (
      <EmptyNotice
        title="Offsite backup service unavailable"
        description="The backup manager did not return status data from the hub."
        actionLabel="Retry"
        onAction={() => void loadStatus({ syncForm: true })}
      />
    );
  }

  const pipeline = status.pipeline;
  const cluster = status.clusterState ?? null;
  const tools = status.toolsAvailable;
  const missingTools = [
    !tools.restic ? 'restic' : null,
    !tools.rclone ? 'rclone' : null,
    !tools.pgRestore ? 'pg_restore' : null,
  ].filter(Boolean) as string[];

  const currentStepIdx = PIPELINE_STEPS.findIndex((s) => s.key === pipeline.state);
  const pipelineFailed = pipeline.state === 'failed';
  const rootPathValidationError = validateRootPath(rootPath);

  const slaTone = !status.config.enabled
    ? 'neutral'
    : status.slaOverdue
      ? 'red'
      : cluster?.lastSuccessAt
        ? 'green'
        : 'yellow';
  const slaLabel = !status.config.enabled
    ? 'Schedule Disabled'
    : status.slaOverdue
      ? 'SLA Overdue (>36h)'
      : cluster?.lastSuccessAt
        ? 'SLA Healthy'
        : 'Awaiting First Snapshot';

  return (
    <div className="space-y-6">
      {/* Page Header */}
      <header className="flex flex-wrap items-end justify-between gap-3">
        <div className="min-w-0">
          <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">Offsite Backup</h1>
          <p className="mt-1 font-mono text-xs text-[#8a8f98] break-all">
            {status.config.rootPath} · Daily {status.config.scheduleTime} ({status.config.timezone})
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <StatusBadge label={slaLabel} tone={slaTone} />
          <button
            type="button"
            disabled={refreshing}
            onClick={() => {
              void loadStatus();
              void loadSnapshots(runnerFilter);
            }}
            className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8] disabled:opacity-50"
          >
            <IconRefresh className={`size-3.5 ${refreshing ? 'animate-spin' : ''}`} />
            <span>Refresh</span>
          </button>
        </div>
      </header>

      {loadError && (
        <ErrorNotice
          title="Background status refresh failed"
          message={loadError}
          onRetry={() => void loadStatus()}
        />
      )}

      {/* Missing tools warning */}
      {missingTools.length > 0 && (
        <div
          role="alert"
          className="rounded-xl border border-[#eb5757]/40 bg-[#0f1011] px-4 py-3 text-xs text-[#d0d6e0]"
        >
          <span className="font-medium text-[#f7f8f8]">Missing server binaries: </span>
          <span className="font-mono text-[#eb5757]">{missingTools.join(', ')}</span>. Install them in the hub
          container image before running backups or repository checks.
        </div>
      )}

      {/* 1. Recovery Kit Warning Banner */}
      {!status.recoveryKeyDownloaded && (
        <section
          role="alert"
          aria-label="Recovery kit warning"
          className="rounded-xl border border-[#f0bf00]/45 bg-[#f0bf00]/10 p-4 flex flex-col sm:flex-row sm:items-center justify-between gap-3"
        >
          <div className="space-y-1 min-w-0">
            <div className="flex items-center gap-2">
              <StatusBadge label="Action Required" tone="yellow" />
              <h2 className="text-sm font-semibold text-[#f7f8f8]">Download your Recovery Kit</h2>
            </div>
            <p className="text-xs text-[#d0d6e0]">
              Your encrypted Restic password has not been downloaded yet. If both {hubLabel} and {standbyLabel} fail, you need
              this file to restore data from Google Drive.
            </p>
          </div>
          <button
            type="button"
            onClick={() => setRecoveryOpen(true)}
            className="btn-primary shrink-0 inline-flex items-center justify-center gap-1.5 text-xs"
          >
            <IconDownload className="size-3.5" />
            <span>Download Recovery Kit</span>
          </button>
        </section>
      )}

      {/* 2. Live Pipeline State Machine Stepper */}
      <section className="surface-card p-5 space-y-4" aria-label="Backup pipeline state">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-sm font-semibold text-[#f7f8f8]">Pipeline Status</h2>
            <StatusBadge
              label={pipelineStateLabel(pipeline.state)}
              tone={pipelineBadgeTone(pipeline.state)}
            />
            {pipeline.runner && (
              <StatusBadge
                label={formatRunnerLabel(pipeline.runner, hubLabel, standbyLabel)}
                tone={runnerTone(pipeline.runner)}
              />
            )}
          </div>
          <div className="font-mono text-xs text-[#8a8f98] tabular-nums">
            {pipeline.running
              ? `${Math.round(pipeline.progressPercent ?? 0)}% · Live`
              : pipeline.finishedAt
                ? `Last run finished ${formatRelativeTime(pipeline.finishedAt)}`
                : pipeline.startedAt
                  ? `Started ${formatRelativeTime(pipeline.startedAt)}`
                  : 'No active job'}
          </div>
        </div>

        <ol className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-2" aria-label="Pipeline stages">
          {PIPELINE_STEPS.map((step, idx) => {
            const isActive = !pipelineFailed && currentStepIdx === idx && pipeline.state !== 'idle';
            const isCompleted =
              (!pipelineFailed && currentStepIdx > idx) ||
              (pipeline.state === 'done' && idx === PIPELINE_STEPS.length - 1);
            const isFailedStep = pipelineFailed && idx === PIPELINE_STEPS.length - 1;

            let boxClass = 'border-[#23252a] bg-[#141516] text-[#8a8f98]';
            let numClass = 'border-[#34343a] text-[#8a8f98]';
            if (isFailedStep) {
              boxClass = 'border-[#eb5757]/55 bg-[#eb5757]/10 text-[#f7f8f8]';
              numClass = 'border-[#eb5757] text-[#eb5757]';
            } else if (isActive) {
              boxClass = 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]';
              numClass = 'border-[#5e6ad2] bg-[#5e6ad2]/20 text-[#f7f8f8]';
            } else if (isCompleted) {
              boxClass = 'border-[#27a644]/40 bg-[#141516] text-[#d0d6e0]';
              numClass = 'border-[#27a644]/60 text-[#27a644]';
            }

            return (
              <li
                key={step.key}
                aria-current={isActive ? 'step' : undefined}
                className={`rounded-lg border px-2.5 py-2 flex items-center gap-2 text-xs transition-colors ${boxClass}`}
              >
                <span
                  className={`inline-flex size-5 shrink-0 items-center justify-center rounded-full border font-mono text-[10px] tabular-nums ${numClass}`}
                >
                  {isCompleted ? <IconCheck className="size-3" /> : idx + 1}
                </span>
                <span className="truncate font-medium">
                  {isFailedStep ? 'Failed' : step.label}
                </span>
              </li>
            );
          })}
        </ol>

        {pipeline.running && (
          <div className="space-y-2 rounded-lg border border-[#23252a] bg-[#141516] px-3.5 py-3">
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span className="font-medium text-[#f7f8f8]">
                {pipelineStateLabel(pipeline.state)}
              </span>
              <div className="flex items-center gap-2 font-mono text-[#d0d6e0] tabular-nums">
                {formatEta(pipeline.secondsRemaining) && (
                  <span className="text-[11px] text-[#8a8f98]">
                    {formatEta(pipeline.secondsRemaining)}
                  </span>
                )}
                <span className="font-semibold text-[#f7f8f8]">
                  {Math.min(100, Math.max(0, Math.round(pipeline.progressPercent ?? 0)))}%
                </span>
              </div>
            </div>

            <div
              role="progressbar"
              aria-label="Backup progress"
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={Math.min(100, Math.max(0, Math.round(pipeline.progressPercent ?? 0)))}
              className="h-2 w-full overflow-hidden rounded-full bg-[#23252a]"
            >
              <div
                className="h-full rounded-full bg-[#5e6ad2] transition-all duration-300"
                style={{
                  width: `${Math.min(100, Math.max(2, pipeline.progressPercent ?? 0))}%`,
                }}
              />
            </div>

            {(pipeline.bytesTotal || pipeline.filesTotal) ? (
              <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-[11px] text-[#8a8f98] tabular-nums">
                <span>
                  {pipeline.bytesTotal
                    ? `${formatBytes(pipeline.bytesDone ?? 0)} / ${formatBytes(pipeline.bytesTotal)}`
                    : ''}
                </span>
                <span>
                  {pipeline.filesTotal
                    ? `${pipeline.filesDone ?? 0} / ${pipeline.filesTotal} files`
                    : ''}
                </span>
              </div>
            ) : null}
          </div>
        )}

        {(pipeline.message || pipeline.error) && (
          <div
            className={`rounded-lg border px-3.5 py-2.5 text-xs ${
              pipeline.error
                ? 'border-[#eb5757]/40 bg-[#eb5757]/10 text-[#f7f8f8]'
                : 'border-[#23252a] bg-[#141516] text-[#d0d6e0]'
            }`}
          >
            {pipeline.message && <p>{pipeline.message}</p>}
            {pipeline.error && <p className="mt-1 font-mono text-[#eb5757] break-all">{pipeline.error}</p>}
          </div>
        )}
      </section>

      {/* 3. Cluster Status + Operational Controls & Audit Log */}
      <div className="grid grid-cols-1 lg:grid-cols-3 gap-4">
        <article className="surface-card p-5 space-y-5 lg:col-span-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-sm font-semibold text-[#f7f8f8]">Cluster Backup State</h2>
              <p className="text-xs text-[#8a8f98]">
                Shared Google Drive cluster metadata across {hubLabel} leader and {standbyLabel} follower.
              </p>
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              {cluster?.lastRunner && (
                <StatusBadge
                  label={`Last: ${formatRunnerLabel(cluster.lastRunner, hubLabel, standbyLabel)}`}
                  tone={runnerTone(cluster.lastRunner)}
                />
              )}
              {cluster?.failoverTag && <StatusBadge label="Failover Snapshot" tone="yellow" />}
            </div>
          </div>

          <dl className="grid grid-cols-2 sm:grid-cols-3 gap-4 text-xs">
            <div>
              <dt className="text-[#8a8f98]">Last Success</dt>
              <dd className="mt-1 font-mono text-[#f7f8f8] tabular-nums">
                {cluster?.lastSuccessAt ? formatRelativeTime(cluster.lastSuccessAt) : 'Never'}
              </dd>
              {cluster?.lastSuccessAt && (
                <dd className="mt-0.5 font-mono text-[11px] text-[#8a8f98] tabular-nums">
                  {new Date(cluster.lastSuccessAt).toLocaleString()}
                </dd>
              )}
            </div>

            <div>
              <dt className="text-[#8a8f98]">Latest Snapshot ID</dt>
              <dd className="mt-1 font-mono text-[#d0d6e0] tabular-nums break-all">
                {cluster?.snapshotId ? cluster.snapshotId.slice(0, 12) : '-'}
              </dd>
            </div>

            <div>
              <dt className="text-[#8a8f98]">Snapshot Size</dt>
              <dd className="mt-1 font-mono text-[#d0d6e0] tabular-nums">
                {cluster?.sizeBytes ? formatBytes(cluster.sizeBytes) : '-'}
              </dd>
            </div>

            <div>
              <dt className="text-[#8a8f98]">Weekly Integrity Check</dt>
              <dd className="mt-1 flex flex-wrap items-center gap-1.5">
                {cluster?.lastVerifyAt ? (
                  <>
                    <StatusBadge
                      label={cluster.lastVerifyOk ? 'Passed' : 'Failed'}
                      tone={cluster.lastVerifyOk ? 'green' : 'red'}
                    />
                    <span className="font-mono text-[11px] text-[#8a8f98] tabular-nums">
                      {formatRelativeTime(cluster.lastVerifyAt)}
                    </span>
                  </>
                ) : (
                  <span className="font-mono text-[#8a8f98]">Not run yet</span>
                )}
              </dd>
              {cluster?.lastVerifyError && (
                <dd className="mt-1 font-mono text-[11px] text-[#eb5757] break-all">
                  {cluster.lastVerifyError}
                </dd>
              )}
            </div>

            <div>
              <dt className="text-[#8a8f98]">36h SLA Window</dt>
              <dd className="mt-1 font-mono text-[#d0d6e0] tabular-nums">
                {status.hoursSinceLastSuccess !== null && status.hoursSinceLastSuccess !== undefined
                  ? `${status.hoursSinceLastSuccess.toFixed(1)}h since last snapshot`
                  : 'No completed runs'}
              </dd>
            </div>

            <div>
              <dt className="text-[#8a8f98]">Key Fingerprint</dt>
              <dd className="mt-1 font-mono text-[#d0d6e0] break-all">
                {status.keyFingerprint || cluster?.keyFingerprint || '-'}
              </dd>
            </div>
          </dl>

          {/* Actions Bar */}
          <div className="border-t border-[#23252a] pt-4 space-y-3">
            <div className="flex flex-wrap items-center gap-2">
              <div className="flex items-center gap-2">
                <label htmlFor="backup-runner-select" className="text-xs text-[#8a8f98]">
                  Runner
                </label>
                <select
                  id="backup-runner-select"
                  value={selectedRunner}
                  onChange={(e) => setSelectedRunner(e.target.value as BackupRunnerId)}
                  disabled={busyAction !== null || pipeline.running}
                  className="min-h-[44px] rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#f7f8f8] disabled:opacity-50"
                >
                  <option value="auto">Auto</option>
                  <option value="biznet">{hubLabel}</option>
                  <option value="oppo-a58">{standbyLabel}</option>
                </select>
              </div>

              <button
                type="button"
                disabled={busyAction !== null || pipeline.running}
                onClick={() => void handleRunBackup()}
                className="btn-primary inline-flex items-center justify-center gap-1.5 text-xs"
              >
                <IconPlay className="size-3.5" />
                <span>{busyAction === 'run' ? 'Starting...' : pipeline.running ? 'Running...' : 'Backup Now'}</span>
              </button>

              <button
                type="button"
                disabled={busyAction !== null || pipeline.running}
                onClick={() => void handleVerifyIntegrity()}
                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8] disabled:opacity-45"
              >
                <IconShield className="size-3.5" />
                <span>{busyAction === 'verify' ? 'Verifying...' : 'Verify Integrity'}</span>
              </button>

              <button
                type="button"
                disabled={busyAction !== null || pipeline.running}
                onClick={() => void handlePruneNow()}
                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3.5 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8] disabled:opacity-45"
              >
                <IconTrash className="size-3.5" />
                <span>{busyAction === 'prune' ? 'Pruning...' : 'Prune Now'}</span>
              </button>

              <button
                type="button"
                onClick={() => setRecoveryOpen(true)}
                className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#5e6ad2]/60 bg-[#1c1c1f] px-3.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#23252a]"
              >
                <IconDownload className="size-3.5" />
                <span>Download Recovery Kit</span>
              </button>
            </div>

            {actionMessage && (
              <div
                role={actionMessage.tone === 'err' ? 'alert' : 'status'}
                className={`rounded-lg border px-3.5 py-2.5 text-xs flex items-start justify-between gap-3 ${
                  actionMessage.tone === 'err'
                    ? 'border-[#eb5757]/40 bg-[#eb5757]/10 text-[#f7f8f8]'
                    : 'border-[#27a644]/40 bg-[#27a644]/10 text-[#d0d6e0]'
                }`}
              >
                <div className="min-w-0 space-y-1">
                  <p className="font-medium text-[#f7f8f8]">{actionMessage.title}</p>
                  {actionMessage.detail && (
                    <pre className="whitespace-pre-wrap break-all font-mono text-[11px] text-[#d0d6e0] max-h-40 overflow-y-auto">
                      {actionMessage.detail}
                    </pre>
                  )}
                </div>
                <button
                  type="button"
                  onClick={() => setActionMessage(null)}
                  className="shrink-0 text-[11px] font-mono text-[#8a8f98] hover:text-[#f7f8f8] px-1.5 py-0.5"
                >
                  Dismiss
                </button>
              </div>
            )}
          </div>
        </article>

        {/* Recovery Audit Card */}
        <aside className="surface-card p-5 space-y-4">
          <div className="flex items-center justify-between gap-2">
            <h2 className="text-sm font-semibold text-[#f7f8f8]">Recovery Key Audit</h2>
            <StatusBadge
              label={status.recoveryKeyDownloaded ? 'Backed Up' : 'Not Saved'}
              tone={status.recoveryKeyDownloaded ? 'green' : 'yellow'}
            />
          </div>

          <p className="text-xs text-[#8a8f98]">
            Encryption keys never leave the hub except via PIN-verified Recovery Kit downloads.
          </p>

          {status.recoveryAudit && status.recoveryAudit.length > 0 ? (
            <ul className="divide-y divide-[#23252a] border-t border-[#23252a] text-xs">
              {status.recoveryAudit
                .slice(-6)
                .reverse()
                .map((entry, idx) => (
                  <li key={`${entry.downloadedAt}-${entry.ip}-${idx}`} className="py-2.5 flex items-center justify-between gap-2">
                    <span className="font-mono text-[#d0d6e0] tabular-nums">
                      {formatRelativeTime(entry.downloadedAt)}
                    </span>
                    <span className="font-mono text-[11px] text-[#8a8f98] truncate">{entry.ip}</span>
                  </li>
                ))}
            </ul>
          ) : (
            <div className="rounded-lg border border-[#23252a] bg-[#141516] p-3 text-xs text-[#8a8f98]">
              No Recovery Kit downloads recorded yet.
            </div>
          )}

          <div className="border-t border-[#23252a] pt-3 flex flex-wrap gap-1.5 text-[11px] font-mono">
            <span
              className={`rounded border px-2 py-0.5 ${
                tools.restic
                  ? 'border-[#27a644]/35 bg-[#141516] text-[#d0d6e0]'
                  : 'border-[#eb5757]/40 bg-[#141516] text-[#eb5757]'
              }`}
            >
              restic {tools.restic ? 'ok' : 'missing'}
            </span>
            <span
              className={`rounded border px-2 py-0.5 ${
                tools.rclone
                  ? 'border-[#27a644]/35 bg-[#141516] text-[#d0d6e0]'
                  : 'border-[#eb5757]/40 bg-[#141516] text-[#eb5757]'
              }`}
            >
              rclone {tools.rclone ? 'ok' : 'missing'}
            </span>
            <span
              className={`rounded border px-2 py-0.5 ${
                tools.pgRestore
                  ? 'border-[#27a644]/35 bg-[#141516] text-[#d0d6e0]'
                  : 'border-[#eb5757]/40 bg-[#141516] text-[#eb5757]'
              }`}
            >
              pg_restore {tools.pgRestore ? 'ok' : 'missing'}
            </span>
          </div>
        </aside>
      </div>

      {/* 4. Snapshots Table */}
      <section className="space-y-3" aria-label="Offsite backup snapshots">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-sm font-semibold text-[#f7f8f8]">Snapshots</h2>
            <p className="text-xs text-[#8a8f98]">Encrypted Restic snapshots stored in Google Drive.</p>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <div
              role="group"
              aria-label="Filter snapshots by runner"
              className="inline-flex rounded-md border border-[#23252a] bg-[#0f1011] p-0.5"
            >
              {(
                [
                  { id: 'all', label: 'All' },
                  { id: 'biznet', label: hubLabel },
                  { id: 'oppo-a58', label: standbyLabel },
                ] as const
              ).map((opt) => {
                const active = runnerFilter === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    aria-pressed={active}
                    onClick={() => setRunnerFilter(opt.id)}
                    className={`min-h-[36px] rounded px-3 text-xs font-medium transition-colors ${
                      active
                        ? 'bg-[#1c1c1f] text-[#f7f8f8]'
                        : 'text-[#8a8f98] hover:text-[#d0d6e0]'
                    }`}
                  >
                    {opt.label}
                  </button>
                );
              })}
            </div>

            <button
              type="button"
              disabled={snapshotsLoading}
              onClick={() => void loadSnapshots(runnerFilter)}
              className="tap-target inline-flex items-center gap-1.5 rounded-md border border-[#23252a] bg-[#141516] px-3 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] disabled:opacity-50"
            >
              <IconRefresh className={`size-3.5 ${snapshotsLoading ? 'animate-spin' : ''}`} />
              <span>Reload</span>
            </button>
          </div>
        </div>

        {snapshotsLoading && snapshots.length === 0 ? (
          <LoadingNotice label="Fetching repository snapshots from Google Drive..." />
        ) : snapshotsError ? (
          <ErrorNotice
            title="Unable to load snapshots"
            message={snapshotsError}
            onRetry={() => void loadSnapshots(runnerFilter)}
          />
        ) : !repoInitialized && status.config.hasRcloneConfig ? (
          <EmptyNotice
            title="Repository not initialized yet"
            description={`No Restic repository exists yet at ${status.config.rootPath}/repo. Initialize the repository first, then run Backup Now.`}
            actionLabel={busyAction === 'init' ? 'Initializing...' : 'Init Repo'}
            onAction={() => {
              if (busyAction === null) {
                void handleInitRepo();
              }
            }}
          />
        ) : snapshots.length === 0 ? (
          <EmptyNotice
            title={
              runnerFilter === 'all'
                ? 'No snapshots found in repository'
                : `No snapshots recorded for ${formatRunnerLabel(runnerFilter, hubLabel, standbyLabel)}`
            }
            description={
              runnerFilter === 'all'
                ? 'Configure rclone.conf, initialize the repository, and trigger your first backup above.'
                : 'Switch the filter back to All or trigger a manual backup on this runner.'
            }
            actionLabel={runnerFilter === 'all' ? 'Reload Snapshots' : 'Show All Runners'}
            onAction={() => {
              if (runnerFilter === 'all') {
                void loadSnapshots('all');
              } else {
                setRunnerFilter('all');
              }
            }}
          />
        ) : (
          <div className="ops-table-wrap surface-card overflow-hidden">
            <table className="ops-table text-left text-xs">
              <thead>
                <tr>
                  <th scope="col">Snapshot</th>
                  <th scope="col">Timestamp</th>
                  <th scope="col">Runner</th>
                  <th scope="col">Tags</th>
                  <th scope="col">Paths</th>
                </tr>
              </thead>
              <tbody>
                {snapshots.map((snap) => (
                  <tr key={snap.id}>
                    <th scope="row" className="font-mono font-medium text-[#f7f8f8] tabular-nums">
                      {snap.shortId || snap.id.slice(0, 8)}
                    </th>
                    <td data-label="Timestamp" className="font-mono text-[#d0d6e0] tabular-nums">
                      <div>{formatRelativeTime(snap.time)}</div>
                      <div className="text-[11px] text-[#8a8f98]">{new Date(snap.time).toLocaleString()}</div>
                    </td>
                    <td data-label="Runner">
                      <StatusBadge
                        label={formatRunnerLabel(snap.runner, hubLabel, standbyLabel)}
                        tone={runnerTone(snap.runner)}
                      />
                    </td>
                    <td data-label="Tags">
                      <div className="flex flex-wrap items-center gap-1">
                        {snap.failover && <StatusBadge label="failover" tone="yellow" />}
                        {(snap.tags ?? [])
                          .filter((t) => t !== 'failover')
                          .map((tag) => (
                            <span
                              key={tag}
                              className="rounded border border-[#23252a] bg-[#141516] px-1.5 py-0.5 font-mono text-[11px] text-[#d0d6e0]"
                            >
                              {tag}
                            </span>
                          ))}
                        {!snap.failover && (!snap.tags || snap.tags.length === 0) && (
                          <span className="font-mono text-[#8a8f98]">-</span>
                        )}
                      </div>
                    </td>
                    <td data-label="Paths" className="font-mono text-[11px] text-[#8a8f98]">
                      {snap.paths && snap.paths.length > 0 ? snap.paths.join(', ') : '-'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {/* 5. Configuration Form */}
      <section className="surface-card p-5 space-y-5" aria-label="Offsite backup configuration">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h2 className="text-sm font-semibold text-[#f7f8f8]">Configuration</h2>
            <p className="text-xs text-[#8a8f98]">
              Changes saved on the hub are automatically pushed to {standbyLabel} over the authenticated agent link.
            </p>
          </div>
          <StatusBadge
            label={status.config.hasRcloneConfig ? 'rclone.conf Stored' : 'rclone.conf Missing'}
            tone={status.config.hasRcloneConfig ? 'green' : 'yellow'}
          />
        </div>

        <form onSubmit={(e) => void handleSaveConfig(e)} className="space-y-4">
          <div className="flex items-center gap-2.5">
            <input
              id="backup-enabled"
              type="checkbox"
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
              className="size-4 rounded border-[#34343a] bg-[#141516] accent-[#5e6ad2]"
            />
            <label htmlFor="backup-enabled" className="text-xs font-medium text-[#f7f8f8]">
              Enable scheduled daily backups and 36h SLA monitoring
            </label>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div>
              <label htmlFor="backup-root-path" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Backup Root Path
              </label>
              <input
                id="backup-root-path"
                type="text"
                value={rootPath}
                onChange={(e) => setRootPath(e.target.value)}
                placeholder="gdrive:opsdeck-backups"
                aria-invalid={rootPathValidationError ? 'true' : undefined}
                className={`w-full min-h-[44px] rounded-md bg-[#141516] border px-3 text-sm font-mono text-[#f7f8f8] placeholder:text-[#62666d] ${
                  rootPathValidationError ? 'border-[#eb5757]' : 'border-[#23252a]'
                }`}
              />
              {rootPathValidationError ? (
                <p className="mt-1 text-xs text-[#eb5757]">{rootPathValidationError}</p>
              ) : (
                <p className="mt-1 font-mono text-[11px] text-[#8a8f98]">
                  Format: &lt;remote&gt;:&lt;folder&gt;. Repository lives at {rootPath.replace(/\/+$/, '')}/repo.
                </p>
              )}
            </div>

            <div className="grid grid-cols-2 gap-3">
              <div>
                <label htmlFor="backup-schedule-time" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                  Daily Schedule (HH:MM)
                </label>
                <input
                  id="backup-schedule-time"
                  type="text"
                  value={scheduleTime}
                  onChange={(e) => setScheduleTime(e.target.value)}
                  placeholder="03:00"
                  className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3 text-sm font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
                />
              </div>

              <div>
                <label htmlFor="backup-timezone" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                  Timezone
                </label>
                <input
                  id="backup-timezone"
                  type="text"
                  value={timezone}
                  onChange={(e) => setTimezone(e.target.value)}
                  placeholder="Asia/Jakarta"
                  className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3 text-sm font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
                />
              </div>
            </div>
          </div>

          <div className="grid grid-cols-2 sm:grid-cols-5 gap-3">
            <div>
              <label htmlFor="backup-keep-daily" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Keep Daily
              </label>
              <input
                id="backup-keep-daily"
                type="number"
                min={0}
                max={365}
                value={keepDaily}
                onChange={(e) => setKeepDaily(e.target.value)}
                className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3 text-sm font-mono text-[#f7f8f8] tabular-nums"
              />
            </div>

            <div>
              <label htmlFor="backup-keep-weekly" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Keep Weekly
              </label>
              <input
                id="backup-keep-weekly"
                type="number"
                min={0}
                max={104}
                value={keepWeekly}
                onChange={(e) => setKeepWeekly(e.target.value)}
                className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3 text-sm font-mono text-[#f7f8f8] tabular-nums"
              />
            </div>

            <div>
              <label htmlFor="backup-keep-monthly" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Keep Monthly
              </label>
              <input
                id="backup-keep-monthly"
                type="number"
                min={0}
                max={60}
                value={keepMonthly}
                onChange={(e) => setKeepMonthly(e.target.value)}
                className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3 text-sm font-mono text-[#f7f8f8] tabular-nums"
              />
            </div>

            <div>
              <label htmlFor="backup-hp-bwlimit" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                HP bwlimit
              </label>
              <input
                id="backup-hp-bwlimit"
                type="text"
                value={hpBwLimit}
                onChange={(e) => setHpBwLimit(e.target.value)}
                placeholder="2M"
                className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3 text-sm font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
              />
            </div>

            <div className="col-span-2 sm:col-span-1">
              <label htmlFor="backup-verify-day" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Weekly Verify
              </label>
              <select
                id="backup-verify-day"
                value={weeklyVerifyDay}
                onChange={(e) => setWeeklyVerifyDay(e.target.value)}
                className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3 text-xs font-medium text-[#f7f8f8]"
              >
                {WEEKDAYS.map((day) => (
                  <option key={day} value={day}>
                    {day}
                  </option>
                ))}
              </select>
            </div>
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
            <div>
              <label htmlFor="backup-excludes" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                Exclude Patterns (one per line)
              </label>
              <textarea
                id="backup-excludes"
                rows={5}
                value={excludesText}
                onChange={(e) => setExcludesText(e.target.value)}
                placeholder={'Cache/\nCode Cache/\n*.log\nnode_modules/'}
                className="w-full rounded-md bg-[#141516] border border-[#23252a] p-3 text-xs font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
              />
            </div>

            <div>
              <label htmlFor="backup-rclone-conf" className="block text-xs font-medium text-[#d0d6e0] mb-1.5">
                rclone.conf (Write-Only)
              </label>
              <textarea
                id="backup-rclone-conf"
                rows={5}
                value={rcloneConf}
                onChange={(e) => setRcloneConf(e.target.value)}
                placeholder="Paste rclone.conf to update (write-only, never displayed)"
                className="w-full rounded-md bg-[#141516] border border-[#23252a] p-3 text-xs font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
              />
              <p className="mt-1 text-[11px] text-[#8a8f98]">
                Leave blank to keep the existing credentials stored on the server.
              </p>
            </div>
          </div>

          {configError && (
            <div
              role="alert"
              className="rounded-md border border-[#eb5757]/40 bg-[#eb5757]/10 px-3.5 py-2.5 text-xs text-[#f7f8f8]"
            >
              {configError}
            </div>
          )}

          {configNotice && (
            <div
              role="status"
              className="rounded-md border border-[#27a644]/40 bg-[#27a644]/10 px-3.5 py-2.5 text-xs text-[#d0d6e0]"
            >
              {configNotice}
            </div>
          )}

          <div className="flex flex-wrap items-center gap-2 pt-1">
            <button
              type="submit"
              disabled={busyAction !== null || Boolean(rootPathValidationError)}
              className="btn-primary text-xs"
            >
              {busyAction === 'save' ? 'Saving...' : 'Save Config'}
            </button>

            <button
              type="button"
              disabled={busyAction !== null}
              onClick={() => void handleTestDrive()}
              className="tap-target inline-flex items-center rounded-md border border-[#23252a] bg-[#141516] px-4 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8] disabled:opacity-45"
            >
              {busyAction === 'test' ? 'Testing...' : 'Test Drive Connection'}
            </button>

            <button
              type="button"
              disabled={busyAction !== null}
              onClick={() => void handleInitRepo()}
              className="tap-target inline-flex items-center rounded-md border border-[#23252a] bg-[#141516] px-4 text-xs font-medium text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8] disabled:opacity-45"
            >
              {busyAction === 'init' ? 'Initializing...' : 'Init Repo'}
            </button>
          </div>
        </form>
      </section>

      <RecoveryKitDialog
        open={recoveryOpen}
        keyFingerprint={status.keyFingerprint || cluster?.keyFingerprint}
        onClose={handleCloseRecovery}
        onDownloaded={handleRecoveryDownloaded}
        onSessionExpired={onSessionExpired}
      />
    </div>
  );
});
