//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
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

	modUser32Screen              = windows.NewLazySystemDLL("user32.dll")
	procGetSystemMetrics         = modUser32Screen.NewProc("GetSystemMetrics")
	procGetDC                    = modUser32Screen.NewProc("GetDC")
	procReleaseDC                = modUser32Screen.NewProc("ReleaseDC")
	procSetProcessDpiAwareCtx    = modUser32Screen.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAwareLegacy = modUser32Screen.NewProc("SetProcessDPIAware")

	modGdi32Screen        = windows.NewLazySystemDLL("gdi32.dll")
	procCreateCompatDC    = modGdi32Screen.NewProc("CreateCompatibleDC")
	procDeleteDC          = modGdi32Screen.NewProc("DeleteDC")
	procCreateCompatBmp   = modGdi32Screen.NewProc("CreateCompatibleBitmap")
	procSelectObject      = modGdi32Screen.NewProc("SelectObject")
	procDeleteObject      = modGdi32Screen.NewProc("DeleteObject")
	procSetStretchBltMode = modGdi32Screen.NewProc("SetStretchBltMode")
	procSetBrushOrgEx     = modGdi32Screen.NewProc("SetBrushOrgEx")
	procBitBlt            = modGdi32Screen.NewProc("BitBlt")
	procStretchBlt        = modGdi32Screen.NewProc("StretchBlt")
	procGetDIBits         = modGdi32Screen.NewProc("GetDIBits")

	winDPIOnce sync.Once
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
	if axTrusted, _ := desktopPermissionStatus(); axTrusted {
		caps = append(caps, "desktopControl")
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
			Description:          "Open an application (auto-discovers plain names like 'VoxiType', 'WhatsApp', 'Chrome' via running windows, Start Menu shortcuts, Registry App Paths, and Get-StartApps / shell:AppsFolder), Store/MSIX AppID, file/folder path, or URL on this Windows device. Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"target": {"type": "string", "description": "Application name, AppID, executable/file/folder path, or URL to open"}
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
			Description: "Capture the current Windows desktop screen and attach the image ONLY for the user to see in chat (ONLY use when the user explicitly asks for a screenshot/ss). IMPORTANT: You CANNOT see images returned by take_screenshot; use desktop_observe_ui (Windows UI Automation view tree) or desktop_observe_screen instead.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"delay_seconds": {"type": "integer", "description": "Optional delay in seconds (0-30, default 0) before capturing"},
					"caption": {"type": "string", "description": "Optional caption describing what was captured"}
				}
			}`),
		},
		{
			Name:        "desktop_list_windows",
			Description: "List visible Windows top-level windows and frontmost app details with logical screen dimensions, interactive desktop trust status, and normalized window bounds [0,1]. Fast, zero vision tokens.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {}
			}`),
		},
		{
			Name:        "desktop_observe_ui",
			Description: "Scan the frontmost Windows app UI Automation (IUIAutomation) view tree. Returns interactive elements with ref IDs (e1, e2...), normalized bounds, SemanticLocators, and canvasLikely flag.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"app": {"type": "string", "description": "Optional app process name or window title to wait for/focus before observing"},
					"wait_for_app": {"type": "string", "description": "Optional app process name or window title to wait until ready via cold-start readiness gate"},
					"wait_timeout_seconds": {"type": "integer", "description": "Optional max seconds (1-45) to wait for app readiness"},
					"max_elements": {"type": "integer", "description": "Max interactive elements to return (10-250, default 120)"},
					"max_depth": {"type": "integer", "description": "Max UIA tree depth (4-40, default 28)"}
				}
			}`),
		},
		{
			Name:        "desktop_act",
			Description: "Execute a native Windows GUI action (click, double_click, right_click, type, key, scroll, drag, focus_window, wait) via Win32 SendInput using cached ref IDs or normalized [0,1] coordinates, with physical mouse takeover guard and post-action UI delta.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"action": {"type": "string", "enum": ["click", "double_click", "right_click", "type", "key", "scroll", "drag", "focus_window", "wait"], "description": "GUI action to execute"},
					"ref": {"type": "string", "description": "Element ref ID from desktop_observe_ui (e.g. 'e3')"},
					"snapshot_id": {"type": "string", "description": "Optional snapshotId from desktop_observe_ui (defaults to latest)"},
					"x": {"type": "number", "description": "Normalized X coordinate [0,1] when ref is omitted"},
					"y": {"type": "number", "description": "Normalized Y coordinate [0,1] when ref is omitted"},
					"to_ref": {"type": "string", "description": "Target element ref for drag action"},
					"to_x": {"type": "number", "description": "Normalized target X [0,1] for drag action"},
					"to_y": {"type": "number", "description": "Normalized target Y [0,1] for drag action"},
					"text": {"type": "string", "description": "Text to type for type action"},
					"clear_first": {"type": "boolean", "description": "Send Ctrl+A + Backspace before typing"},
					"chord": {"type": "array", "items": {"type": "string"}, "description": "Key chord array, e.g. [\"Control\",\"l\"], [\"Alt\",\"F4\"], [\"Enter\"], [\"Escape\"]"},
					"direction": {"type": "string", "enum": ["up", "down", "left", "right"], "description": "Scroll direction"},
					"amount": {"type": "integer", "description": "Scroll tick amount (default 5)"},
					"dx": {"type": "integer", "description": "Raw horizontal scroll delta"},
					"dy": {"type": "integer", "description": "Raw vertical scroll delta"},
					"app": {"type": "string", "description": "App process name or window title for focus_window"},
					"wait_ms": {"type": "integer", "description": "Wait duration in ms (50-10000) for wait action"},
					"wait_timeout_seconds": {"type": "integer", "description": "Timeout seconds for focus_window readiness gate"}
				},
				"required": ["action"]
			}`),
		},
		{
			Name:        "desktop_observe_screen",
			Description: "On-demand native GDI32 JPEG vision capture (max 1280px wide, optional normalized ROI crop) for canvas apps or when the UI Automation view tree is insufficient.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"roi": {
						"type": "object",
						"description": "Optional normalized [0,1] region of interest crop",
						"properties": {
							"x": {"type": "number"},
							"y": {"type": "number"},
							"w": {"type": "number"},
							"h": {"type": "number"}
						}
					}
				}
			}`),
		},
		{
			Name:        "desktop_run_flow",
			Description: "Replay a parameterized multi-step desktop workflow locally on Windows using Semantic UIA Locators and Smart Cold-Start Readiness Gate. Pauses on risky steps for confirmation and returns needs_heal on locator divergence.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"flow_id": {"type": "string", "description": "Optional saved flow ID"},
					"app": {"type": "string", "description": "Default target app process name or title"},
					"steps": {"type": "array", "items": {"type": "object"}, "description": "FlowStep list"},
					"params": {"type": "object", "description": "Key-value parameters for {{param}} substitution"},
					"approve_risky": {"type": "boolean", "description": "Set true only after user approved confirm_risky pause"},
					"start_index": {"type": "integer", "description": "Step index to start or resume from (default 0)"}
				},
				"required": ["steps"]
			}`),
		},
		{
			Name:        "desktop_abort",
			Description: "Immediately abort any active desktop automation/wait on Windows and release all held modifier keys.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {}
			}`),
		},
	}
}

func platformExecuteTool(ctx context.Context, r *localToolRunner, toolName string, rawArgs json.RawMessage) (string, error) {
	switch toolName {
	case "run_shell":
		return runWinShell(ctx, rawArgs)
	case "open_app_or_url":
		return openWinTarget(ctx, r, rawArgs)
	case "get_storage_breakdown":
		return winStorageBreakdown(ctx, r, rawArgs)
	case "take_screenshot":
		return takeWinScreenshot(ctx, rawArgs)
	case "desktop_list_windows":
		return r.desktopListWindows(ctx)
	case "desktop_observe_ui":
		return r.desktopObserveUI(ctx, rawArgs)
	case "desktop_act":
		return r.desktopAct(ctx, rawArgs)
	case "desktop_observe_screen":
		return r.desktopObserveScreen(ctx, rawArgs)
	case "desktop_run_flow":
		return r.desktopRunFlow(ctx, rawArgs)
	case "desktop_abort":
		return r.desktopAbort()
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

type winStartApp struct {
	Name  string `json:"Name"`
	AppID string `json:"AppID"`
}

func normalizeWinAppKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".exe")
	s = strings.TrimSuffix(s, ".lnk")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isWinURITarget(target string) bool {
	low := strings.ToLower(strings.TrimSpace(target))
	for _, prefix := range []string{"http://", "https://", "mailto:", "ms-settings:", "ms-windows-store:", "shell:"} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func parseStartAppsJSON(raw []byte) ([]winStartApp, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []winStartApp
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var single winStartApp
		if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
			return nil, err
		}
		return []winStartApp{single}, nil
	}
	return nil, errors.New("unexpected Get-StartApps output format")
}

func matchStartApp(apps []winStartApp, query string) (winStartApp, bool) {
	qRaw := strings.ToLower(strings.TrimSpace(query))
	qNorm := normalizeWinAppKey(query)
	if qRaw == "" && qNorm == "" {
		return winStartApp{}, false
	}

	// Pass 1: exact Name or AppID match (case-insensitive)
	for _, app := range apps {
		if strings.TrimSpace(app.AppID) == "" {
			continue
		}
		nameLow := strings.ToLower(strings.TrimSpace(app.Name))
		idLow := strings.ToLower(strings.TrimSpace(app.AppID))
		if nameLow == qRaw || idLow == qRaw || (qNorm != "" && normalizeWinAppKey(app.Name) == qNorm) {
			return app, true
		}
	}

	// Pass 2: normalized substring match on Name or AppID
	if qNorm != "" {
		for _, app := range apps {
			if strings.TrimSpace(app.AppID) == "" {
				continue
			}
			if strings.Contains(normalizeWinAppKey(app.Name), qNorm) || strings.Contains(strings.ToLower(app.AppID), qRaw) {
				return app, true
			}
		}
	}
	return winStartApp{}, false
}

func findMatchingShortcutInDirs(dirs []string, query string) (string, string, bool) {
	qRaw := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(query), ".lnk"))
	qNorm := normalizeWinAppKey(query)
	if qRaw == "" && qNorm == "" {
		return "", "", false
	}

	var bestPartialPath, bestPartialName string
	for _, root := range dirs {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			continue
		}
		rootDepth := strings.Count(filepath.Clean(root), string(os.PathSeparator))
		var exactPath, exactName string
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil || exactPath != "" {
				return nil
			}
			if d.IsDir() {
				if strings.Count(filepath.Clean(path), string(os.PathSeparator))-rootDepth >= 4 {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.EqualFold(filepath.Ext(d.Name()), ".lnk") {
				return nil
			}
			stem := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
			stemLow := strings.ToLower(strings.TrimSpace(stem))
			stemNorm := normalizeWinAppKey(stem)
			if stemLow == qRaw || (qNorm != "" && stemNorm == qNorm) {
				exactPath = path
				exactName = stem
				return filepath.SkipAll
			}
			if bestPartialPath == "" && qNorm != "" && strings.Contains(stemNorm, qNorm) {
				bestPartialPath = path
				bestPartialName = stem
			}
			return nil
		})
		if exactPath != "" {
			return exactPath, exactName, true
		}
	}
	if bestPartialPath != "" {
		return bestPartialPath, bestPartialName, true
	}
	return "", "", false
}

func findWinAppPathsRegistry(query string) (string, string, bool) {
	qLow := strings.ToLower(strings.TrimSpace(query))
	qNorm := normalizeWinAppKey(query)
	qExe := qLow
	if !strings.HasSuffix(qExe, ".exe") {
		qExe += ".exe"
	}

	const appPathsKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths`
	roots := []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE}

	// Pass 1: exact subkey lookup (<target>.exe or <target>)
	for _, root := range roots {
		for _, sub := range []string{qExe, qLow} {
			k, err := registry.OpenKey(root, appPathsKey+`\`+sub, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			val, _, verr := k.GetStringValue("")
			_ = k.Close()
			exePath := strings.Trim(strings.TrimSpace(val), `"`)
			if verr == nil && exePath != "" {
				if info, serr := os.Stat(exePath); serr == nil && !info.IsDir() {
					return exePath, strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath)), true
				}
			}
		}
	}

	// Pass 2: fuzzy subkey scan
	if qNorm == "" {
		return "", "", false
	}
	for _, root := range roots {
		parent, err := registry.OpenKey(root, appPathsKey, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			continue
		}
		names, _ := parent.ReadSubKeyNames(-1)
		_ = parent.Close()
		for _, name := range names {
			if !strings.Contains(normalizeWinAppKey(name), qNorm) {
				continue
			}
			k, kerr := registry.OpenKey(root, appPathsKey+`\`+name, registry.QUERY_VALUE)
			if kerr != nil {
				continue
			}
			val, _, verr := k.GetStringValue("")
			_ = k.Close()
			exePath := strings.Trim(strings.TrimSpace(val), `"`)
			if verr == nil && exePath != "" {
				if info, serr := os.Stat(exePath); serr == nil && !info.IsDir() {
					return exePath, strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath)), true
				}
			}
		}
	}
	return "", "", false
}

func discoverWinStartApp(ctx context.Context, query string) (winStartApp, bool) {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, resolveWinPowerShell(), "-NoProfile", "-NonInteractive", "-Command", "Get-StartApps | ConvertTo-Json -Compress").Output()
	if err != nil {
		return winStartApp{}, false
	}
	apps, err := parseStartAppsJSON(out)
	if err != nil {
		return winStartApp{}, false
	}
	return matchStartApp(apps, query)
}

func launchViaCmdStart(ctx context.Context, target string) error {
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(runCtx, "cmd.exe", "/c", "start", "", target).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func openWinTarget(ctx context.Context, r *localToolRunner, rawArgs json.RawMessage) (string, error) {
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

	// 1. URI schemes (http/https/mailto/ms-settings/shell:)
	if isWinURITarget(target) {
		low := strings.ToLower(target)
		if strings.HasPrefix(low, "shell:") {
			if err := exec.Command("explorer.exe", target).Start(); err != nil {
				return "", fmt.Errorf("failed to open %q: %w", target, err)
			}
			return mustJSON(map[string]any{
				"opened":         true,
				"kind":           "uri",
				"target":         target,
				"resolvedVia":    "explorer_shell_uri",
				"resolvedTarget": target,
			}), nil
		}
		if err := launchViaCmdStart(ctx, target); err != nil {
			return "", fmt.Errorf("failed to open %q: %v", target, err)
		}
		return mustJSON(map[string]any{
			"opened":         true,
			"kind":           "url",
			"target":         target,
			"resolvedVia":    "cmd_start_uri",
			"resolvedTarget": target,
		}), nil
	}

	// 2. Existing local file or directory path
	if _, err := os.Stat(target); err == nil {
		if lerr := launchViaCmdStart(ctx, target); lerr != nil {
			return "", fmt.Errorf("failed to open path %q: %v", target, lerr)
		}
		return mustJSON(map[string]any{
			"opened":         true,
			"kind":           "path",
			"target":         target,
			"resolvedVia":    "cmd_start_path",
			"resolvedTarget": target,
		}), nil
	}

	// 3. Focus existing running window if already open
	if r != nil {
		backend := r.ensureDesktopBackend()
		if st, perr := backend.ProbeApp(ctx, target, target); perr == nil && st.Running && st.WindowCount > 0 {
			_ = backend.ActivateApp(ctx, st.MatchedName, target)
			stAfter, _ := backend.ProbeApp(ctx, st.MatchedName, target)
			return mustJSON(map[string]any{
				"opened":         true,
				"alreadyRunning": true,
				"kind":           "app",
				"target":         target,
				"resolvedVia":    "running_window",
				"resolvedTarget": st.MatchedName,
				"appName":        st.MatchedName,
				"running":        true,
				"ready":          true,
				"frontmost":      stAfter.Frontmost,
				"windowCount":    stAfter.WindowCount,
				"windowTitle":    stAfter.WindowTitle,
			}), nil
		}
	}

	// 4. Smart Windows app discovery:
	//    a) Start Menu & Desktop .lnk shortcuts
	//    b) Registry App Paths
	//    c) Get-StartApps -> explorer.exe shell:AppsFolder\<AppID>
	//    d) PATH LookPath / raw cmd start fallback
	var (
		resolvedVia    string
		resolvedTarget string
		matchedAppName string
		launchErr      error
	)

	var shortcutDirs []string
	if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
		shortcutDirs = append(shortcutDirs, filepath.Join(pd, "Microsoft", "Windows", "Start Menu", "Programs"))
	}
	if ad := strings.TrimSpace(os.Getenv("APPDATA")); ad != "" {
		shortcutDirs = append(shortcutDirs, filepath.Join(ad, "Microsoft", "Windows", "Start Menu", "Programs"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		shortcutDirs = append(shortcutDirs, filepath.Join(home, "Desktop"))
	}

	if lnkPath, lnkName, ok := findMatchingShortcutInDirs(shortcutDirs, target); ok {
		resolvedVia = "start_menu_shortcut"
		resolvedTarget = lnkPath
		matchedAppName = lnkName
		launchErr = launchViaCmdStart(ctx, lnkPath)
	} else if exePath, appName, ok := findWinAppPathsRegistry(target); ok {
		resolvedVia = "registry_app_paths"
		resolvedTarget = exePath
		matchedAppName = appName
		launchErr = exec.Command(exePath).Start()
	} else if app, ok := discoverWinStartApp(ctx, target); ok {
		resolvedVia = "get_start_apps"
		resolvedTarget = `shell:AppsFolder\` + app.AppID
		matchedAppName = app.Name
		launchErr = exec.Command("explorer.exe", resolvedTarget).Start()
	} else if exePath, err := exec.LookPath(target); err == nil {
		resolvedVia = "path_lookup"
		resolvedTarget = exePath
		matchedAppName = strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath))
		launchErr = exec.Command(exePath).Start()
	} else {
		resolvedVia = "cmd_start_fallback"
		resolvedTarget = target
		matchedAppName = target
		launchErr = launchViaCmdStart(ctx, target)
	}

	if launchErr != nil {
		return "", fmt.Errorf("failed to open %q (tried running windows, Start Menu shortcuts, Registry App Paths, Get-StartApps, and PATH): %v", target, launchErr)
	}

	// Post-launch window readiness poll (up to 8s) so caller knows when app window is actually ready.
	resp := map[string]any{
		"opened":         true,
		"kind":           "app",
		"target":         target,
		"resolvedVia":    resolvedVia,
		"resolvedTarget": resolvedTarget,
		"appName":        matchedAppName,
	}
	if r != nil {
		backend := r.ensureDesktopBackend()
		deadline := time.Now().Add(8 * time.Second)
		var lastState macAppWindowState
		for {
			st, perr := backend.ProbeApp(ctx, matchedAppName, target)
			if perr == nil {
				lastState = st
				if st.Running && st.WindowCount > 0 {
					if !st.Frontmost {
						_ = backend.ActivateApp(ctx, st.MatchedName, target)
						if st2, perr2 := backend.ProbeApp(ctx, st.MatchedName, target); perr2 == nil {
							lastState = st2
						}
					}
					break
				}
			}
			if time.Now().After(deadline) {
				break
			}
			if sleepWithContext(ctx, 300*time.Millisecond) != nil {
				break
			}
		}
		if lastState.MatchedName != "" {
			resp["appName"] = lastState.MatchedName
		}
		resp["running"] = lastState.Running
		resp["ready"] = lastState.Running && lastState.WindowCount > 0
		resp["frontmost"] = lastState.Frontmost
		resp["windowCount"] = lastState.WindowCount
		if lastState.WindowTitle != "" {
			resp["windowTitle"] = lastState.WindowTitle
		}
	}
	return mustJSON(resp), nil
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

const (
	winSMCxScreen        = 0
	winSMCyScreen        = 1
	winSMXVirtualScreen  = 76
	winSMYVirtualScreen  = 77
	winSMCxVirtualScreen = 78
	winSMCyVirtualScreen = 79
	winHalftone          = 4
	winSrcCopy           = 0x00CC0020
	winCaptureBlt        = 0x40000000
	winBIRGB             = 0
	winDIBRGBColors      = 0
)

type winBitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

func ensureWinDPIAwareness() {
	winDPIOnce.Do(func() {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
		if procSetProcessDpiAwareCtx.Find() == nil {
			if r1, _, _ := procSetProcessDpiAwareCtx.Call(^uintptr(3)); r1 != 0 {
				return
			}
		}
		if procSetProcessDPIAwareLegacy.Find() == nil {
			_, _, _ = procSetProcessDPIAwareLegacy.Call()
		}
	})
}

func captureWinScreenJPEG(maxWidth, quality int) ([]byte, int, int, error) {
	ensureWinDPIAwareness()

	x, _, _ := procGetSystemMetrics.Call(winSMXVirtualScreen)
	y, _, _ := procGetSystemMetrics.Call(winSMYVirtualScreen)
	srcW, _, _ := procGetSystemMetrics.Call(winSMCxVirtualScreen)
	srcH, _, _ := procGetSystemMetrics.Call(winSMCyVirtualScreen)
	// Signed conversion for negative multi-monitor coordinates.
	srcX := int(int32(x))
	srcY := int(int32(y))
	w := int(int32(srcW))
	h := int(int32(srcH))
	if w <= 0 || h <= 0 {
		srcX, srcY = 0, 0
		pw, _, _ := procGetSystemMetrics.Call(winSMCxScreen)
		ph, _, _ := procGetSystemMetrics.Call(winSMCyScreen)
		w = int(int32(pw))
		h = int(int32(ph))
	}
	if w <= 0 || h <= 0 {
		return nil, 0, 0, errors.New("unable to query Windows screen dimensions (no active interactive desktop session?)")
	}
	return captureWinRectJPEG(srcX, srcY, w, h, maxWidth, quality)
}

func captureWinRectJPEG(srcX, srcY, w, h, maxWidth, quality int) ([]byte, int, int, error) {
	if w <= 0 || h <= 0 {
		return nil, 0, 0, errors.New("invalid Windows capture rectangle dimensions")
	}

	outW, outH := w, h
	if maxWidth > 0 && outW > maxWidth {
		outW = maxWidth
		outH = int(math.Round(float64(h) * (float64(maxWidth) / float64(w))))
		if outH < 1 {
			outH = 1
		}
	}

	hdcScreen, _, err := procGetDC.Call(0)
	if hdcScreen == 0 {
		return nil, 0, 0, fmt.Errorf("GetDC failed: %v", err)
	}
	defer procReleaseDC.Call(0, hdcScreen)

	hdcMem, _, err := procCreateCompatDC.Call(hdcScreen)
	if hdcMem == 0 {
		return nil, 0, 0, fmt.Errorf("CreateCompatibleDC failed: %v", err)
	}
	defer procDeleteDC.Call(hdcMem)

	hBmp, _, err := procCreateCompatBmp.Call(hdcScreen, uintptr(outW), uintptr(outH))
	if hBmp == 0 {
		return nil, 0, 0, fmt.Errorf("CreateCompatibleBitmap failed: %v", err)
	}
	defer procDeleteObject.Call(hBmp)

	oldObj, _, _ := procSelectObject.Call(hdcMem, hBmp)
	if oldObj != 0 {
		defer procSelectObject.Call(hdcMem, oldObj)
	}

	rop := uintptr(winSrcCopy | winCaptureBlt)
	if outW != w || outH != h {
		_, _, _ = procSetStretchBltMode.Call(hdcMem, winHalftone)
		_, _, _ = procSetBrushOrgEx.Call(hdcMem, 0, 0, 0)
		r1, _, bltErr := procStretchBlt.Call(
			hdcMem, 0, 0, uintptr(outW), uintptr(outH),
			hdcScreen, uintptr(srcX), uintptr(srcY), uintptr(w), uintptr(h),
			rop,
		)
		if r1 == 0 {
			return nil, 0, 0, fmt.Errorf("StretchBlt failed: %v", bltErr)
		}
	} else {
		r1, _, bltErr := procBitBlt.Call(
			hdcMem, 0, 0, uintptr(outW), uintptr(outH),
			hdcScreen, uintptr(srcX), uintptr(srcY),
			rop,
		)
		if r1 == 0 {
			return nil, 0, 0, fmt.Errorf("BitBlt failed: %v", bltErr)
		}
	}

	bih := winBitmapInfoHeader{
		Size:        uint32(unsafe.Sizeof(winBitmapInfoHeader{})),
		Width:       int32(outW),
		Height:      -int32(outH), // negative height requests top-down DIB rows
		Planes:      1,
		BitCount:    32,
		Compression: winBIRGB,
	}
	pix := make([]byte, outW*outH*4)
	lines, _, dibErr := procGetDIBits.Call(
		hdcMem,
		hBmp,
		0,
		uintptr(outH),
		uintptr(unsafe.Pointer(&pix[0])),
		uintptr(unsafe.Pointer(&bih)),
		winDIBRGBColors,
	)
	if lines == 0 {
		return nil, 0, 0, fmt.Errorf("GetDIBits failed: %v", dibErr)
	}

	// Convert BGRA -> RGBA in place with opaque alpha.
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+2] = pix[i+2], pix[i]
		pix[i+3] = 255
	}

	img := &image.RGBA{
		Pix:    pix,
		Stride: outW * 4,
		Rect:   image.Rect(0, 0, outW, outH),
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, fmt.Errorf("JPEG encode failed: %w", err)
	}
	return buf.Bytes(), outW, outH, nil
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

	jpgBytes, width, height, err := captureWinScreenJPEG(1600, 78)
	if err != nil {
		return "", fmt.Errorf("windows screenshot failed: %w", err)
	}
	if len(jpgBytes) == 0 || len(jpgBytes) > 3<<20 {
		return "", fmt.Errorf("screenshot JPEG invalid or exceeds 3 MiB (%d bytes)", len(jpgBytes))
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
