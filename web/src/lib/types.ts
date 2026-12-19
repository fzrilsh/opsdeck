export type TabId = 'overview' | 'prbot' | 'devices' | 'backup' | 'github' | 'agent';
export type ContainerAction = 'start' | 'stop' | 'restart';

export interface DiskInfo {
  mount: string;
  label: string;
  totalBytes: number;
  usedBytes: number;
  availableBytes: number;
  usedPercent: number;
}

export interface BatteryInfo {
  present: boolean;
  percent: number | null;
  state: string;
  powerSource: string;
}

export interface LocalHostInfo {
  hostname: string;
  model: string;
  chip: string;
  osVersion: string;
  uptimeSeconds: number;
  cpuCores: number;
  cpuUsagePercent: number | null;
  cpuUserPercent?: number | null;
  cpuSystemPercent?: number | null;
  loadAvg: [number, number, number];
  memoryTotalBytes: number;
  memoryUsedBytes: number;
  memoryUsedPercent: number;
  disks: DiskInfo[];
  battery: BatteryInfo;
  network: {
    lanIp: string | null;
    tailscaleIp: string | null;
    tailscaleDnsName: string | null;
    tailscaleState: string;
  };
  collectedAt: string;
}

export interface PortBindingInfo {
  hostIp: string;
  hostPort: number;
  containerPort: number;
  protocol: string;
}

export interface DockerContainerInfo {
  id: string;
  name: string;
  project: string;
  service: string;
  image: string;
  state: string;
  status: string;
  health: string | null;
  restartPolicy: string;
  ports: PortBindingInfo[];
  cpuPercent: number | null;
  memUsageBytes: number | null;
  memLimitBytes: number | null;
  memPercent: number | null;
}

export interface DockerInventory {
  target: 'local' | 'remote';
  reachable: boolean;
  error: string | null;
  containers: DockerContainerInfo[];
  runningCount: number;
  totalCount: number;
  collectedAt: string;
}

export interface HostServiceInfo {
  id: string;
  name: string;
  kind: 'tmux' | 'cron' | 'daemon';
  status: 'running' | 'warning' | 'stopped';
  command: string;
  cwd: string | null;
  pid: number | null;
  uptimeText: string | null;
  memBytes: number | null;
  detail: string;
  hasLogs: boolean;
}

export interface RemoteServerInfo {
  alias: string;
  host: string;
  port: number;
  reachable: boolean;
  latencyMs: number | null;
  error: string | null;
  hostname: string | null;
  kernel: string | null;
  uptimeText: string | null;
  cpuCores: number | null;
  cpuUsagePercent: number | null;
  cpuUserPercent?: number | null;
  cpuSystemPercent?: number | null;
  loadAvg: [number, number, number] | null;
  memoryTotalBytes: number | null;
  memoryUsedBytes: number | null;
  memoryUsedPercent: number | null;
  swapTotalBytes: number | null;
  swapUsedBytes: number | null;
  swapUsedPercent: number | null;
  disk: DiskInfo | null;
  docker: DockerInventory;
  hostServices: HostServiceInfo[];
  ports?: PortEntry[];
  collectedAt: string;
}

export interface GitHubPrItem {
  number: number;
  title: string;
  repo: string;
  author: string;
  url: string;
  updatedAt: string;
  isDraft: boolean;
  kind: 'authored' | 'review_requested' | 'repo_open';
}

export interface GitHubIssueItem {
  number: number;
  title: string;
  repo: string;
  url: string;
  updatedAt: string;
}

export interface GitHubWorkflowRun {
  id: number;
  name: string;
  repo: string;
  branch: string;
  status: string;
  conclusion: string | null;
  updatedAt: string;
  url: string;
}

export interface GitHubNotificationItem {
  id: string;
  reason: string;
  title: string;
  type: string;
  repo: string;
  updatedAt: string;
  url: string;
}

export interface GitHubSummary {
  account: string;
  reachable: boolean;
  error: string | null;
  authoredPrs: GitHubPrItem[];
  reviewRequests: GitHubPrItem[];
  openPrs: GitHubPrItem[];
  issues: GitHubIssueItem[];
  workflowRuns: GitHubWorkflowRun[];
  notifications: GitHubNotificationItem[];
  collectedAt: string;
}

export interface PortEntry {
  port: number;
  protocol: string;
  project: string;
  service: string;
  containerName: string | null;
  bindAddress: string;
  autoStart: 'yes' | 'no' | 'native';
  status: 'running' | 'stopped' | 'unknown';
  openableHttp: boolean;
  path: string;
  note: string;
}

export interface AlertItem {
  id: string;
  severity: 'critical' | 'warning';
  source: 'local' | 'server' | 'docker' | 'prbot' | 'backup' | 'device';
  deviceId?: string;
  link?: string;
  title: string;
  detail: string;
}

export interface PrAnalyticsSummary {
  follow: { hour: number; day: number; total: number };
  like: { hour: number; day: number; total: number };
  unfollowed: number;
  blocked: boolean;
  blockedUntil: number;
  rateLimited: boolean;
  rateLimitUntil: number;
}

export interface PrBotAccountStatus {
  id: string;
  name: string;
  email?: string;
  provider?: string;
  running: boolean;
  pid?: number | null;
  uptimeMs?: number;
  exitCode?: number | null;
  loggedOut?: boolean;
  igIssue?: string | null;
  localMode?: string;
  localProfile?: string;
  localProxy?: string;
  kernelProfile?: string;
  watchdog?: { kind: string | null; reason: string; waitMs: number; wakeAt: number | null };
  analytics?: PrAnalyticsSummary;
}

export interface PrSurfWorkerStatus {
  accountId: string;
  accountName: string;
  running: boolean;
  phase: string;
  currentDomain?: string;
  currentSeconds?: number;
  currentReward?: number;
  heldVisits: number;
  heldSum: number;
  sessionVisits: number;
  sessionEarned: number;
  uptimeMs: number;
  captchaRequired: boolean;
  lastMessage?: string;
  lastError?: string;
}

export interface PrLogEntry {
  n: number;
  id: string;
  ts: number;
  level: string;
  source: string;
  account: string;
  message: string;
}

export interface PrAccountInsights {
  kernel?: {
    ok?: boolean;
    running?: boolean;
    provider?: string;
    mode?: string;
    profile?: string;
    proxy?: string;
    activeSessions?: number;
    error?: string;
    status?: string;
  };
  pr?: {
    balance?: number;
    board?: {
      contest?: boolean;
      me?: { place?: number; tasks?: number };
      prizes?: number[];
      total?: number;
      weekEnd?: string;
    };
    days?: Array<{ day: string; earned: number; tasks: number }>;
  };
}

export interface PrAutomationSummary {
  enabled?: boolean;
  reachable: boolean;
  sessionExpired: boolean;
  error: string | null;
  baseUrl: string;
  publicUrl?: string;
  repoUrl?: string;
  status: {
    bot?: {
      running: boolean;
      pid?: number | null;
      startedAt?: number | null;
      uptimeMs?: number;
      restarts?: number;
      manualStop?: boolean;
      lastError?: string | null;
      exitCode?: number | null;
      nextWake?: number | null;
    };
    surfing?: {
      enabled: boolean;
      running: boolean;
      activeCount: number;
      sessionVisits: number;
      sessionEarned: number;
      heldVisits: number;
      heldSum: number;
      captchaWaiting: number;
      manualStop: boolean;
      lastError: string | null;
      accounts: PrSurfWorkerStatus[];
    };
    accounts?: {
      mode?: string;
      totalAccounts?: number;
      items?: PrBotAccountStatus[];
    };
    analytics?: PrAnalyticsSummary;
    settingsSummary?: Record<string, string>;
  } | null;
  insights: {
    accounts?: Record<string, PrAccountInsights>;
  } | null;
  version: {
    currentVersion?: string;
    latestVersion?: string;
    updateAvailable?: boolean;
    releaseUrl?: string;
    notes?: string[];
  } | null;
  recentLogs: PrLogEntry[];
  collectedAt: string;
}

export interface StandbyServiceStatus {
  name: string;
  state: 'run' | 'down' | 'unknown' | string;
  pid?: number;
  uptimeSeconds?: number;
  detail?: string;
}

export interface StandbyHealthCheck {
  name: string;
  target: string;
  healthy: boolean;
  statusCode?: number;
  latencyMs: number;
  detail?: string;
}

export interface StandbyFailoverState {
  failoverActive: boolean;
  failoverSince?: string;
  dbDirtyLock: boolean;
  dbDirtySince?: string;
  mode: 'active' | 'standby' | string;
}

export interface StandbySyncTargetResult {
  name: string;
  filesUpdated: number;
  filesSkipped: number;
  bytesTransferred: number;
  error?: string;
}

export interface StandbySyncStatus {
  running: boolean;
  state: 'idle' | 'running' | 'ok' | 'partial' | 'skipped_guard' | 'error' | string;
  lastAttemptAt?: string | null;
  lastSuccessAt?: string | null;
  durationMs: number;
  guardReason?: string;
  filesUpdated: number;
  filesSkipped: number;
  bytesTransferred: number;
  pgDatabases?: string[];
  targets?: StandbySyncTargetResult[];
  error?: string;
}

export interface StandbyDeviceSnapshot {
  deviceId: string;
  label: string;
  hostname: string;
  osVersion: string;
  arch: string;
  uptimeSeconds: number;
  memoryTotalBytes: number;
  memoryUsedBytes: number;
  memoryUsedPercent: number;
  storage?: DiskInfo | null;
  services: StandbyServiceStatus[];
  healthChecks: StandbyHealthCheck[];
  failover: StandbyFailoverState;
  sync: StandbySyncStatus;
  collectedAt: string;
}

export interface StandbyDeviceInfo {
  deviceId: string;
  label: string;
  connected: boolean;
  lastSeenAt: string | null;
  snapshot?: StandbyDeviceSnapshot | null;
}

export type BackupPipelinePhase =
  | 'idle'
  | 'dumping_db'
  | 'staging'
  | 'verifying'
  | 'uploading'
  | 'pruning'
  | 'done'
  | 'failed';

export type BackupRunnerId = string;

export interface BackupRetentionPolicy {
  keepDaily: number;
  keepWeekly: number;
  keepMonthly: number;
}

export interface BackupConfig {
  enabled: boolean;
  rootPath: string;
  scheduleTime: string;
  timezone: string;
  retention: BackupRetentionPolicy;
  excludes: string[];
  hpBwLimit: string;
  weeklyVerifyDay: string;
  hasRcloneConfig: boolean;
}

export interface BackupConfigUpdateRequest {
  enabled?: boolean;
  rootPath?: string;
  scheduleTime?: string;
  timezone?: string;
  retention?: BackupRetentionPolicy;
  excludes?: string[];
  hpBwLimit?: string;
  weeklyVerifyDay?: string;
  rcloneConf?: string;
}

export interface BackupRecoveryAuditEntry {
  downloadedAt: string;
  ip: string;
}

export interface BackupPipelineState {
  running: boolean;
  state: BackupPipelinePhase | string;
  runner?: string;
  startedAt?: string | null;
  finishedAt?: string | null;
  message?: string;
  error?: string;
  progressPercent?: number;
  bytesDone?: number;
  bytesTotal?: number;
  filesDone?: number;
  filesTotal?: number;
  secondsRemaining?: number;
}

export interface BackupClusterState {
  lastSuccessAt?: string | null;
  lastRunner?: string;
  snapshotId?: string;
  sizeBytes?: number;
  keyFingerprint?: string;
  failoverTag?: boolean;
  lastVerifyAt?: string | null;
  lastVerifyOk?: boolean | null;
  lastVerifyError?: string;
}

export interface BackupToolsAvailability {
  restic: boolean;
  rclone: boolean;
  pgRestore: boolean;
}

export interface BackupStatusView {
  config: BackupConfig;
  keyFingerprint: string;
  recoveryKeyDownloaded: boolean;
  recoveryAudit: BackupRecoveryAuditEntry[];
  pipeline: BackupPipelineState;
  clusterState?: BackupClusterState | null;
  slaOverdue: boolean;
  hoursSinceLastSuccess?: number | null;
  toolsAvailable: BackupToolsAvailability;
}

export interface BackupSnapshotInfo {
  id: string;
  shortId: string;
  time: string;
  hostname: string;
  tags?: string[];
  paths?: string[];
  runner?: string;
  failover?: boolean;
}

export interface BackupOverviewSummary {
  enabled: boolean;
  rootPath: string;
  lastSuccessAt?: string | null;
  lastRunner?: string;
  snapshotId?: string;
  slaOverdue: boolean;
  recoveryKeyDownloaded: boolean;
  pipelineState?: string;
  running?: boolean;
}

export type DeviceKind = 'workstation' | 'server' | 'standby';

export interface ManagedDevice {
  id: string;
  name: string;
  kind: DeviceKind;
  os: 'darwin' | 'windows' | 'linux' | 'android' | string;
  arch: string;
  transport: 'local' | 'ws';
  online: boolean;
  lastSeenAt: string | null;
  capabilities: string[];
  alertOffline: boolean;
  diskThresholdGb: number;
  enabled: boolean;
  legacySecretAllowed: boolean;
  hasDeviceToken?: boolean;
  hasToken?: boolean;
  tags?: string[];
  host?: LocalHostInfo | null;
  docker?: DockerInventory | null;
  ports?: PortEntry[];
  hostServices?: HostServiceInfo[];
  standby?: StandbyDeviceSnapshot | null;
  vncAvailable?: boolean;
  ttsAvailable?: boolean;
  accessibilityTrusted?: boolean;
  screenRecordingTrusted?: boolean;
  toolsCount?: number;
}

export interface DeviceInstallCommands {
  windowsPowershell?: string;
  windowsPowershellVnc?: string;
  unixShell?: string;
}

export interface CreateDeviceInput {
  name: string;
  id?: string;
  kind: DeviceKind;
  os: string;
  alertOffline?: boolean;
  diskThresholdGb?: number;
}

export interface CreateDeviceResponse {
  device: ManagedDevice;
  enrollmentToken: string;
  expiresAt: string;
  install: DeviceInstallCommands;
}

export interface UpdateDeviceInput {
  name?: string;
  alertOffline?: boolean;
  diskThresholdGb?: number;
  enabled?: boolean;
  tags?: string[];
}

export interface RotateDeviceTokenResponse {
  device?: ManagedDevice;
  token?: string;
  enrollmentToken?: string;
  expiresAt?: string;
  install?: DeviceInstallCommands;
}

export interface PrAutomationConfig {
  enabled: boolean;
  baseUrl: string;
  publicUrl: string;
  hasCookie?: boolean;
  repoUrl?: string;
}

export interface OverviewPayload {
  alerts: AlertItem[];
  devices?: ManagedDevice[];
  hubDeviceId?: string;
  macAgent?: {
    connected: boolean;
    lastSeenAt: string | null;
  };
  standby?: StandbyDeviceInfo | null;
  backup?: BackupOverviewSummary | null;
  localHost: LocalHostInfo | null;
  localDocker: DockerInventory;
  remote: RemoteServerInfo;
  github: GitHubSummary;
  prAutomation: PrAutomationSummary;
  ports: PortEntry[];
  collectedAt: string;
}

export interface AgentOnlineDevice {
  id: string;
  name: string;
  os: string;
  kind: string;
  online: boolean;
  capabilities?: string[];
  accessibilityTrusted?: boolean;
}

export interface AgentStatus {
  ready: boolean;
  googleReady: boolean;
  groqReady: boolean;
  enabledKeyCount: number;
  macConnected: boolean;
  macLastSeenAt: string | null;
  onlineDevices?: AgentOnlineDevice[];
  toolCount: number;
  toolsCount?: number;
  ttsAvailable?: boolean;
  ttsSampleRate?: number;
  accessibilityTrusted?: boolean;
  screenRecordingTrusted?: boolean;
}

export type DesktopMode = 'auto_safe' | 'step_confirm';

export interface DesktopFlow {
  id: string;
  name: string;
  description: string;
  appName: string;
  appBundleId: string;
  params: string[];
  stepCount: number;
  steps?: unknown[];
  successCount: number;
  failCount: number;
  lastUsedAt?: string;
  updatedAt: string;
}

export interface DesktopTargetHighlight {
  boundsNorm?: { x: number; y: number; w: number; h: number };
  label?: string;
  action?: string;
  phase: 'observing' | 'acting' | 'confirm_pending' | 'clear';
}

export interface AgentFlowSavedEvent {
  id: string;
  name: string;
  appName: string;
  stepCount: number;
  updated: boolean;
}

export interface AgentSession {
  id: string;
  title: string;
  mode: string;
  tier: 'fast' | 'deep' | string;
  pinned: boolean;
  createdAt: string;
  updatedAt: string;
}

export interface AgentToolCall {
  id: string;
  name: string;
  args?: Record<string, unknown>;
  result?: string;
  status?: string;
  deviceId?: string;
}

export interface AgentMediaAttachment {
  id: string;
  url: string;
  mimeType: string;
  filename: string;
  sizeBytes?: number;
  kind?: 'image' | 'pdf' | 'audio' | 'text' | 'file' | string;
  width?: number;
  height?: number;
  caption?: string;
}

export interface AgentMessage {
  id: number;
  sessionId: string;
  role: 'user' | 'assistant' | 'tool';
  content: string;
  modelUsed?: string;
  toolCalls?: AgentToolCall[];
  toolCallId?: string;
  attachments?: AgentMediaAttachment[];
  createdAt: string;
}

export interface AgentConfirmationRequest {
  approvalId: string;
  sessionId: string;
  toolName: string;
  deviceId?: string;
  summary?: string;
  args: Record<string, unknown>;
}

export interface AgentProviderKey {
  id: string;
  provider: 'google' | 'groq' | string;
  label: string;
  maskedKey: string;
  enabled: boolean;
  priority: number;
  lastError?: string;
  cooldownUntil?: string;
  createdAt: string;
  updatedAt: string;
}

export interface AgentModelSpec {
  provider: 'google' | 'groq';
  model: string;
}

export interface AgentSettings {
  pools: Record<string, AgentModelSpec[]>;
  systemInstructions: string;
}

export interface AgentMemoryRecord {
  id: number;
  category: string;
  title: string;
  content: string;
  source: string;
  createdAt: string;
  hasVector?: boolean;
  score?: number;
}

export interface AgentToolSpec {
  name: string;
  description: string;
  requiresConfirmation: boolean;
  source: string;
  deviceId?: string;
}

export interface AgentAsyncJob {
  id: string;
  sessionId: string;
  deviceId: string;
  toolName: string;
  conversationId?: string;
  title?: string;
  status: string;
  summary?: string;
  output?: string;
  error?: string;
  createdAt: string;
  updatedAt: string;
}
