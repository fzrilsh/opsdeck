package domain

import "encoding/json"

type ContainerAction string

const (
	ActionStart   ContainerAction = "start"
	ActionStop    ContainerAction = "stop"
	ActionRestart ContainerAction = "restart"
)

type DiskInfo struct {
	Mount          string  `json:"mount"`
	Label          string  `json:"label"`
	TotalBytes     uint64  `json:"totalBytes"`
	UsedBytes      uint64  `json:"usedBytes"`
	AvailableBytes uint64  `json:"availableBytes"`
	UsedPercent    float64 `json:"usedPercent"`
}

type BatteryInfo struct {
	Present     bool     `json:"present"`
	Percent     *float64 `json:"percent"`
	State       string   `json:"state"`
	PowerSource string   `json:"powerSource"`
}

type LocalNetworkInfo struct {
	LanIP            *string `json:"lanIp"`
	TailscaleIP      *string `json:"tailscaleIp"`
	TailscaleDNSName *string `json:"tailscaleDnsName"`
	TailscaleState   string  `json:"tailscaleState"`
}

type LocalHostInfo struct {
	Hostname          string           `json:"hostname"`
	Model             string           `json:"model"`
	Chip              string           `json:"chip"`
	OSVersion         string           `json:"osVersion"`
	UptimeSeconds     float64          `json:"uptimeSeconds"`
	CPUCores          int              `json:"cpuCores"`
	CPUUsagePercent   *float64         `json:"cpuUsagePercent"`
	CPUUserPercent    *float64         `json:"cpuUserPercent,omitempty"`
	CPUSystemPercent  *float64         `json:"cpuSystemPercent,omitempty"`
	LoadAvg           [3]float64       `json:"loadAvg"`
	MemoryTotalBytes  uint64           `json:"memoryTotalBytes"`
	MemoryUsedBytes   uint64           `json:"memoryUsedBytes"`
	MemoryUsedPercent float64          `json:"memoryUsedPercent"`
	Disks             []DiskInfo       `json:"disks"`
	Battery           BatteryInfo      `json:"battery"`
	Network           LocalNetworkInfo `json:"network"`
	CollectedAt       string           `json:"collectedAt"`
}

type PortBindingInfo struct {
	HostIP        string `json:"hostIp"`
	HostPort      int    `json:"hostPort"`
	ContainerPort int    `json:"containerPort"`
	Protocol      string `json:"protocol"`
}

type DockerContainerInfo struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Project       string            `json:"project"`
	Service       string            `json:"service"`
	Image         string            `json:"image"`
	State         string            `json:"state"`
	Status        string            `json:"status"`
	Health        *string           `json:"health"`
	RestartPolicy string            `json:"restartPolicy"`
	Ports         []PortBindingInfo `json:"ports"`
	CPUPercent    *float64          `json:"cpuPercent"`
	MemUsageBytes *uint64           `json:"memUsageBytes"`
	MemLimitBytes *uint64           `json:"memLimitBytes"`
	MemPercent    *float64          `json:"memPercent"`
}

type DockerInventory struct {
	Target       string                `json:"target"`
	Reachable    bool                  `json:"reachable"`
	Error        *string               `json:"error"`
	Containers   []DockerContainerInfo `json:"containers"`
	RunningCount int                   `json:"runningCount"`
	TotalCount   int                   `json:"totalCount"`
	CollectedAt  string                `json:"collectedAt"`
}

type HostServiceInfo struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Kind       string  `json:"kind"`
	Status     string  `json:"status"`
	Command    string  `json:"command"`
	Cwd        *string `json:"cwd"`
	PID        *int    `json:"pid"`
	UptimeText *string `json:"uptimeText"`
	MemBytes   *uint64 `json:"memBytes"`
	Detail     string  `json:"detail"`
	HasLogs    bool    `json:"hasLogs"`
}

type RemoteServerInfo struct {
	Alias             string            `json:"alias"`
	Host              string            `json:"host"`
	Port              int               `json:"port"`
	Reachable         bool              `json:"reachable"`
	LatencyMs         *int              `json:"latencyMs"`
	Error             *string           `json:"error"`
	Hostname          *string           `json:"hostname"`
	Kernel            *string           `json:"kernel"`
	UptimeText        *string           `json:"uptimeText"`
	CPUCores          *int              `json:"cpuCores"`
	CPUUsagePercent   *float64          `json:"cpuUsagePercent"`
	CPUUserPercent    *float64          `json:"cpuUserPercent,omitempty"`
	CPUSystemPercent  *float64          `json:"cpuSystemPercent,omitempty"`
	LoadAvg           *[3]float64       `json:"loadAvg"`
	MemoryTotalBytes  *uint64           `json:"memoryTotalBytes"`
	MemoryUsedBytes   *uint64           `json:"memoryUsedBytes"`
	MemoryUsedPercent *float64          `json:"memoryUsedPercent"`
	SwapTotalBytes    *uint64           `json:"swapTotalBytes"`
	SwapUsedBytes     *uint64           `json:"swapUsedBytes"`
	SwapUsedPercent   *float64          `json:"swapUsedPercent"`
	Disk              *DiskInfo         `json:"disk"`
	Docker            DockerInventory   `json:"docker"`
	HostServices      []HostServiceInfo `json:"hostServices"`
	Ports             []PortEntry       `json:"ports"`
	CollectedAt       string            `json:"collectedAt"`
}

type GitHubPrItem struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Repo      string `json:"repo"`
	Author    string `json:"author"`
	URL       string `json:"url"`
	UpdatedAt string `json:"updatedAt"`
	IsDraft   bool   `json:"isDraft"`
	Kind      string `json:"kind"`
}

type GitHubIssueItem struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Repo      string `json:"repo"`
	URL       string `json:"url"`
	UpdatedAt string `json:"updatedAt"`
}

type GitHubWorkflowRun struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Repo       string  `json:"repo"`
	Branch     string  `json:"branch"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	UpdatedAt  string  `json:"updatedAt"`
	URL        string  `json:"url"`
}

type GitHubNotificationItem struct {
	ID        string `json:"id"`
	Reason    string `json:"reason"`
	Title     string `json:"title"`
	Type      string `json:"type"`
	Repo      string `json:"repo"`
	UpdatedAt string `json:"updatedAt"`
	URL       string `json:"url"`
}

type GitHubSummary struct {
	Account        string                   `json:"account"`
	Reachable      bool                     `json:"reachable"`
	Error          *string                  `json:"error"`
	AuthoredPrs    []GitHubPrItem           `json:"authoredPrs"`
	ReviewRequests []GitHubPrItem           `json:"reviewRequests"`
	OpenPrs        []GitHubPrItem           `json:"openPrs"`
	Issues         []GitHubIssueItem        `json:"issues"`
	WorkflowRuns   []GitHubWorkflowRun      `json:"workflowRuns"`
	Notifications  []GitHubNotificationItem `json:"notifications"`
	CollectedAt    string                   `json:"collectedAt"`
}

type PortEntry struct {
	Port          int     `json:"port"`
	Protocol      string  `json:"protocol"`
	Project       string  `json:"project"`
	Service       string  `json:"service"`
	ContainerName *string `json:"containerName"`
	BindAddress   string  `json:"bindAddress"`
	AutoStart     string  `json:"autoStart"`
	Status        string  `json:"status"`
	OpenableHttp  bool    `json:"openableHttp"`
	Path          string  `json:"path"`
	Note          string  `json:"note"`
}

type AlertItem struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Source   string `json:"source"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	DeviceID string `json:"deviceId,omitempty"`
	Link     string `json:"link,omitempty"`
}

type PrLogEntry struct {
	N       int    `json:"n"`
	ID      string `json:"id"`
	Ts      int64  `json:"ts"`
	Level   string `json:"level"`
	Source  string `json:"source"`
	Account string `json:"account"`
	Message string `json:"message"`
}

type PrAutomationSummary struct {
	Enabled        bool            `json:"enabled"`
	Reachable      bool            `json:"reachable"`
	SessionExpired bool            `json:"sessionExpired"`
	Error          *string         `json:"error"`
	BaseURL        string          `json:"baseUrl"`
	Status         json.RawMessage `json:"status"`
	Insights       json.RawMessage `json:"insights"`
	Version        json.RawMessage `json:"version"`
	RecentLogs     []PrLogEntry    `json:"recentLogs"`
	CollectedAt    string          `json:"collectedAt"`
}

type MacAgentStatus struct {
	Connected  bool    `json:"connected"`
	LastSeenAt *string `json:"lastSeenAt"`
}

type StandbyServiceStatus struct {
	Name          string `json:"name"`
	State         string `json:"state"`
	PID           *int   `json:"pid,omitempty"`
	UptimeSeconds *int64 `json:"uptimeSeconds,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

type StandbyHealthCheck struct {
	Name       string `json:"name"`
	Target     string `json:"target"`
	Healthy    bool   `json:"healthy"`
	StatusCode *int   `json:"statusCode,omitempty"`
	LatencyMs  int64  `json:"latencyMs"`
	Detail     string `json:"detail,omitempty"`
}

type StandbyFailoverState struct {
	FailoverActive bool   `json:"failoverActive"`
	FailoverSince  string `json:"failoverSince,omitempty"`
	DBDirtyLock    bool   `json:"dbDirtyLock"`
	DBDirtySince   string `json:"dbDirtySince,omitempty"`
	Mode           string `json:"mode"`
}

type StandbySyncTargetResult struct {
	Name             string `json:"name"`
	FilesUpdated     int    `json:"filesUpdated"`
	FilesSkipped     int    `json:"filesSkipped"`
	BytesTransferred int64  `json:"bytesTransferred"`
	Error            string `json:"error,omitempty"`
}

type StandbySyncStatus struct {
	Running          bool                      `json:"running"`
	State            string                    `json:"state"`
	LastAttemptAt    *string                   `json:"lastAttemptAt,omitempty"`
	LastSuccessAt    *string                   `json:"lastSuccessAt,omitempty"`
	DurationMs       int64                     `json:"durationMs"`
	GuardReason      string                    `json:"guardReason,omitempty"`
	FilesUpdated     int                       `json:"filesUpdated"`
	FilesSkipped     int                       `json:"filesSkipped"`
	BytesTransferred int64                     `json:"bytesTransferred"`
	PGDatabases      []string                  `json:"pgDatabases,omitempty"`
	Targets          []StandbySyncTargetResult `json:"targets,omitempty"`
	Error            string                    `json:"error,omitempty"`
}

type StandbyDeviceSnapshot struct {
	DeviceID          string                 `json:"deviceId"`
	Label             string                 `json:"label"`
	Hostname          string                 `json:"hostname"`
	OSVersion         string                 `json:"osVersion"`
	Arch              string                 `json:"arch"`
	UptimeSeconds     float64                `json:"uptimeSeconds"`
	MemoryTotalBytes  uint64                 `json:"memoryTotalBytes"`
	MemoryUsedBytes   uint64                 `json:"memoryUsedBytes"`
	MemoryUsedPercent float64                `json:"memoryUsedPercent"`
	Storage           *DiskInfo              `json:"storage,omitempty"`
	Services          []StandbyServiceStatus `json:"services"`
	HealthChecks      []StandbyHealthCheck   `json:"healthChecks"`
	Failover          StandbyFailoverState   `json:"failover"`
	Sync              StandbySyncStatus      `json:"sync"`
	CollectedAt       string                 `json:"collectedAt"`
}

type StandbyDeviceInfo struct {
	DeviceID   string                 `json:"deviceId"`
	Label      string                 `json:"label"`
	Connected  bool                   `json:"connected"`
	LastSeenAt *string                `json:"lastSeenAt"`
	Snapshot   *StandbyDeviceSnapshot `json:"snapshot,omitempty"`
}

type BackupOverviewSummary struct {
	Enabled               bool    `json:"enabled"`
	RootPath              string  `json:"rootPath"`
	LastSuccessAt         *string `json:"lastSuccessAt,omitempty"`
	LastRunner            string  `json:"lastRunner,omitempty"`
	SnapshotID            string  `json:"snapshotId,omitempty"`
	SLAOverdue            bool    `json:"slaOverdue"`
	RecoveryKeyDownloaded bool    `json:"recoveryKeyDownloaded"`
	PipelineState         string  `json:"pipelineState,omitempty"`
	Running               bool    `json:"running"`
}

type ManagedDevice struct {
	ID                     string                 `json:"id"`
	Name                   string                 `json:"name"`
	Kind                   string                 `json:"kind"`
	OS                     string                 `json:"os"`
	Arch                   string                 `json:"arch"`
	Transport              string                 `json:"transport"`
	Online                 bool                   `json:"online"`
	LastSeenAt             *string                `json:"lastSeenAt,omitempty"`
	Capabilities           []string               `json:"capabilities"`
	AlertOffline           bool                   `json:"alertOffline"`
	DiskThresholdGB        float64                `json:"diskThresholdGb"`
	Enabled                bool                   `json:"enabled"`
	LegacySecretAllowed    bool                   `json:"legacySecretAllowed"`
	HasDeviceToken         bool                   `json:"hasDeviceToken"`
	Tags                   []string               `json:"tags"`
	Host                   *LocalHostInfo         `json:"host,omitempty"`
	Docker                 *DockerInventory       `json:"docker,omitempty"`
	Ports                  []PortEntry            `json:"ports,omitempty"`
	HostServices           []HostServiceInfo      `json:"hostServices,omitempty"`
	Standby                *StandbyDeviceSnapshot `json:"standby,omitempty"`
	VNCAvailable           bool                   `json:"vncAvailable"`
	TTSAvailable           bool                   `json:"ttsAvailable"`
	AccessibilityTrusted   bool                   `json:"accessibilityTrusted"`
	ScreenRecordingTrusted bool                   `json:"screenRecordingTrusted"`
	ToolsCount             int                    `json:"toolsCount"`
}

type OverviewPayload struct {
	Alerts       []AlertItem            `json:"alerts"`
	Devices      []ManagedDevice        `json:"devices"`
	HubDeviceID  string                 `json:"hubDeviceId"`
	MacAgent     *MacAgentStatus        `json:"macAgent,omitempty"`
	Standby      *StandbyDeviceInfo     `json:"standby,omitempty"`
	Backup       *BackupOverviewSummary `json:"backup,omitempty"`
	LocalHost    *LocalHostInfo         `json:"localHost"`
	LocalDocker  DockerInventory        `json:"localDocker"`
	Remote       RemoteServerInfo       `json:"remote"`
	GitHub       GitHubSummary          `json:"github"`
	PrAutomation PrAutomationSummary    `json:"prAutomation"`
	Ports        []PortEntry            `json:"ports"`
	CollectedAt  string                 `json:"collectedAt"`
}
