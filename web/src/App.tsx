import { useCallback, useEffect, useRef, useState } from 'react';
import { AppShell } from './components/AppShell';
import { ChangePinDialog } from './components/ChangePinDialog';
import { ConfirmActionDialog, type PendingConfirmAction } from './components/ConfirmActionDialog';
import { LogViewerDialog, type LogTarget } from './components/LogViewerDialog';
import { PinGate } from './components/PinGate';
import { PrBotSettingsDialog } from './components/PrBotSettingsDialog';
import { PushNotificationsDialog } from './components/PushNotificationsDialog';
import { ErrorNotice, LoadingNotice } from './components/StateNotice';
import {
  UnauthorizedError,
  controlPrBot,
  controlPrSurf,
  fetchOverview,
  getAuthStatus,
  logoutSession,
  runContainerAction,
} from './lib/api';
import { normalizeDevices } from './lib/format';
import type { ContainerAction, OverviewPayload, TabId } from './lib/types';
import { DevicesView, type DeviceSection } from './views/DevicesView';
import { GitHubView } from './views/GitHubView';
import { OverviewView } from './views/OverviewView';
import { PrAutomationView, type PendingPrAction } from './views/PrAutomationView';
import { AgentView } from './views/AgentView';
import { BackupView } from './views/BackupView';

const VALID_TABS = new Set<TabId>(['overview', 'prbot', 'devices', 'backup', 'github', 'agent']);

function initialStateFromUrl(): { tab: TabId; deviceId: string; section: DeviceSection; sessionId: string } {
  if (typeof window === 'undefined') return { tab: 'overview', deviceId: '', section: 'workloads', sessionId: '' };
  const params = new URLSearchParams(window.location.search);
  const rawTab = params.get('tab');
  const rawDevice = params.get('device') || '';
  const rawSession = params.get('session') || '';
  const secParam = params.get('section');
  const rawSection: DeviceSection =
    secParam === 'ports'
      ? 'ports'
      : secParam === 'terminal'
        ? 'terminal'
        : secParam === 'vnc'
          ? 'vnc'
          : secParam === 'standby'
            ? 'standby'
            : 'workloads';
  if (rawTab === 'local' || rawTab === 'server') {
    return { tab: 'devices', deviceId: rawDevice, section: rawSection, sessionId: rawSession };
  }
  if (rawTab === 'ports') {
    return { tab: 'devices', deviceId: rawDevice, section: 'ports', sessionId: rawSession };
  }
  const tab = rawTab && VALID_TABS.has(rawTab as TabId) ? (rawTab as TabId) : 'overview';
  return { tab, deviceId: rawDevice, section: rawSection, sessionId: rawSession };
}

export function App() {
  const [initialRoute] = useState(initialStateFromUrl);
  const [authChecked, setAuthChecked] = useState(false);
  const [authenticated, setAuthenticated] = useState(false);
  const [activeTab, setActiveTab] = useState<TabId>(initialRoute.tab);
  const [selectedDeviceId, setSelectedDeviceId] = useState<string>(initialRoute.deviceId);
  const [deviceSection, setDeviceSection] = useState<DeviceSection>(initialRoute.section);
  const [agentSessionId, setAgentSessionId] = useState<string>(initialRoute.sessionId);

  const [overview, setOverview] = useState<OverviewPayload | null>(null);
  const [loading, setLoading] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);

  const [pendingAction, setPendingAction] = useState<PendingConfirmAction | null>(null);
  const [logTarget, setLogTarget] = useState<LogTarget | null>(null);
  const [pushDialogOpen, setPushDialogOpen] = useState(false);
  const [prBotSettingsOpen, setPrBotSettingsOpen] = useState(false);
  const [changePinDialogOpen, setChangePinDialogOpen] = useState(false);
  const [pushSubscribed, setPushSubscribed] = useState(false);

  const hasOverviewRef = useRef(false);
  const reqSeqRef = useRef(0);
  const activeAbortRef = useRef<AbortController | null>(null);
  const inFlightRef = useRef(false);

  const loadData = useCallback(async (force = false, silent = false) => {
    // Skip overlapping background polls, but always let an explicit manual refresh
    // preempt any slow/stale in-flight request so fresh device status applies immediately.
    if (!force && inFlightRef.current) {
      return;
    }
    if (force && activeAbortRef.current) {
      activeAbortRef.current.abort();
      activeAbortRef.current = null;
    }

    const seq = ++reqSeqRef.current;
    const controller = new AbortController();
    activeAbortRef.current = controller;
    inFlightRef.current = true;
    const timeoutId = window.setTimeout(() => controller.abort(), 15000);

    if (!silent && !hasOverviewRef.current) {
      setLoading(true);
    }
    setRefreshing(true);
    setLoadError(null);
    try {
      const payload = await fetchOverview(force, controller.signal);
      if (reqSeqRef.current !== seq) return;
      hasOverviewRef.current = true;
      setOverview(payload);
    } catch (err) {
      if (reqSeqRef.current !== seq) return;
      if (err instanceof DOMException && err.name === 'AbortError') {
        if (force) {
          setLoadError('Refresh timed out. Tap refresh again.');
        }
        return;
      }
      if (err instanceof UnauthorizedError) {
        hasOverviewRef.current = false;
        setAuthenticated(false);
        setOverview(null);
      } else {
        setLoadError(err instanceof Error ? err.message : 'Failed to load dashboard data.');
      }
    } finally {
      window.clearTimeout(timeoutId);
      if (activeAbortRef.current === controller) {
        activeAbortRef.current = null;
        inFlightRef.current = false;
      }
      if (reqSeqRef.current === seq) {
        setLoading(false);
        setRefreshing(false);
      }
    }
  }, []);

  useEffect(() => {
    let active = true;
    getAuthStatus()
      .then((res) => {
        if (!active) return;
        setAuthenticated(res.authenticated);
        setAuthChecked(true);
      })
      .catch(() => {
        if (!active) return;
        setAuthChecked(true);
      });

    if (typeof window !== 'undefined' && 'serviceWorker' in navigator && 'PushManager' in window && window.isSecureContext) {
      navigator.serviceWorker
        .getRegistration('/sw.js')
        .then((reg) => reg?.pushManager.getSubscription())
        .then((sub) => {
          if (active) setPushSubscribed(Boolean(sub));
        })
        .catch(() => {});
    }

    return () => {
      active = false;
    };
  }, []);

  useEffect(() => {
    if (!authenticated) return;
    void loadData(false, false);
  }, [authenticated, loadData]);

  useEffect(() => {
    if (
      !authenticated ||
      pendingAction ||
      logTarget ||
      pushDialogOpen ||
      prBotSettingsOpen ||
      changePinDialogOpen
    ) {
      return;
    }
    const timer = setInterval(() => {
      void loadData(false, true);
    }, 20000);
    return () => clearInterval(timer);
  }, [authenticated, pendingAction, logTarget, pushDialogOpen, prBotSettingsOpen, changePinDialogOpen, loadData]);

  useEffect(() => {
    if (!authenticated) return;
    const triggerLiveRefresh = () => {
      if (document.visibilityState === 'visible') {
        void loadData(true, true);
      }
    };
    const onOnline = () => {
      void loadData(true, true);
    };
    document.addEventListener('visibilitychange', triggerLiveRefresh);
    window.addEventListener('online', onOnline);
    return () => {
      document.removeEventListener('visibilitychange', triggerLiveRefresh);
      window.removeEventListener('online', onOnline);
    };
  }, [authenticated, loadData]);

  const prEnabled = overview?.prAutomation?.enabled !== false;

  useEffect(() => {
    if (overview && !prEnabled && activeTab === 'prbot') {
      setActiveTab('overview');
    }
  }, [overview, prEnabled, activeTab]);

  useEffect(() => {
    if (!overview || selectedDeviceId) return;
    const devices = normalizeDevices(overview);
    if (devices.length > 0) {
      setSelectedDeviceId(devices[0].id);
    }
  }, [overview, selectedDeviceId]);

  const handleSessionExpired = useCallback(() => {
    hasOverviewRef.current = false;
    setAuthenticated(false);
    setOverview(null);
  }, []);

  const handleAuthenticated = useCallback(() => {
    setAuthenticated(true);
  }, []);

  const handleLock = useCallback(async () => {
    await logoutSession();
    hasOverviewRef.current = false;
    setAuthenticated(false);
    setOverview(null);
  }, []);

  const handleLockClick = useCallback(() => {
    void handleLock();
  }, [handleLock]);

  const handleConfirmAction = useCallback(
    async (pending: PendingConfirmAction) => {
      if (pending.kind === 'container') {
        await runContainerAction(pending.target, pending.containerName, pending.action, pending.deviceId);
      } else if (pending.runner === 'bot') {
        const res = await controlPrBot(pending.action, pending.accountId);
        if (res.error) throw new Error(res.error);
      } else {
        const res = await controlPrSurf(pending.action, pending.accountId);
        if (res.error) throw new Error(res.error);
      }
      await loadData(true, true);
    },
    [loadData],
  );

  const handleSelectTab = useCallback(
    (tab: TabId, deviceId?: string, section: DeviceSection = 'workloads') => {
      setActiveTab(tab);
      if (deviceId) {
        setSelectedDeviceId(deviceId);
        setDeviceSection(section);
      } else if (tab === 'devices') {
        setDeviceSection('workloads');
      }
      window.scrollTo({ top: 0 });
    },
    [],
  );

  const handleRefresh = useCallback((force = true) => loadData(force, true), [loadData]);
  const handleRefreshVoid = useCallback(() => {
    void loadData(true, true);
  }, [loadData]);
  const handleRetryInitialLoad = useCallback(() => {
    void loadData(true, false);
  }, [loadData]);

  const handleOpenPushSettings = useCallback(() => setPushDialogOpen(true), []);
  const handleClosePushSettings = useCallback(() => setPushDialogOpen(false), []);
  const handleOpenPrBotSettings = useCallback(() => setPrBotSettingsOpen(true), []);
  const handleClosePrBotSettings = useCallback(() => setPrBotSettingsOpen(false), []);
  const handlePrBotSaved = useCallback(() => {
    void loadData(true, true);
  }, [loadData]);
  const handleOpenChangePin = useCallback(() => setChangePinDialogOpen(true), []);
  const handleCloseChangePin = useCallback(() => setChangePinDialogOpen(false), []);
  const handleCancelPendingAction = useCallback(() => setPendingAction(null), []);
  const handleCloseLogTarget = useCallback(() => setLogTarget(null), []);

  const handleOpenDevices = useCallback(() => {
    handleSelectTab('devices');
  }, [handleSelectTab]);

  const handleOpenBackup = useCallback(() => {
    handleSelectTab('backup');
  }, [handleSelectTab]);

  const handleSelectDevice = useCallback((id: string) => {
    setSelectedDeviceId(id);
    setDeviceSection('workloads');
  }, []);

  const handleRequestPrConfirm = useCallback((p: PendingPrAction) => {
    setPendingAction({ kind: 'prbot', ...p });
  }, []);

  const handleRequestContainerAction = useCallback(
    (
      target: 'local' | 'remote',
      containerName: string,
      action: ContainerAction,
      deviceId?: string,
      deviceName?: string,
    ) => {
      setPendingAction({ kind: 'container', target, deviceId, deviceName, containerName, action });
    },
    [],
  );

  const handleOpenContainerLogs = useCallback(
    (target: 'local' | 'remote', containerName: string, deviceId?: string, deviceName?: string) => {
      setLogTarget({ target, deviceId, deviceName, containerName });
    },
    [],
  );

  const handleOpenHostServiceLogs = useCallback(
    (id: string, name: string, deviceId?: string, deviceName?: string) => {
      setLogTarget({ target: 'host-service', deviceId, deviceName, containerName: id, displayName: name });
    },
    [],
  );

  useEffect(() => {
    const onNavigateEvent = (ev: Event) => {
      const detail = (ev as CustomEvent<{ tab?: TabId; deviceId?: string }>).detail;
      if (detail?.tab && VALID_TABS.has(detail.tab)) {
        handleSelectTab(detail.tab, detail.deviceId);
      }
    };
    window.addEventListener('opsdeck:navigate', onNavigateEvent);
    return () => window.removeEventListener('opsdeck:navigate', onNavigateEvent);
  }, [handleSelectTab]);

  if (!authChecked) {
    return (
      <main className="min-h-dvh bg-[#08090a] flex items-center justify-center p-6">
        <p className="font-mono text-xs text-[#8a8f98]">Checking session...</p>
      </main>
    );
  }

  if (!authenticated) {
    return <PinGate onAuthenticated={handleAuthenticated} />;
  }

  const normalizedDevices = overview ? normalizeDevices(overview) : [];

  return (
    <>
      <AppShell
        activeTab={activeTab}
        onSelectTab={handleSelectTab}
        prEnabled={prEnabled}
        refreshing={refreshing}
        lastUpdated={overview?.collectedAt ?? null}
        alertCount={overview?.alerts.length ?? 0}
        pushSubscribed={pushSubscribed}
        onOpenPushSettings={handleOpenPushSettings}
        onOpenIntegrations={handleOpenPrBotSettings}
        onOpenChangePin={handleOpenChangePin}
        onRefresh={handleRefreshVoid}
        onLock={handleLockClick}
      >
        {activeTab === 'agent' ? (
          <AgentView
            initialSessionId={agentSessionId || null}
            onSessionChange={setAgentSessionId}
            onRefreshStatus={handleRefreshVoid}
            onOpenDevices={handleOpenDevices}
          />
        ) : activeTab === 'backup' ? (
          <BackupView
            devices={normalizedDevices}
            hubDeviceId={overview?.hubDeviceId}
            onBackupChanged={handleRefreshVoid}
            onSessionExpired={handleSessionExpired}
          />
        ) : loading && !overview ? (
          <LoadingNotice label="Loading OpsDeck telemetry..." />
        ) : loadError && !overview ? (
          <ErrorNotice
            title="Unable to load dashboard telemetry"
            message={loadError}
            onRetry={handleRetryInitialLoad}
          />
        ) : overview ? (
          <>
            {loadError && (
              <div className="mb-4">
                <ErrorNotice
                  title="Background refresh failed"
                  message={loadError}
                  onRetry={handleRefreshVoid}
                />
              </div>
            )}

            {activeTab === 'overview' && (
              <OverviewView
                data={overview}
                onNavigate={handleSelectTab}
                onRefresh={handleRefresh}
              />
            )}
            {activeTab === 'prbot' && (
              <PrAutomationView
                data={overview.prAutomation}
                onRefresh={handleRefresh}
                onRequestConfirm={handleRequestPrConfirm}
                onOpenSettings={handleOpenPrBotSettings}
              />
            )}
            {activeTab === 'devices' && (
              <DevicesView
                data={overview}
                selectedDeviceId={selectedDeviceId}
                initialSection={deviceSection}
                onSelectDevice={handleSelectDevice}
                onRefresh={handleRefreshVoid}
                onRequestAction={handleRequestContainerAction}
                onOpenLogs={handleOpenContainerLogs}
                onOpenHostServiceLogs={handleOpenHostServiceLogs}
                onOpenBackup={handleOpenBackup}
              />
            )}
            {activeTab === 'github' && (
              <GitHubView
                github={overview.github}
                onRefresh={handleRefreshVoid}
              />
            )}
          </>
        ) : null}
      </AppShell>

      <ConfirmActionDialog
        pending={pendingAction}
        onCancel={handleCancelPendingAction}
        onConfirm={handleConfirmAction}
      />

      <LogViewerDialog
        logTarget={logTarget}
        onClose={handleCloseLogTarget}
      />

      <PushNotificationsDialog
        open={pushDialogOpen}
        onClose={handleClosePushSettings}
        onSubscriptionChange={setPushSubscribed}
      />

      <PrBotSettingsDialog
        open={prBotSettingsOpen}
        onClose={handleClosePrBotSettings}
        onSaved={handlePrBotSaved}
      />

      <ChangePinDialog
        open={changePinDialogOpen}
        onClose={handleCloseChangePin}
        onSessionExpired={handleSessionExpired}
      />
    </>
  );
}
export default App;
