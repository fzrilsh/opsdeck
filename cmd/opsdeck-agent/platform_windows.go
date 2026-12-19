//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/domain"
)

var (
	modKernel32Stats         = windows.NewLazySystemDLL("kernel32.dll")
	procGetSystemTimes       = modKernel32Stats.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = modKernel32Stats.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64       = modKernel32Stats.NewProc("GetTickCount64")
	procGetVolumeInfoW       = modKernel32Stats.NewProc("GetVolumeInformationW")
)

type winMemoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

type winCPUTimes struct {
	idle   uint64
	kernel uint64
	user   uint64
}

var winCPUState struct {
	mu      sync.Mutex
	hasPrev bool
	prev    winCPUTimes
}

func filetimeToUint64(ft windows.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func readWinSystemTimes() (winCPUTimes, bool) {
	var idle, kernel, user windows.Filetime
	r1, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r1 == 0 {
		return winCPUTimes{}, false
	}
	return winCPUTimes{
		idle:   filetimeToUint64(idle),
		kernel: filetimeToUint64(kernel),
		user:   filetimeToUint64(user),
	}, true
}

func readWinCPUUsage() (usagePct, userPct, sysPct *float64) {
	winCPUState.mu.Lock()
	defer winCPUState.mu.Unlock()

	cur, ok := readWinSystemTimes()
	if !ok {
		return nil, nil, nil
	}
	if !winCPUState.hasPrev {
		winCPUState.prev = cur
		winCPUState.hasPrev = true
		time.Sleep(250 * time.Millisecond)
		if next, ok2 := readWinSystemTimes(); ok2 {
			cur = next
		}
	}
	prev := winCPUState.prev
	winCPUState.prev = cur

	if cur.kernel < prev.kernel || cur.user < prev.user || cur.idle < prev.idle {
		return nil, nil, nil
	}
	dIdle := cur.idle - prev.idle
	dKernel := cur.kernel - prev.kernel // Note: kernel time includes idle time in Win32 GetSystemTimes.
	dUser := cur.user - prev.user
	dTot := dKernel + dUser
	if dTot == 0 {
		return nil, nil, nil
	}
	var dSys uint64
	if dKernel > dIdle {
		dSys = dKernel - dIdle
	}
	dBusy := dSys + dUser

	round1 := func(v float64) float64 {
		r := math.Round(v*10) / 10
		if r < 0 {
			return 0
		}
		if r > 100 {
			return 100
		}
		return r
	}
	u := round1((float64(dBusy) / float64(dTot)) * 100)
	usr := round1((float64(dUser) / float64(dTot)) * 100)
	sys := round1((float64(dSys) / float64(dTot)) * 100)
	return &u, &usr, &sys
}

func readWinMemory() (totalBytes, usedBytes uint64, usedPct float64) {
	var mem winMemoryStatusEx
	mem.Length = uint32(unsafe.Sizeof(mem))
	r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&mem)))
	if r1 == 0 || mem.TotalPhys == 0 {
		return 0, 0, 0
	}
	totalBytes = mem.TotalPhys
	if mem.TotalPhys > mem.AvailPhys {
		usedBytes = mem.TotalPhys - mem.AvailPhys
	}
	usedPct = math.Round((float64(usedBytes)/float64(totalBytes))*1000) / 10
	return totalBytes, usedBytes, usedPct
}

func readWinUptimeSeconds() float64 {
	r0, _, _ := procGetTickCount64.Call()
	return float64(uint64(r0)) / 1000.0
}

func readWinVolumeLabel(root string) string {
	rootPtr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return ""
	}
	var nameBuf [261]uint16
	r1, _, _ := procGetVolumeInfoW.Call(
		uintptr(unsafe.Pointer(rootPtr)),
		uintptr(unsafe.Pointer(&nameBuf[0])),
		uintptr(len(nameBuf)),
		0, 0, 0, 0, 0,
	)
	if r1 == 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(nameBuf[:]))
}

func collectWinDisks() []domain.DiskInfo {
	buf := make([]uint16, 512)
	n, err := windows.GetLogicalDriveStrings(uint32(len(buf)), &buf[0])
	if err != nil || n == 0 {
		return nil
	}
	if int(n) > len(buf) {
		buf = make([]uint16, n+1)
		n, err = windows.GetLogicalDriveStrings(uint32(len(buf)), &buf[0])
		if err != nil || n == 0 {
			return nil
		}
	}

	var drives []string
	start := 0
	for i := 0; i < int(n); i++ {
		if buf[i] == 0 {
			if i > start {
				drives = append(drives, windows.UTF16ToString(buf[start:i]))
			}
			start = i + 1
		}
	}

	disks := make([]domain.DiskInfo, 0, len(drives))
	for _, root := range drives {
		rootPtr, perr := windows.UTF16PtrFromString(root)
		if perr != nil {
			continue
		}
		dt := windows.GetDriveType(rootPtr)
		if dt != windows.DRIVE_FIXED && dt != windows.DRIVE_REMOVABLE {
			continue
		}
		var freeAvail, totalBytes, totalFree uint64
		if gerr := windows.GetDiskFreeSpaceEx(rootPtr, &freeAvail, &totalBytes, &totalFree); gerr != nil || totalBytes == 0 {
			continue
		}
		var usedBytes uint64
		if totalBytes > totalFree {
			usedBytes = totalBytes - totalFree
		}
		usedPct := math.Round((float64(usedBytes)/float64(totalBytes))*1000) / 10
		driveLetter := strings.TrimSuffix(root, `\`)
		volName := readWinVolumeLabel(root)
		label := fmt.Sprintf("Drive (%s)", driveLetter)
		if volName != "" {
			label = fmt.Sprintf("%s (%s)", volName, driveLetter)
		} else if dt == windows.DRIVE_REMOVABLE {
			label = fmt.Sprintf("Removable (%s)", driveLetter)
		}
		disks = append(disks, domain.DiskInfo{
			Mount:          root,
			Label:          label,
			TotalBytes:     totalBytes,
			UsedBytes:      usedBytes,
			AvailableBytes: freeAvail,
			UsedPercent:    usedPct,
		})
	}
	return disks
}

func readWinHardwareDetails() (osVersion, chip, model string) {
	v := windows.RtlGetVersion()
	if v != nil {
		name := fmt.Sprintf("Windows %d.%d", v.MajorVersion, v.MinorVersion)
		if v.MajorVersion == 10 && v.BuildNumber >= 22000 {
			name = "Windows 11"
		} else if v.MajorVersion == 10 {
			name = "Windows 10"
		}
		osVersion = fmt.Sprintf("%s (Build %d)", name, v.BuildNumber)
	} else {
		osVersion = "Windows"
	}

	chip = strings.TrimSpace(os.Getenv("PROCESSOR_IDENTIFIER"))
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE); err == nil {
		if val, _, rerr := k.GetStringValue("ProcessorNameString"); rerr == nil && strings.TrimSpace(val) != "" {
			chip = strings.TrimSpace(val)
		}
		_ = k.Close()
	}
	if chip == "" {
		chip = runtime.GOARCH
	}

	model = "Windows PC"
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE); err == nil {
		if val, _, rerr := k.GetStringValue("SystemProductName"); rerr == nil && strings.TrimSpace(val) != "" {
			model = strings.TrimSpace(val)
		}
		_ = k.Close()
	}
	return osVersion, chip, model
}

func readWinNetwork(ctx context.Context, tailscaleBin string) domain.LocalNetworkInfo {
	var lanIP, fallbackIP *string
	if ifaces, err := net.Interfaces(); err == nil {
		for _, ifc := range ifaces {
			if (ifc.Flags&net.FlagUp) == 0 || (ifc.Flags&net.FlagLoopback) != 0 {
				continue
			}
			lowName := strings.ToLower(ifc.Name)
			isVirtual := strings.Contains(lowName, "vethernet") || strings.Contains(lowName, "wsl") ||
				strings.Contains(lowName, "tailscale") || strings.Contains(lowName, "loopback") ||
				strings.Contains(lowName, "vmware") || strings.Contains(lowName, "virtualbox")
			addrs, _ := ifc.Addrs()
			for _, a := range addrs {
				if ipNet, ok := a.(*net.IPNet); ok && !ipNet.IP.IsLoopback() {
					if v4 := ipNet.IP.To4(); v4 != nil {
						s := v4.String()
						if !isVirtual && lanIP == nil {
							lanIP = &s
						} else if fallbackIP == nil {
							fallbackIP = &s
						}
					}
				}
			}
		}
	}
	if lanIP == nil {
		lanIP = fallbackIP
	}

	tsState := "Stopped"
	var tsIP, tsDNS *string
	tsPath := ""
	for _, cand := range []string{tailscaleBin, "tailscale.exe", `C:\Program Files\Tailscale\tailscale.exe`} {
		if cand == "" {
			continue
		}
		if p, err := exec.LookPath(cand); err == nil {
			tsPath = p
			break
		}
		if _, err := os.Stat(cand); err == nil {
			tsPath = cand
			break
		}
	}
	if tsPath != "" {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		out, err := exec.CommandContext(cctx, tsPath, "status", "--json").CombinedOutput()
		cancel()
		if err == nil {
			var parsed struct {
				BackendState string   `json:"BackendState"`
				TailscaleIPs []string `json:"TailscaleIPs"`
				Self         *struct {
					DNSName string `json:"DNSName"`
				} `json:"Self"`
			}
			if json.Unmarshal(out, &parsed) == nil {
				if parsed.BackendState != "" {
					tsState = parsed.BackendState
				}
				if tsState == "Running" {
					for _, ip := range parsed.TailscaleIPs {
						if strings.Contains(ip, ".") {
							v := ip
							tsIP = &v
							break
						}
					}
				}
				if parsed.Self != nil && parsed.Self.DNSName != "" {
					dns := strings.TrimSuffix(parsed.Self.DNSName, ".")
					tsDNS = &dns
				}
			}
		}
	}

	return domain.LocalNetworkInfo{
		LanIP:            lanIP,
		TailscaleIP:      tsIP,
		TailscaleDNSName: tsDNS,
		TailscaleState:   tsState,
	}
}

func findWinDockerBin() string {
	for _, cand := range []string{
		"docker.exe",
		"docker",
		`C:\Program Files\Docker\Docker\resources\bin\docker.exe`,
	} {
		if p, err := exec.LookPath(cand); err == nil {
			return p
		}
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

func parseDockerCLIPorts(raw string) []domain.PortBindingInfo {
	var out []domain.PortBindingInfo
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if !strings.Contains(item, "->") {
			continue
		}
		halves := strings.SplitN(item, "->", 2)
		hostPart := strings.TrimSpace(halves[0])
		contPart := strings.TrimSpace(halves[1])
		proto := "tcp"
		if idx := strings.IndexByte(contPart, '/'); idx > 0 {
			proto = contPart[idx+1:]
			contPart = contPart[:idx]
		}
		cPort, _ := strconv.Atoi(contPart)
		idx := strings.LastIndexByte(hostPart, ':')
		if idx < 0 {
			continue
		}
		hIP := strings.Trim(hostPart[:idx], "[]")
		if hIP == "" {
			hIP = "0.0.0.0"
		}
		hPort, err := strconv.Atoi(hostPart[idx+1:])
		if err != nil || hPort <= 0 {
			continue
		}
		out = append(out, domain.PortBindingInfo{
			HostIP:        hIP,
			HostPort:      hPort,
			ContainerPort: cPort,
			Protocol:      proto,
		})
	}
	return out
}

func collectWinDocker(ctx context.Context, deviceID string) domain.DockerInventory {
	inv := domain.DockerInventory{
		Target:      deviceID,
		Containers:  []domain.DockerContainerInfo{},
		CollectedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	bin := findWinDockerBin()
	if bin == "" {
		msg := "Docker CLI not installed"
		inv.Error = &msg
		return inv
	}

	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "ps", "-a", "--format", "{{json .}}").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		inv.Error = &msg
		return inv
	}

	inv.Reachable = true
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row struct {
			ID     string `json:"ID"`
			Names  string `json:"Names"`
			Image  string `json:"Image"`
			State  string `json:"State"`
			Status string `json:"Status"`
			Ports  string `json:"Ports"`
			Labels string `json:"Labels"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		name := strings.TrimSpace(strings.Split(row.Names, ",")[0])
		state := strings.ToLower(strings.TrimSpace(row.State))
		if state == "running" {
			inv.RunningCount++
		}
		project, service := "standalone", name
		for _, kv := range strings.Split(row.Labels, ",") {
			if strings.HasPrefix(kv, "com.docker.compose.project=") {
				project = strings.TrimPrefix(kv, "com.docker.compose.project=")
			} else if strings.HasPrefix(kv, "com.docker.compose.service=") {
				service = strings.TrimPrefix(kv, "com.docker.compose.service=")
			}
		}
		inv.Containers = append(inv.Containers, domain.DockerContainerInfo{
			ID:            row.ID,
			Name:          name,
			Project:       project,
			Service:       service,
			Image:         row.Image,
			State:         state,
			Status:        row.Status,
			RestartPolicy: "no",
			Ports:         parseDockerCLIPorts(row.Ports),
		})
	}
	inv.TotalCount = len(inv.Containers)
	return inv
}

func collectWinListeningPorts(ctx context.Context, dockerInv domain.DockerInventory) []domain.PortEntry {
	seen := make(map[int]bool)
	entries := make([]domain.PortEntry, 0, 16)

	for _, c := range dockerInv.Containers {
		for _, p := range c.Ports {
			if p.HostPort <= 0 || seen[p.HostPort] {
				continue
			}
			seen[p.HostPort] = true
			status := "stopped"
			if c.State == "running" {
				status = "running"
			}
			cName := c.Name
			entries = append(entries, domain.PortEntry{
				Port:          p.HostPort,
				Protocol:      p.Protocol,
				Project:       c.Project,
				Service:       c.Service,
				ContainerName: &cName,
				BindAddress:   p.HostIP,
				AutoStart:     "no",
				Status:        status,
				OpenableHttp:  p.Protocol == "tcp" && p.ContainerPort != 5432 && p.ContainerPort != 3306,
				Path:          "/",
				Note:          fmt.Sprintf("Docker container %s (%d/%s)", c.Name, p.ContainerPort, p.Protocol),
			})
		}
	}

	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "netstat.exe", "-ano", "-p", "tcp").CombinedOutput()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 5 || !strings.EqualFold(fields[0], "TCP") || !strings.EqualFold(fields[3], "LISTENING") {
				continue
			}
			idx := strings.LastIndexByte(fields[1], ':')
			if idx < 0 {
				continue
			}
			bindAddr := strings.Trim(fields[1][:idx], "[]")
			port, perr := strconv.Atoi(fields[1][idx+1:])
			if perr != nil || port <= 0 || seen[port] {
				continue
			}
			seen[port] = true
			svc := fmt.Sprintf("pid-%s", fields[4])
			if port == 5900 {
				svc = "vnc"
			} else if port == 3389 {
				svc = "rdp"
			} else if port == 22 {
				svc = "sshd"
			}
			entries = append(entries, domain.PortEntry{
				Port:         port,
				Protocol:     "tcp",
				Project:      "host",
				Service:      svc,
				BindAddress:  bindAddr,
				AutoStart:    "native",
				Status:       "running",
				OpenableHttp: port == 80 || port == 443 || (port >= 3000 && port <= 9999 && port != 5900 && port != 3389),
				Path:         "/",
				Note:         fmt.Sprintf("Listening TCP socket (PID %s)", fields[4]),
			})
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Port < entries[j].Port
	})
	return entries
}

func collectWinServices(ctx context.Context) []domain.HostServiceInfo {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "sc.exe", "query", "type=", "service", "state=", "active").CombinedOutput()
	if err != nil {
		return nil
	}
	var services []domain.HostServiceInfo
	var curName, curDisplay string
	flush := func() {
		if curName != "" {
			services = append(services, domain.HostServiceInfo{
				ID:      "win:" + curName,
				Name:    curName,
				Kind:    "windows-service",
				Status:  "running",
				Command: curName,
				Detail:  curDisplay,
			})
		}
		curName = ""
		curDisplay = ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "SERVICE_NAME:") {
			flush()
			curName = strings.TrimSpace(strings.TrimPrefix(trimmed, "SERVICE_NAME:"))
		} else if strings.HasPrefix(trimmed, "DISPLAY_NAME:") {
			curDisplay = strings.TrimSpace(strings.TrimPrefix(trimmed, "DISPLAY_NAME:"))
		}
	}
	flush()
	if len(services) > 60 {
		services = services[:60]
	}
	return services
}

func collectPlatformTelemetry(ctx context.Context, a *agentClient) (domain.LocalHostInfo, domain.DockerInventory, []domain.PortEntry, []domain.HostServiceInfo) {
	var (
		cpuUsage, cpuUser, cpuSys *float64
		totalMem, usedMem         uint64
		memPct                    float64
		disks                     []domain.DiskInfo
		netInfo                   domain.LocalNetworkInfo
		dockerInv                 domain.DockerInventory
		services                  []domain.HostServiceInfo
	)

	var wg sync.WaitGroup
	wg.Add(5)
	go func() { defer wg.Done(); cpuUsage, cpuUser, cpuSys = readWinCPUUsage() }()
	go func() { defer wg.Done(); totalMem, usedMem, memPct = readWinMemory() }()
	go func() { defer wg.Done(); disks = collectWinDisks() }()
	go func() { defer wg.Done(); netInfo = readWinNetwork(ctx, a.cfg.TailscaleBin) }()
	go func() {
		defer wg.Done()
		dockerInv = collectWinDocker(ctx, a.rtCfg.DeviceID)
		services = collectWinServices(ctx)
	}()
	wg.Wait()

	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = a.rtCfg.DeviceID
	}
	osVer, chip, model := readWinHardwareDetails()
	portList := collectWinListeningPorts(ctx, dockerInv)

	hostInfo := domain.LocalHostInfo{
		Hostname:          hostname,
		Model:             model,
		Chip:              chip,
		OSVersion:         osVer,
		UptimeSeconds:     readWinUptimeSeconds(),
		CPUCores:          runtime.NumCPU(),
		CPUUsagePercent:   cpuUsage,
		CPUUserPercent:    cpuUser,
		CPUSystemPercent:  cpuSys,
		MemoryTotalBytes:  totalMem,
		MemoryUsedBytes:   usedMem,
		MemoryUsedPercent: memPct,
		Disks:             disks,
		Battery:           domain.BatteryInfo{Present: false, State: "AC", PowerSource: "AC Power"},
		Network:           netInfo,
		CollectedAt:       time.Now().UTC().Format(time.RFC3339Nano),
	}
	return hostInfo, dockerInv, portList, services
}

func platformCapabilities(_ *agentClient, _ bool, vncReady bool) []string {
	caps := []string{"telemetry", "ports", "terminal", "shell", "hostServices"}
	if findWinDockerBin() != "" {
		caps = append(caps, "docker")
	}
	if vncReady {
		caps = append(caps, "vnc")
	}
	return caps
}

func handlePlatformDockerCommand(ctx context.Context, _ *agentClient, kind, name string, action domain.ContainerAction, tail int) (any, error) {
	bin := findWinDockerBin()
	if bin == "" {
		return nil, errors.New("docker CLI not installed on Windows host")
	}
	switch kind {
	case "docker_action":
		cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		out, err := exec.CommandContext(cctx, bin, string(action), name).CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return map[string]bool{"ok": true}, nil
	case "docker_logs":
		if tail <= 0 {
			tail = 120
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		out, err := exec.CommandContext(cctx, bin, "logs", "--tail", strconv.Itoa(tail), name).CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return map[string]string{"logs": string(out)}, nil
	default:
		return nil, nil
	}
}

func platformToolSpecs(_ *localToolRunner) []agenthub.RemoteToolSpec {
	return []agenthub.RemoteToolSpec{
		{
			Name:                 "run_shell",
			Description:          "Run a PowerShell or cmd command on this Windows device. Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"command": {"type": "string", "description": "Command to execute in PowerShell (default) or cmd"},
					"cwd": {"type": "string", "description": "Optional working directory path"},
					"shell": {"type": "string", "description": "Optional shell: 'powershell' (default) or 'cmd'"}
				},
				"required": ["command"]
			}`),
		},
		{
			Name:                 "open_app_or_url",
			Description:          "Open an application, file, folder, or URL on this Windows device via cmd /c start. Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"target": {"type": "string", "description": "Application name/path, file/folder path, or URL to open"}
				},
				"required": ["target"]
			}`),
		},
		{
			Name:        "get_storage_breakdown",
			Description: "Inspect detailed storage usage across fixed and removable Windows drives and top user directories.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"path": {"type": "string", "description": "Optional directory path to drill down into top largest entries"},
					"top_n": {"type": "integer", "description": "Number of top entries to return in drill-down mode (1-20, default 10)"}
				}
			}`),
		},
		{
			Name:        "take_screenshot",
			Description: "Capture the current Windows desktop screen as a JPEG attachment for chat display.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"delay_seconds": {"type": "integer", "description": "Optional delay in seconds (0-30, default 0) before capturing"},
					"caption": {"type": "string", "description": "Optional caption describing what was captured"}
				}
			}`),
		},
	}
}

func platformExecuteTool(ctx context.Context, r *localToolRunner, toolName string, rawArgs json.RawMessage) (string, error) {
	switch toolName {
	case "run_shell":
		return runWinShell(ctx, rawArgs)
	case "open_app_or_url":
		return openWinTarget(ctx, rawArgs)
	case "get_storage_breakdown":
		return winStorageBreakdown(ctx, r, rawArgs)
	case "take_screenshot":
		return takeWinScreenshot(ctx, rawArgs)
	case "__mac_save_file", "save_file":
		return r.saveUploadedFileToMac(rawArgs)
	default:
		return "", fmt.Errorf("tool %q is not supported on Windows", toolName)
	}
}

func resolveWinPowerShell() string {
	for _, cand := range []string{"pwsh.exe", "powershell.exe"} {
		if p, err := exec.LookPath(cand); err == nil {
			return p
		}
	}
	return `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
}

func runWinShell(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
		Shell   string `json:"shell"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil || strings.TrimSpace(p.Command) == "" {
		return "", errors.New("command is required")
	}
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if strings.EqualFold(strings.TrimSpace(p.Shell), "cmd") {
		cmd = exec.CommandContext(runCtx, "cmd.exe", "/c", p.Command)
	} else {
		cmd = exec.CommandContext(runCtx, resolveWinPowerShell(), "-NoProfile", "-NonInteractive", "-Command", p.Command)
	}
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

func openWinTarget(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Target string `json:"target"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil || strings.TrimSpace(p.Target) == "" {
		return "", errors.New("target is required")
	}
	target := strings.TrimSpace(p.Target)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		target = expandHomePath(target, home)
	}
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(runCtx, "cmd.exe", "/c", "start", "", target).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to open %q: %v (%s)", target, err, strings.TrimSpace(string(out)))
	}
	return mustJSON(map[string]any{
		"opened": true,
		"target": target,
	}), nil
}

type winStorageEntry struct {
	Name      string  `json:"name"`
	Path      string  `json:"path"`
	Type      string  `json:"type"`
	SizeBytes uint64  `json:"sizeBytes"`
	SizeGB    float64 `json:"sizeGB"`
	Risk      string  `json:"risk,omitempty"`
	Note      string  `json:"note,omitempty"`
	Partial   bool    `json:"partial,omitempty"`
}

func winDirSizeBytes(ctx context.Context, root string, maxDuration time.Duration) (uint64, bool) {
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return 0, false
	}
	if info.Mode().IsRegular() {
		return uint64(max(0, info.Size())), false
	}
	if !info.IsDir() {
		return 0, false
	}
	walkCtx, cancel := context.WithTimeout(ctx, maxDuration)
	defer cancel()
	var total uint64
	partial := false
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkCtx.Err() != nil {
			partial = true
			return filepath.SkipAll
		}
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Size() > 0 {
			total += uint64(fi.Size())
		}
		return nil
	})
	if walkCtx.Err() != nil {
		partial = true
	}
	return total, partial
}

func winTopDirEntries(ctx context.Context, dir string, topN int, maxDuration time.Duration) ([]winStorageEntry, bool) {
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	scanCtx, cancel := context.WithTimeout(ctx, maxDuration)
	defer cancel()
	perChild := 2500 * time.Millisecond
	if maxDuration/2 < perChild {
		perChild = maxDuration / 2
	}
	results := make([]winStorageEntry, 0, len(dirEntries))
	anyPartial := false
	for _, de := range dirEntries {
		if scanCtx.Err() != nil {
			anyPartial = true
			break
		}
		if de.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := de.Name()
		full := filepath.Join(dir, name)
		if de.IsDir() {
			sz, p := winDirSizeBytes(scanCtx, full, perChild)
			if p {
				anyPartial = true
			}
			results = append(results, winStorageEntry{
				Name:      name,
				Path:      full,
				Type:      "dir",
				SizeBytes: sz,
				SizeGB:    bytesToGB(sz),
				Partial:   p,
			})
		} else if de.Type().IsRegular() {
			if fi, ferr := de.Info(); ferr == nil && fi.Size() >= 0 {
				sz := uint64(fi.Size())
				results = append(results, winStorageEntry{
					Name:      name,
					Path:      full,
					Type:      "file",
					SizeBytes: sz,
					SizeGB:    bytesToGB(sz),
				})
			}
		}
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].SizeBytes != results[j].SizeBytes {
			return results[i].SizeBytes > results[j].SizeBytes
		}
		return results[i].Name < results[j].Name
	})
	if len(results) > topN {
		results = results[:topN]
	}
	return results, anyPartial
}

func winStorageBreakdown(ctx context.Context, r *localToolRunner, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Path string `json:"path"`
		TopN int    `json:"top_n"`
	}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &p)
	}
	topN := p.TopN
	if topN <= 0 {
		topN = 10
	}
	if topN > 20 {
		topN = 20
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		home = `C:\Users`
	}

	if reqPath := strings.TrimSpace(p.Path); reqPath != "" {
		resolved := expandHomePath(reqPath, home)
		info, err := os.Stat(resolved)
		if err != nil {
			return "", fmt.Errorf("path %q inaccessible: %w", resolved, err)
		}
		if !info.IsDir() {
			sz := uint64(max(0, info.Size()))
			return mustJSON(map[string]any{
				"device": r.deviceID,
				"mode":   "drilldown",
				"path":   resolved,
				"entries": []winStorageEntry{{
					Name:      filepath.Base(resolved),
					Path:      resolved,
					Type:      "file",
					SizeBytes: sz,
					SizeGB:    bytesToGB(sz),
				}},
			}), nil
		}
		entries, partial := winTopDirEntries(ctx, resolved, topN, 12*time.Second)
		return mustJSON(map[string]any{
			"device":  r.deviceID,
			"mode":    "drilldown",
			"path":    resolved,
			"partial": partial,
			"entries": entries,
		}), nil
	}

	type volSummary struct {
		Label       string  `json:"label"`
		Mount       string  `json:"mount"`
		UsedGB      float64 `json:"usedGB"`
		FreeGB      float64 `json:"freeGB"`
		TotalGB     float64 `json:"totalGB"`
		UsedPercent float64 `json:"usedPercent"`
	}
	var vols []volSummary
	for _, d := range collectWinDisks() {
		vols = append(vols, volSummary{
			Label:       d.Label,
			Mount:       d.Mount,
			UsedGB:      bytesToGB(d.UsedBytes),
			FreeGB:      bytesToGB(d.AvailableBytes),
			TotalGB:     bytesToGB(d.TotalBytes),
			UsedPercent: d.UsedPercent,
		})
	}

	specs := []struct {
		Path string
		Risk string
		Note string
	}{
		{Path: filepath.Join(home, "Downloads"), Risk: "review_first", Note: "User downloads"},
		{Path: filepath.Join(home, "Desktop"), Risk: "review_first", Note: "Desktop files"},
		{Path: filepath.Join(home, "Documents"), Risk: "review_first", Note: "User documents"},
		{Path: filepath.Join(home, "AppData", "Local", "Temp"), Risk: "safe_cache", Note: "Windows user temp folder"},
		{Path: filepath.Join(home, "AppData", "Local", "Docker"), Risk: "review_first", Note: "Docker Desktop WSL2 VM disk"},
		{Path: filepath.Join(home, "go", "pkg", "mod"), Risk: "safe_cache", Note: "Go module cache"},
		{Path: filepath.Join(home, ".cache"), Risk: "safe_cache", Note: "User tool caches"},
	}

	const minBytes uint64 = 10 * 1024 * 1024
	var buckets []winStorageEntry
	for _, sp := range specs {
		if _, err := os.Stat(sp.Path); err != nil {
			continue
		}
		sz, partial := winDirSizeBytes(ctx, sp.Path, 3*time.Second)
		if sz < minBytes {
			continue
		}
		buckets = append(buckets, winStorageEntry{
			Name:      filepath.Base(sp.Path),
			Path:      sp.Path,
			Type:      "dir",
			SizeBytes: sz,
			SizeGB:    bytesToGB(sz),
			Risk:      sp.Risk,
			Note:      sp.Note,
			Partial:   partial,
		})
	}
	sort.Slice(buckets, func(i, j int) bool {
		return buckets[i].SizeBytes > buckets[j].SizeBytes
	})

	return mustJSON(map[string]any{
		"device":  r.deviceID,
		"mode":    "overview",
		"volumes": vols,
		"docker":  &storageDockerSummary{Reachable: findWinDockerBin() != ""},
		"buckets": buckets,
	}), nil
}

func takeWinScreenshot(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		DelaySeconds int    `json:"delay_seconds"`
		Caption      string `json:"caption"`
	}
	_ = json.Unmarshal(rawArgs, &p)
	if p.DelaySeconds > 0 {
		if p.DelaySeconds > 30 {
			p.DelaySeconds = 30
		}
		timer := time.NewTimer(time.Duration(p.DelaySeconds) * time.Second)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		}
	}

	jpgPath := filepath.Join(os.TempDir(), fmt.Sprintf("opsdeck_ss_%s.jpg", newJobID()))
	defer os.Remove(jpgPath)

	psScript := fmt.Sprintf(`
Add-Type -AssemblyName System.Windows.Forms,System.Drawing
$bounds = [System.Windows.Forms.SystemInformation]::VirtualScreen
$bmp = New-Object System.Drawing.Bitmap $bounds.Width, $bounds.Height
$g = [System.Drawing.Graphics]::FromImage($bmp)
$g.CopyFromScreen($bounds.Location, [System.Drawing.Point]::Empty, $bounds.Size)
$outW = $bmp.Width
$outH = $bmp.Height
$target = $bmp
if ($bmp.Width -gt 1600) {
  $outW = 1600
  $outH = [int]([Math]::Round($bmp.Height * (1600.0 / $bmp.Width)))
  $resized = New-Object System.Drawing.Bitmap $outW, $outH
  $rg = [System.Drawing.Graphics]::FromImage($resized)
  $rg.InterpolationMode = [System.Drawing.Drawing2D.InterpolationMode]::HighQualityBicubic
  $rg.DrawImage($bmp, 0, 0, $outW, $outH)
  $rg.Dispose()
  $target = $resized
}
$codec = [System.Drawing.Imaging.ImageCodecInfo]::GetImageEncoders() | Where-Object { $_.MimeType -eq 'image/jpeg' } | Select-Object -First 1
$ep = New-Object System.Drawing.Imaging.EncoderParameters(1)
$ep.Param[0] = New-Object System.Drawing.Imaging.EncoderParameter([System.Drawing.Imaging.Encoder]::Quality, 78L)
$target.Save('%s', $codec, $ep)
if ($target -ne $bmp) { $target.Dispose() }
$g.Dispose()
$bmp.Dispose()
Write-Output ("$outW,$outH")
`, strings.ReplaceAll(jpgPath, `'`, `''`))

	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, resolveWinPowerShell(), "-NoProfile", "-NonInteractive", "-Command", psScript).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("windows screenshot failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	jpgBytes, err := os.ReadFile(jpgPath)
	if err != nil {
		return "", err
	}
	if len(jpgBytes) == 0 || len(jpgBytes) > 3<<20 {
		return "", fmt.Errorf("screenshot JPEG invalid or exceeds 3 MiB (%d bytes)", len(jpgBytes))
	}

	var width, height int
	parts := strings.Split(strings.TrimSpace(string(out)), ",")
	if len(parts) == 2 {
		width, _ = strconv.Atoi(strings.TrimSpace(parts[0]))
		height, _ = strconv.Atoi(strings.TrimSpace(parts[1]))
	}

	caption := strings.TrimSpace(p.Caption)
	if caption == "" {
		caption = "Windows screen capture"
	}
	filename := fmt.Sprintf("windows-%s.jpg", time.Now().Format("20060102-150405"))
	summary := fmt.Sprintf("Captured Windows screenshot (%dx%d).", width, height)

	return mustJSON(map[string]any{
		"summary": summary,
		"__opsdeck_media__": map[string]any{
			"mimeType":   "image/jpeg",
			"filename":   filename,
			"width":      width,
			"height":     height,
			"caption":    caption,
			"dataBase64": base64.StdEncoding.EncodeToString(jpgBytes),
		},
	}), nil
}
