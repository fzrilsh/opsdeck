package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/alerts"
	"opsdeck/internal/backup"
	"opsdeck/internal/config"
	"opsdeck/internal/db"
	"opsdeck/internal/devices"
	"opsdeck/internal/docker"
	"opsdeck/internal/domain"
	"opsdeck/internal/github"
	"opsdeck/internal/host"
	"opsdeck/internal/ports"
	"opsdeck/internal/prbot"
)

type BuiltinDeps struct {
	Config       config.ServerConfig
	Hub          *agenthub.Hub
	Devices      *devices.Store
	PGDB         *db.DB
	RemoteDocker *docker.Client
	GitHub       *github.Client
	PrBot        *prbot.Client
	Store        *Store
	Memory       *MemoryManager
	Media        *MediaStore
	Backup       *backup.Manager
}

type resolvedDevice struct {
	ID           string
	Name         string
	Kind         string
	OS           string
	Arch         string
	Transport    string
	Online       bool
	Enabled      bool
	Capabilities []string
	Tools        map[string]bool
	Snapshot     agenthub.Snapshot
	Standby      domain.StandbyDeviceInfo
}

func (d *resolvedDevice) hasCap(capName string) bool {
	if capName == "" {
		return true
	}
	for _, c := range d.Capabilities {
		if strings.EqualFold(strings.TrimSpace(c), capName) {
			return true
		}
	}
	return false
}

func (d *resolvedDevice) hasTool(name string) bool {
	return d.Tools != nil && d.Tools[name]
}

func hubDeviceIDFromDeps(deps BuiltinDeps) string {
	if id := devices.SanitizeDeviceID(deps.Config.HubDeviceID); id != "" {
		return id
	}
	if id := devices.SanitizeDeviceID(deps.Config.ServerAlias); id != "" {
		return id
	}
	return "neolite"
}

func inferDefaultCapsForDevice(d devices.Device, reg *agenthub.DeviceRegistration, snap agenthub.Snapshot) []string {
	capSet := make(map[string]bool)
	add := func(c string) {
		if strings.TrimSpace(c) != "" {
			capSet[c] = true
		}
	}
	for _, c := range d.Capabilities {
		add(c)
	}
	if d.Transport == devices.TransportLocal {
		add("telemetry")
		add("docker")
		add("hostServices")
		add("ports")
		add("shell")
		add("storage")
	} else {
		if reg != nil {
			for _, c := range reg.Capabilities {
				add(c)
			}
			for _, t := range reg.Tools {
				switch t.Name {
				case "run_shell", "mac_run_shell":
					add("shell")
				case "open_app_or_url", "mac_open_app_or_url":
					add("open_app")
				case "take_screenshot", "mac_take_screenshot":
					add("screenshot")
				case "get_storage_breakdown", "__mac_storage_breakdown":
					add("storage")
				case "desktop_observe_ui", "desktop_act", "desktop_list_windows", "desktop_observe_screen", "desktop_run_flow":
					add("desktopControl")
				}
			}
			if reg.AccessibilityTrusted {
				add("desktopControl")
			}
			if reg.VNCAvailable {
				add("vnc")
			}
			if reg.TTSAvailable {
				add("tts")
			}
		} else if len(d.Capabilities) == 0 {
			// Offline or legacy seeded device defaults so capability routing knows what it supports.
			osLow := strings.ToLower(strings.TrimSpace(d.OS))
			switch osLow {
			case "darwin":
				add("telemetry")
				add("docker")
				add("ports")
				add("shell")
				add("storage")
				add("open_app")
				add("screenshot")
				add("desktopControl")
			case "windows":
				add("telemetry")
				add("ports")
				add("shell")
				add("storage")
				add("open_app")
				add("screenshot")
			case "linux":
				add("telemetry")
				add("ports")
				add("shell")
				add("storage")
				add("hostServices")
			default:
				add("telemetry")
			}
		}
		if snap.Docker != nil && snap.Docker.Reachable {
			add("docker")
		}
		if capSet["open_app"] == false && (strings.EqualFold(d.OS, "darwin") || strings.EqualFold(d.OS, "windows")) {
			add("open_app")
		}
		if capSet["screenshot"] == false && (strings.EqualFold(d.OS, "darwin") || strings.EqualFold(d.OS, "windows")) {
			add("screenshot")
		}
		if capSet["storage"] == false && (strings.EqualFold(d.OS, "darwin") || strings.EqualFold(d.OS, "linux") || strings.EqualFold(d.OS, "windows")) {
			add("storage")
		}
	}

	out := make([]string, 0, len(capSet))
	for c := range capSet {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func collectKnownDevices(ctx context.Context, deps BuiltinDeps) []resolvedDevice {
	hubID := hubDeviceIDFromDeps(deps)
	hubLabel := strings.TrimSpace(deps.Config.HubDeviceLabel)
	if hubLabel == "" {
		hubLabel = hubID
	}

	var out []resolvedDevice
	seen := make(map[string]bool)

	addFromRecord := func(d devices.Device) {
		seen[d.ID] = true
		var reg *agenthub.DeviceRegistration
		var snap agenthub.Snapshot
		var standby domain.StandbyDeviceInfo
		online := d.Transport == devices.TransportLocal
		toolsMap := make(map[string]bool)

		if d.Transport != devices.TransportLocal && deps.Hub != nil {
			online = deps.Hub.DeviceStatus(d.ID).Connected
			reg = deps.Hub.GetDeviceRegistration(d.ID)
			snap = deps.Hub.GetDeviceSnapshot(d.ID)
			if d.Kind == devices.KindStandby {
				standby = deps.Hub.StandbyInfo(d.ID)
			}
			if reg != nil {
				if reg.OS != "" {
					d.OS = reg.OS
				}
				if reg.Arch != "" {
					d.Arch = reg.Arch
				}
				if reg.Kind != "" {
					d.Kind = reg.Kind
				}
				for _, t := range reg.Tools {
					toolsMap[t.Name] = true
				}
			}
		}

		caps := inferDefaultCapsForDevice(d, reg, snap)
		out = append(out, resolvedDevice{
			ID:           d.ID,
			Name:         d.Name,
			Kind:         d.Kind,
			OS:           d.OS,
			Arch:         d.Arch,
			Transport:    d.Transport,
			Online:       online,
			Enabled:      d.Enabled,
			Capabilities: caps,
			Tools:        toolsMap,
			Snapshot:     snap,
			Standby:      standby,
		})
	}

	if deps.Devices != nil {
		if list, err := deps.Devices.ListDevices(ctx); err == nil {
			for _, d := range list {
				addFromRecord(d)
			}
		}
	}

	if !seen[hubID] {
		addFromRecord(devices.Device{
			ID:           hubID,
			Name:         hubLabel,
			Kind:         devices.KindServer,
			OS:           "linux",
			Transport:    devices.TransportLocal,
			Enabled:      true,
			AlertOffline: true,
		})
	}

	if deps.Hub != nil {
		if !seen[agenthub.DefaultMacDeviceID] {
			st := deps.Hub.DeviceStatus(agenthub.DefaultMacDeviceID)
			if st.Connected || st.LastSeenAt != nil {
				addFromRecord(devices.Device{
					ID:        agenthub.DefaultMacDeviceID,
					Name:      "MacBook Pro",
					Kind:      devices.KindWorkstation,
					OS:        "darwin",
					Transport: devices.TransportWS,
					Enabled:   true,
				})
			}
		}
		if !seen[agenthub.DefaultStandbyDeviceID] {
			st := deps.Hub.StandbyInfo(agenthub.DefaultStandbyDeviceID)
			if st.Connected || st.LastSeenAt != nil || st.Snapshot != nil {
				addFromRecord(devices.Device{
					ID:        agenthub.DefaultStandbyDeviceID,
					Name:      "OPPO A58 Standby",
					Kind:      devices.KindStandby,
					OS:        "android",
					Arch:      "arm64",
					Transport: devices.TransportWS,
					Enabled:   true,
				})
			}
		}
		for _, cid := range deps.Hub.ListOnlineDevices() {
			if seen[cid] {
				continue
			}
			label := cid
			osName := ""
			kind := devices.KindWorkstation
			if reg := deps.Hub.GetDeviceRegistration(cid); reg != nil {
				if reg.Label != "" {
					label = reg.Label
				}
				osName = reg.OS
				if reg.Kind != "" {
					kind = reg.Kind
				}
			}
			addFromRecord(devices.Device{
				ID:        cid,
				Name:      label,
				Kind:      kind,
				OS:        osName,
				Transport: devices.TransportWS,
				Enabled:   true,
			})
		}
	}
	return out
}

func matchDeviceByQuery(devs []resolvedDevice, query, hubID string) *resolvedDevice {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	for i := range devs {
		if strings.EqualFold(devs[i].ID, q) {
			return &devs[i]
		}
	}
	for i := range devs {
		if strings.EqualFold(devs[i].Name, q) {
			return &devs[i]
		}
	}
	// Backwards-compatible aliases
	switch q {
	case "local", "mac", "macbook":
		for i := range devs {
			if devs[i].ID == agenthub.DefaultMacDeviceID {
				return &devs[i]
			}
		}
	case "server", "vps", "neolite":
		for i := range devs {
			if devs[i].ID == hubID || devs[i].Transport == devices.TransportLocal {
				return &devs[i]
			}
		}
	case "oppo", "standby", "hp", "hp-standby":
		for i := range devs {
			if devs[i].ID == agenthub.DefaultStandbyDeviceID || devs[i].Kind == devices.KindStandby {
				return &devs[i]
			}
		}
	}
	return nil
}

// resolveTargetDevice resolves a target device following:
// explicit device_id -> activeDeviceId (if capable) -> sole capable device -> sole online capable device -> prompt with availableDevices.
func resolveTargetDevice(ctx context.Context, deps BuiltinDeps, requestedID, capability string) (*resolvedDevice, string, error) {
	devs := collectKnownDevices(ctx, deps)
	hubID := hubDeviceIDFromDeps(deps)

	// 1. Explicit device_id
	if strings.TrimSpace(requestedID) != "" {
		dev := matchDeviceByQuery(devs, requestedID, hubID)
		if dev == nil {
			return nil, "", fmt.Errorf("Device %q is not registered.", requestedID)
		}
		if !dev.Enabled {
			return nil, "", fmt.Errorf("Device '%s' (%s) is disabled.", dev.Name, dev.ID)
		}
		if !dev.Online {
			return nil, "", fmt.Errorf("Device '%s' (%s) is currently offline.", dev.Name, dev.ID)
		}
		if capability != "" && !dev.hasCap(capability) {
			return nil, "", fmt.Errorf("Device '%s' (%s) does not support %s.", dev.Name, dev.ID, capability)
		}
		return dev, "", nil
	}

	// 2. Active device from UI context (if capable)
	if activeID := ActiveDeviceFromContext(ctx); activeID != "" {
		if dev := matchDeviceByQuery(devs, activeID, hubID); dev != nil && dev.Enabled && dev.hasCap(capability) {
			if !dev.Online {
				return nil, "", fmt.Errorf("Device '%s' (%s) is currently offline.", dev.Name, dev.ID)
			}
			return dev, "", nil
		}
	}

	// 3. Capable registered devices
	var capable []resolvedDevice
	for _, d := range devs {
		if d.Enabled && d.hasCap(capability) {
			capable = append(capable, d)
		}
	}
	if len(capable) == 0 {
		return nil, "", fmt.Errorf("No registered device supports %s.", capability)
	}
	if len(capable) == 1 {
		d := capable[0]
		if !d.Online {
			return nil, "", fmt.Errorf("Device '%s' (%s) is currently offline.", d.Name, d.ID)
		}
		return &d, "", nil
	}

	// 4. Prefer the sole online capable device when others are offline.
	var onlineCapable []resolvedDevice
	for _, d := range capable {
		if d.Online {
			onlineCapable = append(onlineCapable, d)
		}
	}
	if len(onlineCapable) == 1 {
		d := onlineCapable[0]
		return &d, "", nil
	}
	if len(onlineCapable) == 0 {
		names := make([]string, 0, len(capable))
		for _, d := range capable {
			names = append(names, fmt.Sprintf("%s (%s)", d.Name, d.ID))
		}
		return nil, "", fmt.Errorf("All devices supporting %s are currently offline (%s).", capability, strings.Join(names, ", "))
	}

	// 5. Multiple online capable devices exist: ask user which device
	avail := make([]map[string]any, 0, len(onlineCapable))
	for _, d := range onlineCapable {
		avail = append(avail, map[string]any{
			"id":     d.ID,
			"name":   d.Name,
			"os":     d.OS,
			"kind":   d.Kind,
			"online": d.Online,
		})
	}
	prompt := mustCompactJSON(map[string]any{
		"needsDeviceSelection": true,
		"message":              fmt.Sprintf("Multiple devices support %s. Ask the user which device to target or retry with device_id.", capability),
		"availableDevices":     avail,
	})
	return nil, prompt, nil
}

func extractDeviceArg(raw json.RawMessage) string {
	var p struct {
		DeviceID string `json:"device_id"`
		Device   string `json:"device"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	if strings.TrimSpace(p.DeviceID) != "" {
		return strings.TrimSpace(p.DeviceID)
	}
	return strings.TrimSpace(p.Device)
}

func forwardArgsWithSession(raw json.RawMessage, sessionID string) json.RawMessage {
	var m map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			m = make(map[string]any)
		}
	} else {
		m = make(map[string]any)
	}
	delete(m, "device_id")
	delete(m, "device")
	if sessionID != "" {
		if _, exists := m["session_id"]; !exists {
			m["session_id"] = sessionID
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

func RegisterBuiltinTools(reg *ToolRegistry, deps BuiltinDeps) {
	// 1. get_system_overview
	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_system_overview",
		Description: "Get live OpsDeck overview across all registered devices, local hub server, offsite backup status, PR Automation bot, GitHub, and active alerts.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
		hubID := hubDeviceIDFromDeps(deps)
		remote := host.CollectNeoliteLocal(ctx, deps.RemoteDocker, deps.Config.SSHHost, deps.Config.SSHPort)
		var pr domain.PrAutomationSummary
		if deps.PrBot != nil && deps.PrBot.IsEnabled() {
			pr = deps.PrBot.CollectSummary(ctx, false)
			pr.Enabled = true
		}
		var gh domain.GitHubSummary
		if deps.GitHub != nil {
			gh = deps.GitHub.Collect(ctx)
		}

		known := collectKnownDevices(ctx, deps)
		managed := make([]domain.ManagedDevice, 0, len(known))
		deviceSummaries := make([]map[string]any, 0, len(known))
		for _, kd := range known {
			devRec := devices.Device{
				ID:           kd.ID,
				Name:         kd.Name,
				Kind:         kd.Kind,
				OS:           kd.OS,
				Arch:         kd.Arch,
				Transport:    kd.Transport,
				Enabled:      kd.Enabled,
				Capabilities: kd.Capabilities,
			}
			var remPtr *domain.RemoteServerInfo
			if kd.Transport == devices.TransportLocal {
				remPtr = &remote
			}
			md := agenthub.BuildManagedDevice(devRec, deps.Hub, remPtr, false)
			managed = append(managed, md)
			entry := map[string]any{
				"id":           md.ID,
				"name":         md.Name,
				"kind":         md.Kind,
				"os":           md.OS,
				"online":       md.Online,
				"capabilities": md.Capabilities,
			}
			if md.Docker != nil {
				entry["dockerRunning"] = md.Docker.RunningCount
				entry["dockerTotal"] = md.Docker.TotalCount
			}
			deviceSummaries = append(deviceSummaries, entry)
		}

		var prArg *domain.PrAutomationSummary
		if pr.Enabled {
			prArg = &pr
		}
		al := alerts.ComputeForDevices(managed, prArg)
		var macStatus domain.MacAgentStatus
		var macSnap agenthub.Snapshot
		if deps.Hub != nil {
			macStatus = deps.Hub.Status()
			macSnap = deps.Hub.Snapshot()
		}

		return mustJSON(map[string]any{
			"hubDeviceId":   hubID,
			"devices":       deviceSummaries,
			"macConnected":  macStatus.Connected,
			"macHost":       macSnap.Host,
			"standby":       buildStandbyCompactSummary(deps),
			"offsiteBackup": buildBackupCompactSummary(ctx, deps.Backup),
			"prAutomation": map[string]any{
				"enabled":        pr.Enabled,
				"reachable":      pr.Reachable,
				"sessionExpired": pr.SessionExpired,
				"status":         pr.Status,
				"insights":       pr.Insights,
				"error":          pr.Error,
			},
			"github": map[string]any{
				"reachable":     gh.Reachable,
				"openPrCount":   len(gh.OpenPrs),
				"authoredPrs":   len(gh.AuthoredPrs),
				"reviewCount":   len(gh.ReviewRequests),
				"unreadNotif":   len(gh.Notifications),
				"workflowCount": len(gh.WorkflowRuns),
			},
			"alerts": al,
		}), nil
	})

	// 2. list_devices
	reg.RegisterBuiltin(ToolSpec{
		Name:        "list_devices",
		Description: "List all registered OpsDeck devices (servers, workstations, standby nodes) with online state, OS/arch, capabilities, host/storage summary, and registered tool count.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
		known := collectKnownDevices(ctx, deps)
		var remote *domain.RemoteServerInfo
		for _, k := range known {
			if k.Transport == devices.TransportLocal {
				r := host.CollectNeoliteLocal(ctx, deps.RemoteDocker, deps.Config.SSHHost, deps.Config.SSHPort)
				remote = &r
				break
			}
		}
		var remoteTools map[string][]agenthub.RemoteToolSpec
		if deps.Hub != nil {
			remoteTools = deps.Hub.ListDeviceTools()
		}

		items := make([]map[string]any, 0, len(known))
		for _, k := range known {
			entry := map[string]any{
				"id":           k.ID,
				"name":         k.Name,
				"label":        k.Name,
				"kind":         k.Kind,
				"os":           k.OS,
				"arch":         k.Arch,
				"transport":    k.Transport,
				"online":       k.Online,
				"enabled":      k.Enabled,
				"capabilities": k.Capabilities,
			}
			if k.Transport == devices.TransportLocal && remote != nil {
				entry["host"] = remote.Host
				entry["dockerCount"] = remote.Docker.TotalCount
				entry["offsiteBackup"] = buildBackupCompactSummary(ctx, deps.Backup)
			} else if k.Kind == devices.KindStandby {
				st := buildStandbyCompactSummary(deps)
				for sk, sv := range st {
					entry[sk] = sv
				}
				entry["remoteTools"] = len(remoteTools[k.ID])
			} else {
				entry["lastSeenAt"] = k.Snapshot.LastSeenAt
				entry["host"] = k.Snapshot.Host
				entry["remoteTools"] = len(remoteTools[k.ID])
				if k.Snapshot.Docker != nil {
					entry["dockerCount"] = k.Snapshot.Docker.TotalCount
				}
			}
			items = append(items, entry)
		}
		return mustJSON(items), nil
	})

	// 3. get_device_telemetry
	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_device_telemetry",
		Description: "Get detailed CPU, RAM, disk/storage, load, battery, services, and Docker summary for any registered device by device_id or friendly name.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Device ID or friendly name"},
				"device": {"type": "string", "description": "Alias for device_id"}
			}
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		reqID := extractDeviceArg(raw)
		devs := collectKnownDevices(ctx, deps)
		hubID := hubDeviceIDFromDeps(deps)
		var dev *resolvedDevice
		if reqID != "" {
			dev = matchDeviceByQuery(devs, reqID, hubID)
			if dev == nil {
				return "", fmt.Errorf("Device %q is not registered.", reqID)
			}
		} else if activeID := ActiveDeviceFromContext(ctx); activeID != "" {
			dev = matchDeviceByQuery(devs, activeID, hubID)
		} else if len(devs) == 1 {
			dev = &devs[0]
		} else {
			return "", errors.New("device_id is required; call list_devices to see registered devices")
		}

		if dev.Transport == devices.TransportLocal {
			remote := host.CollectNeoliteLocal(ctx, deps.RemoteDocker, deps.Config.SSHHost, deps.Config.SSHPort)
			return mustJSON(map[string]any{
				"deviceId":      dev.ID,
				"name":          dev.Name,
				"reachable":     remote.Reachable,
				"host":          agenthub.NormalizeRemoteToLocalHost(&remote),
				"error":         remote.Error,
				"hostServices":  remote.HostServices,
				"offsiteBackup": buildBackupCompactSummary(ctx, deps.Backup),
			}), nil
		}
		if dev.Kind == devices.KindStandby {
			out := buildStandbyDetailMap(deps)
			out["offsiteBackup"] = buildBackupCompactSummary(ctx, deps.Backup)
			return mustJSON(out), nil
		}
		return mustJSON(map[string]any{
			"deviceId":     dev.ID,
			"name":         dev.Name,
			"os":           dev.OS,
			"arch":         dev.Arch,
			"online":       dev.Online,
			"lastSeenAt":   dev.Snapshot.LastSeenAt,
			"host":         dev.Snapshot.Host,
			"hostServices": dev.Snapshot.HostServices,
		}), nil
	})

	// 4. list_containers
	reg.RegisterBuiltin(ToolSpec{
		Name:        "list_containers",
		Description: "List BOTH running and stopped/exited Docker containers with state, health, CPU%, RAM MB, and ports on a specific device_id or across 'all' online Docker devices.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Device ID/name, or 'all' (default 'all')"},
				"device": {"type": "string", "description": "Alias for device_id"},
				"query": {"type": "string", "description": "Optional substring filter matching container name, project, service, or image"},
				"state": {"type": "string", "description": "'all' (default), 'running', or 'stopped'"}
			}
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			DeviceID string `json:"device_id"`
			Device   string `json:"device"`
			Query    string `json:"query"`
			State    string `json:"state"`
		}
		_ = json.Unmarshal(raw, &p)
		reqDev := strings.TrimSpace(p.DeviceID)
		if reqDev == "" {
			reqDev = strings.TrimSpace(p.Device)
		}
		if strings.EqualFold(reqDev, "all") {
			reqDev = ""
		}

		res := map[string]any{}
		if reqDev != "" {
			dev, prompt, err := resolveTargetDevice(ctx, deps, reqDev, "docker")
			if err != nil {
				return "", err
			}
			if prompt != "" {
				return prompt, nil
			}
			if dev.Transport == devices.TransportLocal {
				if deps.RemoteDocker == nil {
					return "", errors.New("local docker client unavailable")
				}
				inv := deps.RemoteDocker.Collect(ctx, dev.ID)
				res[dev.ID] = compactDockerSummary(&inv, p.Query, p.State)
			} else {
				res[dev.ID] = compactDockerSummary(dev.Snapshot.Docker, p.Query, p.State)
			}
			return mustCompactJSON(res), nil
		}

		known := collectKnownDevices(ctx, deps)
		for _, d := range known {
			if !d.Enabled || !d.Online || !d.hasCap("docker") {
				continue
			}
			if d.Transport == devices.TransportLocal {
				if deps.RemoteDocker != nil {
					inv := deps.RemoteDocker.Collect(ctx, d.ID)
					res[d.ID] = compactDockerSummary(&inv, p.Query, p.State)
				}
			} else if d.Snapshot.Docker != nil {
				res[d.ID] = compactDockerSummary(d.Snapshot.Docker, p.Query, p.State)
			}
		}
		return mustCompactJSON(res), nil
	})

	// 5. get_container_logs
	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_container_logs",
		Description: "Read recent logs from a Docker container on any registered device.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Target device ID or friendly name"},
				"device": {"type": "string", "description": "Alias for device_id"},
				"name": {"type": "string", "description": "Container name"},
				"tail": {"type": "integer", "description": "Number of tail lines (default 80)"}
			},
			"required": ["name"]
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			DeviceID string `json:"device_id"`
			Device   string `json:"device"`
			Name     string `json:"name"`
			Tail     int    `json:"tail"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", err
		}
		if p.Tail <= 0 {
			p.Tail = 80
		}
		reqDev := strings.TrimSpace(p.DeviceID)
		if reqDev == "" {
			reqDev = strings.TrimSpace(p.Device)
		}
		dev, prompt, err := resolveTargetDevice(ctx, deps, reqDev, "docker")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		if dev.Transport == devices.TransportLocal {
			if deps.RemoteDocker == nil {
				return "", errors.New("local docker client unavailable")
			}
			return deps.RemoteDocker.Logs(ctx, p.Name, p.Tail)
		}
		data, err := deps.Hub.SendCommandToDevice(dev.ID, agenthub.CommandPayload{
			Kind: "docker_logs",
			Name: p.Name,
			Tail: p.Tail,
		}, 15*time.Second)
		if err != nil {
			return "", err
		}
		var out struct {
			Logs string `json:"logs"`
		}
		if err := json.Unmarshal(data, &out); err == nil && out.Logs != "" {
			return out.Logs, nil
		}
		return string(data), nil
	})

	// 6. manage_container & control_container (Safety-Gated)
	containerActionHandler := func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			DeviceID string `json:"device_id"`
			Device   string `json:"device"`
			Name     string `json:"name"`
			Action   string `json:"action"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", err
		}
		action := domain.ContainerAction(strings.ToLower(strings.TrimSpace(p.Action)))
		if action != domain.ActionStart && action != domain.ActionStop && action != domain.ActionRestart {
			return "", errors.New("action must be start, stop, or restart")
		}
		reqDev := strings.TrimSpace(p.DeviceID)
		if reqDev == "" {
			reqDev = strings.TrimSpace(p.Device)
		}
		dev, prompt, err := resolveTargetDevice(ctx, deps, reqDev, "docker")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		if dev.Transport == devices.TransportLocal {
			if deps.RemoteDocker == nil {
				return "", errors.New("local docker client unavailable")
			}
			if err := deps.RemoteDocker.Control(ctx, p.Name, action); err != nil {
				return "", err
			}
			return fmt.Sprintf("Container %s on %s %sed.", p.Name, dev.ID, action), nil
		}
		_, err = deps.Hub.SendCommandToDevice(dev.ID, agenthub.CommandPayload{
			Kind:   "docker_action",
			Name:   p.Name,
			Action: action,
		}, 25*time.Second)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Container %s on %s %sed.", p.Name, dev.ID, action), nil
	}

	reg.RegisterBuiltin(ToolSpec{
		Name:                 "manage_container",
		Description:          "Start, stop, or restart a Docker container on any registered device. Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Target device ID or friendly name"},
				"name": {"type": "string", "description": "Container name"},
				"action": {"type": "string", "description": "'start', 'stop', or 'restart'"}
			},
			"required": ["name", "action"]
		}`),
	}, containerActionHandler)

	reg.RegisterBuiltin(ToolSpec{
		Name:                 "control_container",
		Description:          "Start, stop, or restart a Docker container on a device (alias of manage_container). Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device": {"type": "string", "description": "Target device ID or name"},
				"device_id": {"type": "string", "description": "Target device ID or name"},
				"name": {"type": "string", "description": "Container name"},
				"action": {"type": "string", "description": "'start', 'stop', or 'restart'"}
			},
			"required": ["name", "action"]
		}`),
	}, containerActionHandler)

	// 7. run_shell (Unified Multi-Device, Safety-Gated)
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "run_shell",
		Description:          "Run a shell command on any online server or workstation (Linux/macOS/Windows). Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"},
				"command": {"type": "string", "description": "Shell command to execute"},
				"cwd": {"type": "string", "description": "Optional working directory path"},
				"shell": {"type": "string", "description": "Optional shell override (e.g. 'powershell' or 'cmd' on Windows)"}
			},
			"required": ["command"]
		}`),
	}, func(ctx context.Context, sessionID string, raw json.RawMessage) (string, error) {
		var p struct {
			DeviceID string `json:"device_id"`
			Device   string `json:"device"`
			Command  string `json:"command"`
			Cwd      string `json:"cwd"`
			Shell    string `json:"shell"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Command) == "" {
			return "", errors.New("command is required")
		}
		reqDev := strings.TrimSpace(p.DeviceID)
		if reqDev == "" {
			reqDev = strings.TrimSpace(p.Device)
		}
		dev, prompt, err := resolveTargetDevice(ctx, deps, reqDev, "shell")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		if dev.Transport == devices.TransportLocal {
			runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(runCtx, "/bin/sh", "-c", p.Command)
			if strings.TrimSpace(p.Cwd) != "" {
				cmd.Dir = strings.TrimSpace(p.Cwd)
			}
			out, err := cmd.CombinedOutput()
			text := strings.TrimSpace(string(out))
			if err != nil {
				if text != "" {
					return "", fmt.Errorf("%v: %s", err, text)
				}
				return "", err
			}
			if text == "" {
				return "(exit 0, no output)", nil
			}
			return text, nil
		}
		toolName := "run_shell"
		if !dev.hasTool("run_shell") && dev.hasTool("mac_run_shell") {
			toolName = "mac_run_shell"
		}
		return deps.Hub.CallToolOnDevice(ctx, dev.ID, toolName, forwardArgsWithSession(raw, sessionID))
	})

	// 8. open_app_or_url (Unified Multi-Device, Safety-Gated)
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "open_app_or_url",
		Description:          "Open an application, file/folder path, or URL on a macOS or Windows workstation. Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"},
				"target": {"type": "string", "description": "App name, URL, or file/folder path to open"},
				"wait_until_ready": {"type": "boolean", "description": "Wait for app window on macOS (default true)"},
				"wait_timeout_seconds": {"type": "integer", "description": "Max seconds (3-45, default 30) to wait"}
			},
			"required": ["target"]
		}`),
	}, func(ctx context.Context, sessionID string, raw json.RawMessage) (string, error) {
		dev, prompt, err := resolveTargetDevice(ctx, deps, extractDeviceArg(raw), "open_app")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		toolName := "open_app_or_url"
		if !dev.hasTool("open_app_or_url") && dev.hasTool("mac_open_app_or_url") {
			toolName = "mac_open_app_or_url"
		}
		return deps.Hub.CallToolOnDevice(ctx, dev.ID, toolName, forwardArgsWithSession(raw, sessionID))
	})

	// 9. take_screenshot (Unified Multi-Device)
	reg.RegisterBuiltin(ToolSpec{
		Name:        "take_screenshot",
		Description: "Capture the current screen on a macOS or Windows device as a JPEG attachment for chat display (only call when the user explicitly requests a screenshot).",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"},
				"wait_for_app": {"type": "string", "description": "Optional app name or bundle ID to wait for on macOS"},
				"wait_timeout_seconds": {"type": "integer", "description": "Max seconds (3-45, default 25) to wait"},
				"delay_seconds": {"type": "integer", "description": "Optional delay in seconds (0-30, default 0)"},
				"display": {"type": "integer", "description": "Optional display number (1-4, default 1)"},
				"caption": {"type": "string", "description": "Optional caption describing what was captured"}
			}
		}`),
	}, func(ctx context.Context, sessionID string, raw json.RawMessage) (string, error) {
		dev, prompt, err := resolveTargetDevice(ctx, deps, extractDeviceArg(raw), "screenshot")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		toolName := "take_screenshot"
		if !dev.hasTool("take_screenshot") && dev.hasTool("mac_take_screenshot") {
			toolName = "mac_take_screenshot"
		}
		return deps.Hub.CallToolOnDevice(ctx, dev.ID, toolName, forwardArgsWithSession(raw, sessionID))
	})

	// 10. Desktop Control Tools (Unified Multi-Device)
	desktopForwarder := func(toolName string) ToolExecFunc {
		return func(ctx context.Context, sessionID string, raw json.RawMessage) (string, error) {
			dev, prompt, err := resolveTargetDevice(ctx, deps, extractDeviceArg(raw), "desktopControl")
			if err != nil {
				return "", err
			}
			if prompt != "" {
				return prompt, nil
			}
			return deps.Hub.CallToolOnDevice(ctx, dev.ID, toolName, forwardArgsWithSession(raw, sessionID))
		}
	}

	reg.RegisterBuiltin(ToolSpec{
		Name:        "desktop_list_windows",
		Description: "List visible desktop windows and frontmost app on a desktopControl-capable device.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"}
			}
		}`),
	}, desktopForwarder("desktop_list_windows"))

	reg.RegisterBuiltin(ToolSpec{
		Name:        "desktop_observe_ui",
		Description: "Inspect the live accessibility UI tree of the frontmost app with short ref IDs (e1, e2, ...).",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"},
				"app": {"type": "string", "description": "Optional app name to focus"},
				"wait_for_app": {"type": "string", "description": "Optional app name to wait for"}
			}
		}`),
	}, desktopForwarder("desktop_observe_ui"))

	reg.RegisterBuiltin(ToolSpec{
		Name:        "desktop_act",
		Description: "Perform a desktop UI action (click, double_click, type, key, scroll, focus_window, wait) using element ref IDs or coordinates.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"},
				"action": {"type": "string", "description": "Action: click, double_click, right_click, type, key, scroll, focus_window, wait"},
				"ref": {"type": "string", "description": "Target element ref from desktop_observe_ui"},
				"app": {"type": "string", "description": "Optional app name"},
				"text": {"type": "string", "description": "Text to type"},
				"chord": {"type": "array", "items": {"type": "string"}, "description": "Key chord"},
				"direction": {"type": "string", "description": "Scroll direction"},
				"amount": {"type": "integer", "description": "Scroll amount"},
				"ms": {"type": "integer", "description": "Wait duration in ms"},
				"x": {"type": "number", "description": "Normalized X coordinate (0-1)"},
				"y": {"type": "number", "description": "Normalized Y coordinate (0-1)"},
				"clear_first": {"type": "boolean"}
			},
			"required": ["action"]
		}`),
	}, desktopForwarder("desktop_act"))

	reg.RegisterBuiltin(ToolSpec{
		Name:        "desktop_observe_screen",
		Description: "Capture the active window/screen for vision inspection when AX UI tree lacks elements (canvasLikely).",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"},
				"app": {"type": "string", "description": "Optional app name"}
			}
		}`),
	}, desktopForwarder("desktop_observe_screen"))

	reg.RegisterBuiltin(ToolSpec{
		Name:        "desktop_run_flow",
		Description: "Replay a saved parameterized desktop automation flow by flow_id and params.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"},
				"flow_id": {"type": "string", "description": "Saved flow ID"},
				"app": {"type": "string"},
				"params": {"type": "object"},
				"steps": {"type": "array", "items": {"type": "object"}},
				"start_index": {"type": "integer"}
			}
		}`),
	}, desktopForwarder("desktop_run_flow"))

	reg.RegisterBuiltin(ToolSpec{
		Name:        "desktop_abort",
		Description: "Abort any running desktop automation on a desktopControl-capable device.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"}
			}
		}`),
	}, desktopForwarder("desktop_abort"))

	// 11. list_host_services & get_host_service_logs
	reg.RegisterBuiltin(ToolSpec{
		Name:        "list_host_services",
		Description: "List non-Docker host services (tmux sessions, systemd units, daemons, cron jobs) running on the local hub or a Linux/Windows device.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name (defaults to local hub)"}
			}
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		reqDev := extractDeviceArg(raw)
		if reqDev == "" {
			remote := host.CollectNeoliteLocal(ctx, deps.RemoteDocker, deps.Config.SSHHost, deps.Config.SSHPort)
			return mustCompactJSON(remote.HostServices), nil
		}
		dev, prompt, err := resolveTargetDevice(ctx, deps, reqDev, "hostServices")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		if dev.Transport == devices.TransportLocal {
			remote := host.CollectNeoliteLocal(ctx, deps.RemoteDocker, deps.Config.SSHHost, deps.Config.SSHPort)
			return mustCompactJSON(remote.HostServices), nil
		}
		return mustCompactJSON(dev.Snapshot.HostServices), nil
	})

	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_host_service_logs",
		Description: "Read recent logs for a neolite non-Docker host service by id.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"id": {"type": "string", "description": "Host service ID from list_host_services"},
				"tail": {"type": "integer", "description": "Tail line count (default 80)"}
			},
			"required": ["id"]
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			ID   string `json:"id"`
			Tail int    `json:"tail"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", err
		}
		if p.Tail <= 0 {
			p.Tail = 80
		}
		return host.GetNeoliteHostServiceLogs(ctx, p.ID, p.Tail)
	})

	// 12. list_ports
	reg.RegisterBuiltin(ToolSpec{
		Name:        "list_ports",
		Description: "List exposed ports and conflicts for any registered device.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Target device ID or friendly name"},
				"device": {"type": "string", "description": "Alias for device_id"}
			}
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		reqDev := extractDeviceArg(raw)
		if reqDev == "" {
			reqDev = hubDeviceIDFromDeps(deps)
		}
		dev, prompt, err := resolveTargetDevice(ctx, deps, reqDev, "ports")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		if dev.Transport == devices.TransportLocal {
			remote := host.CollectNeoliteLocal(ctx, deps.RemoteDocker, deps.Config.SSHHost, deps.Config.SSHPort)
			return mustCompactJSON(ports.BuildServerRegistry(deps.Config.SSHPort, remote.Docker, remote.HostServices)), nil
		}
		if len(dev.Snapshot.Ports) > 0 {
			return mustCompactJSON(dev.Snapshot.Ports), nil
		}
		if dev.Snapshot.Docker != nil {
			return mustCompactJSON(ports.BuildRegistry(*dev.Snapshot.Docker)), nil
		}
		return "[]", nil
	})

	// 13. get_prbot_status & get_prbot_logs & control_prbot
	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_prbot_status",
		Description: "Get live status, live account balance, daily earnings, surfing stats, warnings, and account health of the PR Automation service (force-refreshes live insights).",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
		if deps.PrBot == nil || !deps.PrBot.IsEnabled() {
			return mustCompactJSON(map[string]any{"enabled": false, "message": "PR Automation integration is currently disabled."}), nil
		}
		return mustCompactJSON(compactPrBotSummary(deps.PrBot.CollectSummary(ctx, true))), nil
	})

	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_prbot_logs",
		Description: "Fetch recent PR Automation logs filtered by level or query.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"level": {"type": "string", "description": "ALL, INFO, WARN, or ERROR"},
				"query": {"type": "string", "description": "Optional text filter"},
				"limit": {"type": "integer", "description": "Max log lines (default 60)"}
			}
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		if deps.PrBot == nil || !deps.PrBot.IsEnabled() {
			return "", errors.New("PR Automation integration is disabled")
		}
		var p struct {
			Level string `json:"level"`
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Limit <= 0 {
			p.Limit = 60
		}
		out, err := deps.PrBot.GetLogs(ctx, p.Level, p.Query, p.Limit)
		if err != nil {
			return "", err
		}
		return string(out), nil
	})

	reg.RegisterBuiltin(ToolSpec{
		Name:                 "control_prbot",
		Description:          "Start, stop, or restart PR Automation bot or surf worker. Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"target": {"type": "string", "description": "'bot' or 'surf'"},
				"action": {"type": "string", "description": "'start', 'stop', or 'restart'"},
				"accountId": {"type": "string", "description": "Optional account ID"}
			},
			"required": ["target", "action"]
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		if deps.PrBot == nil || !deps.PrBot.IsEnabled() {
			return "", errors.New("PR Automation integration is disabled")
		}
		var p struct {
			Target    string `json:"target"`
			Action    string `json:"action"`
			AccountID string `json:"accountId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", err
		}
		if strings.ToLower(p.Target) == "surf" {
			out, err := deps.PrBot.ControlSurf(ctx, p.Action, p.AccountID)
			if err != nil {
				return "", err
			}
			return string(out), nil
		}
		out, err := deps.PrBot.ControlBot(ctx, p.Action, p.AccountID)
		if err != nil {
			return "", err
		}
		return string(out), nil
	})

	// 14. get_github_summary
	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_github_summary",
		Description: "Get open PRs, review requests, recent pushes, and unread GitHub notifications.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
		return mustJSON(deps.GitHub.Collect(ctx)), nil
	})

	// 15. neolite_run_shell (backwards-compatible alias for hub shell, Safety-Gated)
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "neolite_run_shell",
		Description:          "Run a shell command inside the local OpsDeck hub container/server environment. Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"command": {"type": "string", "description": "Shell command to execute via /bin/sh -c"}
			},
			"required": ["command"]
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Command) == "" {
			return "", errors.New("command is required")
		}
		runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(runCtx, "/bin/sh", "-c", p.Command)
		out, err := cmd.CombinedOutput()
		text := strings.TrimSpace(string(out))
		if err != nil {
			if text != "" {
				return "", fmt.Errorf("%v: %s", err, text)
			}
			return "", err
		}
		if text == "" {
			return "(exit 0, no output)", nil
		}
		return text, nil
	})

	// 16. Memory tools: query_knowledge & save_knowledge
	reg.RegisterBuiltin(ToolSpec{
		Name:        "query_knowledge",
		Description: "Search OpsDeck persistent knowledge & memory using hybrid FTS + semantic vector search.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"query": {"type": "string", "description": "Search query"},
				"limit": {"type": "integer", "description": "Max hits (default 3)"}
			},
			"required": ["query"]
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", err
		}
		if p.Limit <= 0 {
			p.Limit = 3
		}
		hits, err := deps.Memory.Search(ctx, p.Query, p.Limit)
		if err != nil {
			return "", err
		}
		return mustJSON(hits), nil
	})

	reg.RegisterBuiltin(ToolSpec{
		Name:        "save_knowledge",
		Description: "Save a durable preference, server architecture fact, or troubleshooting runbook into persistent memory.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"category": {"type": "string", "description": "'preference', 'architecture', 'runbook', or 'note'"},
				"title": {"type": "string", "description": "Short memorable title"},
				"content": {"type": "string", "description": "Fact or note to remember"}
			},
			"required": ["title", "content"]
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			Category string `json:"category"`
			Title    string `json:"title"`
			Content  string `json:"content"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", err
		}
		rec, err := deps.Memory.Save(ctx, p.Category, p.Title, p.Content, "agent")
		if err != nil {
			return "", err
		}
		return mustJSON(rec), nil
	})

	// 17. mac_save_attachment (multi-device aware)
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "mac_save_attachment",
		Description:          "Save a file uploaded by the user in chat onto a connected device filesystem (defaults to ~/Downloads). Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Optional target device ID or friendly name"},
				"attachment_id": {"type": "string", "description": "Attachment ID (e.g. 'att_...') from the uploaded file; omit to automatically use the most recently uploaded file in this conversation"},
				"destination_dir": {"type": "string", "description": "Target directory on device (default '~/Downloads')"},
				"filename": {"type": "string", "description": "Optional filename override; defaults to the original uploaded filename"},
				"overwrite": {"type": "boolean", "description": "Overwrite an existing file at the destination path instead of auto-numbering (default false)"}
			}
		}`),
	}, func(ctx context.Context, sessionID string, raw json.RawMessage) (string, error) {
		var p struct {
			DeviceID       string `json:"device_id"`
			AttachmentID   string `json:"attachment_id"`
			DestinationDir string `json:"destination_dir"`
			Filename       string `json:"filename"`
			Overwrite      bool   `json:"overwrite"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return "", err
			}
		}
		if deps.Media == nil {
			return "", errors.New("media store unavailable")
		}
		dev, prompt, err := resolveTargetDevice(ctx, deps, p.DeviceID, "storage")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		if dev.Transport == devices.TransportLocal {
			return "", errors.New("saving chat attachments directly onto the local hub server is not supported; specify a workstation device_id")
		}

		attID := strings.TrimSpace(p.AttachmentID)
		if attID == "" && deps.Store != nil && sessionID != "" {
			if msgs, err := deps.Store.ListMessages(sessionID, 16); err == nil {
				for i := len(msgs) - 1; i >= 0; i-- {
					if msgs[i].Role == "user" && len(msgs[i].Attachments) > 0 {
						attID = msgs[i].Attachments[len(msgs[i].Attachments)-1].ID
						break
					}
				}
			}
		}
		if attID == "" {
			return "", errors.New("no uploaded attachment found in this conversation; provide attachment_id")
		}

		data, meta, err := deps.Media.ReadWithMeta(attID)
		if err != nil {
			return "", fmt.Errorf("attachment %q not found: %w", attID, err)
		}
		filename := strings.TrimSpace(p.Filename)
		if filename == "" {
			filename = meta.Filename
		}
		destDir := strings.TrimSpace(p.DestinationDir)
		if destDir == "" {
			destDir = "~/Downloads"
		}

		payload, err := json.Marshal(map[string]any{
			"filename":        filename,
			"destination_dir": destDir,
			"data_base64":     base64.StdEncoding.EncodeToString(data),
			"overwrite":       p.Overwrite,
		})
		if err != nil {
			return "", err
		}
		return deps.Hub.CallToolOnDevice(ctx, dev.ID, "__mac_save_file", payload)
	})

	// 18. get_storage_breakdown (Read-Only, Multi-Device)
	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_storage_breakdown",
		Description: "Inspect detailed disk usage breakdown (volumes, Docker reclaimable space, package/app caches, logs, and top directories) for any registered device.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"device_id": {"type": "string", "description": "Target device ID or friendly name"},
				"device": {"type": "string", "description": "Alias for device_id"},
				"path": {"type": "string", "description": "Optional directory path to drill down into top largest subfolders/files"},
				"top_n": {"type": "integer", "description": "Number of top entries to return in drill-down mode (1-20, default 10)"}
			}
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			DeviceID string `json:"device_id"`
			Device   string `json:"device"`
			Path     string `json:"path"`
			TopN     int    `json:"top_n"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		reqDev := strings.TrimSpace(p.DeviceID)
		if reqDev == "" {
			reqDev = strings.TrimSpace(p.Device)
		}
		dev, prompt, err := resolveTargetDevice(ctx, deps, reqDev, "storage")
		if err != nil {
			return "", err
		}
		if prompt != "" {
			return prompt, nil
		}
		if dev.Transport == devices.TransportLocal {
			return collectNeoliteStorageBreakdown(ctx, deps, p.Path, p.TopN)
		}
		payload, err := json.Marshal(map[string]any{
			"path":  strings.TrimSpace(p.Path),
			"top_n": p.TopN,
		})
		if err != nil {
			return "", err
		}
		toolName := "get_storage_breakdown"
		if !dev.hasTool("get_storage_breakdown") && dev.hasTool("__mac_storage_breakdown") {
			toolName = "__mac_storage_breakdown"
		}
		return deps.Hub.CallToolOnDevice(ctx, dev.ID, toolName, payload)
	})

	registerBackupAndStandbyTools(reg, deps)
}

func mustJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}

func mustCompactJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

type compactContainerEntry struct {
	Name    string   `json:"name"`
	Project string   `json:"project,omitempty"`
	State   string   `json:"state"`
	Status  string   `json:"status,omitempty"`
	Health  string   `json:"health,omitempty"`
	CPUPct  *float64 `json:"cpuPct,omitempty"`
	MemMB   *float64 `json:"memMB,omitempty"`
	Ports   []string `json:"ports,omitempty"`
}

type compactDockerOutput struct {
	Reachable    bool                    `json:"reachable"`
	RunningCount int                     `json:"runningCount"`
	StoppedCount int                     `json:"stoppedCount"`
	TotalCount   int                     `json:"totalCount"`
	MatchedCount int                     `json:"matchedCount"`
	Error        *string                 `json:"error,omitempty"`
	Containers   []compactContainerEntry `json:"containers"`
}

func compactDockerSummary(inv *domain.DockerInventory, query, stateFilter string) compactDockerOutput {
	if inv == nil {
		return compactDockerOutput{Containers: make([]compactContainerEntry, 0)}
	}
	q := strings.ToLower(strings.TrimSpace(query))
	sf := strings.ToLower(strings.TrimSpace(stateFilter))
	if sf == "" {
		sf = "all"
	}

	out := compactDockerOutput{
		Reachable:    inv.Reachable,
		RunningCount: inv.RunningCount,
		StoppedCount: inv.TotalCount - inv.RunningCount,
		TotalCount:   inv.TotalCount,
		Error:        inv.Error,
		Containers:   make([]compactContainerEntry, 0, len(inv.Containers)),
	}
	if out.StoppedCount < 0 {
		out.StoppedCount = 0
	}

	for _, c := range inv.Containers {
		isRunning := strings.EqualFold(c.State, "running")
		if sf == "running" && !isRunning {
			continue
		}
		if (sf == "stopped" || sf == "exited" || sf == "offline") && isRunning {
			continue
		}
		if q != "" {
			haystack := strings.ToLower(c.Name + " " + c.Project + " " + c.Service + " " + c.Image)
			if !strings.Contains(haystack, q) {
				continue
			}
		}

		entry := compactContainerEntry{
			Name:    c.Name,
			Project: c.Project,
			State:   c.State,
			Status:  c.Status,
			CPUPct:  c.CPUPercent,
		}
		if c.Health != nil {
			entry.Health = *c.Health
		}
		if c.MemUsageBytes != nil {
			mb := float64(int(*c.MemUsageBytes*10/(1024*1024))) / 10.0
			entry.MemMB = &mb
		}
		if len(c.Ports) > 0 {
			seen := make(map[string]struct{}, len(c.Ports))
			for _, p := range c.Ports {
				var s string
				if p.HostPort > 0 {
					s = fmt.Sprintf("%d->%d/%s", p.HostPort, p.ContainerPort, p.Protocol)
				} else {
					s = fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol)
				}
				if _, ok := seen[s]; !ok {
					seen[s] = struct{}{}
					entry.Ports = append(entry.Ports, s)
				}
			}
		}
		out.Containers = append(out.Containers, entry)
	}
	out.MatchedCount = len(out.Containers)
	return out
}

func pickKeys(src map[string]any, keys ...string) map[string]any {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := src[k]; ok && v != nil {
			dst[k] = v
		}
	}
	return dst
}

func compactPrBotSummary(s domain.PrAutomationSummary) map[string]any {
	out := map[string]any{
		"reachable":      s.Reachable,
		"sessionExpired": s.SessionExpired,
		"error":          s.Error,
		"collectedAt":    s.CollectedAt,
		"baseUrl":        s.BaseURL,
	}

	if len(s.Insights) > 0 {
		var ins map[string]any
		if json.Unmarshal(s.Insights, &ins) == nil && ins != nil {
			if v, ok := ins["cached"]; ok {
				out["insightsCached"] = v
			}
			if v, ok := ins["fetchedAt"]; ok {
				out["insightsFetchedAt"] = v
			}
			if v, ok := ins["summary"]; ok && v != nil {
				out["insightsSummary"] = v
			}
			if acctsRaw, ok := ins["accounts"].(map[string]any); ok && len(acctsRaw) > 0 {
				ids := make([]string, 0, len(acctsRaw))
				for id := range acctsRaw {
					ids = append(ids, id)
				}
				sort.Strings(ids)
				accounts := make([]map[string]any, 0, len(ids))
				for _, id := range ids {
					accMap, _ := acctsRaw[id].(map[string]any)
					if accMap == nil {
						continue
					}
					entry := map[string]any{"id": id}
					if pr, ok := accMap["pr"].(map[string]any); ok && pr != nil {
						for k, v := range pickKeys(pr, "balance", "today", "paid", "streak", "withdraw", "fetchedAt") {
							entry[k] = v
						}
						if v, ok := pr["ok"]; ok {
							entry["prOk"] = v
						}
						if v, ok := pr["error"]; ok && v != nil {
							entry["prError"] = v
						}
						if board, ok := pr["board"].(map[string]any); ok && board["me"] != nil {
							entry["boardMe"] = board["me"]
						}
						if days, ok := pr["days"].([]any); ok && len(days) > 0 {
							start := len(days) - 3
							if start < 0 {
								start = 0
							}
							entry["recentDays"] = days[start:]
						}
					}
					if kernel, ok := accMap["kernel"].(map[string]any); ok && kernel != nil {
						entry["kernelStatus"] = pickKeys(kernel, "status", "running", "error")
					}
					accounts = append(accounts, entry)
				}
				out["accounts"] = accounts
			}
		}
	}

	if len(s.Status) > 0 {
		var st map[string]any
		if json.Unmarshal(s.Status, &st) == nil && st != nil {
			if bot, ok := st["bot"].(map[string]any); ok && bot != nil {
				out["bot"] = pickKeys(bot, "running", "uptimeMs", "restarts", "manualStop", "lastError", "accountMode")
				if botAccts, ok := bot["accounts"].([]any); ok && len(botAccts) > 0 {
					compactAccts := make([]map[string]any, 0, len(botAccts))
					for _, raw := range botAccts {
						if m, ok := raw.(map[string]any); ok && m != nil {
							compactAccts = append(compactAccts, pickKeys(m, "id", "name", "running", "loggedOut", "igIssue", "analytics"))
						}
					}
					out["botAccounts"] = compactAccts
				}
			}
			if surf, ok := st["surfing"].(map[string]any); ok && surf != nil {
				out["surfing"] = pickKeys(surf, "enabled", "running", "activeCount", "sessionVisits", "sessionEarned", "heldVisits", "heldSum", "captchaWaiting", "lastError")
			}
		}
	}

	if len(s.Version) > 0 {
		var ver map[string]any
		if json.Unmarshal(s.Version, &ver) == nil && ver != nil {
			if c := pickKeys(ver, "currentVersion", "latestVersion", "updateAvailable"); len(c) > 0 {
				out["version"] = c
			}
		}
	}

	if len(s.RecentLogs) > 0 {
		start := len(s.RecentLogs) - 5
		if start < 0 {
			start = 0
		}
		compactLogs := make([]map[string]any, 0, len(s.RecentLogs)-start)
		for _, entry := range s.RecentLogs[start:] {
			compactLogs = append(compactLogs, map[string]any{
				"level":   entry.Level,
				"account": entry.Account,
				"message": truncateText(entry.Message, 140),
			})
		}
		out["recentLogs"] = compactLogs
	}

	return out
}
