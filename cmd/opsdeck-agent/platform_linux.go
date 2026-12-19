//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/domain"
	"opsdeck/internal/host"
)

type linuxCPUSample struct {
	user uint64
	sys  uint64
	idle uint64
	tot  uint64
}

var linuxCPUState struct {
	mu      sync.Mutex
	hasPrev bool
	prev    linuxCPUSample
}

func readLinuxProcStat() (linuxCPUSample, bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return linuxCPUSample{}, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return linuxCPUSample{}, false
		}
		var vals [8]uint64
		for i := 1; i < len(fields) && i <= 8; i++ {
			v, _ := strconv.ParseUint(fields[i], 10, 64)
			vals[i-1] = v
		}
		user := vals[0] + vals[1]              // user + nice
		sys := vals[2] + vals[5] + vals[6]     // system + irq + softirq
		idle := vals[3] + vals[4]              // idle + iowait
		tot := user + sys + idle + vals[7]     // + steal
		return linuxCPUSample{user: user, sys: sys, idle: idle, tot: tot}, true
	}
	return linuxCPUSample{}, false
}

func readLinuxCPUUsage() (usagePct, userPct, sysPct *float64) {
	linuxCPUState.mu.Lock()
	defer linuxCPUState.mu.Unlock()

	cur, ok := readLinuxProcStat()
	if !ok {
		return nil, nil, nil
	}
	if !linuxCPUState.hasPrev {
		linuxCPUState.prev = cur
		linuxCPUState.hasPrev = true
		time.Sleep(200 * time.Millisecond)
		if next, ok2 := readLinuxProcStat(); ok2 {
			cur = next
		}
	}
	prev := linuxCPUState.prev
	linuxCPUState.prev = cur
	if cur.tot <= prev.tot {
		return nil, nil, nil
	}
	dTot := float64(cur.tot - prev.tot)
	dIdle := float64(cur.idle - prev.idle)
	dUser := float64(cur.user - prev.user)
	dSys := float64(cur.sys - prev.sys)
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
	u := round1(((dTot - dIdle) / dTot) * 100)
	usr := round1((dUser / dTot) * 100)
	sys := round1((dSys / dTot) * 100)
	return &u, &usr, &sys
}

func readLinuxMemory() (totalBytes, usedBytes uint64, usedPct float64) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, 0
	}
	vals := make(map[string]uint64, 6)
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		if kb, perr := strconv.ParseUint(fields[1], 10, 64); perr == nil {
			vals[key] = kb * 1024
		}
	}
	totalBytes = vals["MemTotal"]
	if totalBytes == 0 {
		return 0, 0, 0
	}
	avail, hasAvail := vals["MemAvailable"]
	if !hasAvail {
		avail = vals["MemFree"] + vals["Buffers"] + vals["Cached"]
	}
	if totalBytes > avail {
		usedBytes = totalBytes - avail
	}
	usedPct = math.Round((float64(usedBytes)/float64(totalBytes))*1000) / 10
	return totalBytes, usedBytes, usedPct
}

func readLinuxUptimeAndLoad() (uptimeSec float64, load [3]float64) {
	if raw, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) >= 1 {
			uptimeSec, _ = strconv.ParseFloat(fields[0], 64)
		}
	}
	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) >= 3 {
			for i := 0; i < 3; i++ {
				v, _ := strconv.ParseFloat(fields[i], 64)
				load[i] = math.Round(v*100) / 100
			}
		}
	}
	return uptimeSec, load
}

func readLinuxOSRelease() string {
	if raw, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				v := strings.TrimPrefix(line, "PRETTY_NAME=")
				v = strings.Trim(v, `"' `)
				if v != "" {
					return v
				}
			}
		}
	}
	if raw, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		return "Linux " + strings.TrimSpace(string(raw))
	}
	return "Linux"
}

func readLinuxCPUModelAndMachine() (chip, model string) {
	chip = runtime.GOARCH
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "model name") || strings.HasPrefix(line, "Model") || strings.HasPrefix(line, "Hardware") {
				if idx := strings.IndexByte(line, ':'); idx > 0 {
					v := strings.TrimSpace(line[idx+1:])
					if v != "" {
						chip = v
						break
					}
				}
			}
		}
	}
	model = "Linux Server"
	if raw, err := os.ReadFile("/sys/class/dmi/id/product_name"); err == nil {
		if v := strings.TrimSpace(string(raw)); v != "" {
			model = v
		}
	}
	return chip, model
}

var skipLinuxFSTypes = map[string]bool{
	"proc": true, "sysfs": true, "tmpfs": true, "devtmpfs": true, "devpts": true,
	"cgroup": true, "cgroup2": true, "overlay": true, "squashfs": true, "autofs": true,
	"nsfs": true, "mqueue": true, "hugetlbfs": true, "debugfs": true, "tracefs": true,
	"securityfs": true, "pstore": true, "bpf": true, "ramfs": true, "efivarfs": true,
	"fusectl": true, "configfs": true, "rpc_pipefs": true, "binfmt_misc": true,
	"fuse.lxcfs": true, "fuse.gvfsd-fuse": true,
}

func collectLinuxDisks() []domain.DiskInfo {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		if d := statfsLinuxDisk("/", "Root"); d != nil {
			return []domain.DiskInfo{*d}
		}
		return nil
	}

	seenMount := make(map[string]bool)
	seenDev := make(map[string]string)
	var mounts []struct {
		dev   string
		mount string
	}

	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		dev := fields[0]
		mount := strings.ReplaceAll(fields[1], `\040`, " ")
		fsType := fields[2]
		if skipLinuxFSTypes[fsType] {
			continue
		}
		if strings.HasPrefix(mount, "/snap/") || strings.HasPrefix(mount, "/var/lib/docker/") ||
			strings.HasPrefix(mount, "/run/") || strings.HasPrefix(mount, "/sys/") ||
			strings.HasPrefix(mount, "/proc/") || strings.HasPrefix(mount, "/dev/") {
			continue
		}
		if seenMount[mount] {
			continue
		}
		if prevMount, ok := seenDev[dev]; ok && strings.HasPrefix(dev, "/dev/") && prevMount == "/" {
			continue
		}
		seenMount[mount] = true
		if _, ok := seenDev[dev]; !ok {
			seenDev[dev] = mount
		}
		mounts = append(mounts, struct {
			dev   string
			mount string
		}{dev: dev, mount: mount})
	}

	sort.Slice(mounts, func(i, j int) bool {
		if mounts[i].mount == "/" {
			return true
		}
		if mounts[j].mount == "/" {
			return false
		}
		return mounts[i].mount < mounts[j].mount
	})

	disks := make([]domain.DiskInfo, 0, len(mounts))
	for _, m := range mounts {
		label := m.mount
		if m.mount == "/" {
			label = "Root"
		} else {
			label = filepath.Base(m.mount)
		}
		if d := statfsLinuxDisk(m.mount, label); d != nil {
			disks = append(disks, *d)
		}
	}
	return disks
}

func statfsLinuxDisk(mount, label string) *domain.DiskInfo {
	var st unix.Statfs_t
	if err := unix.Statfs(mount, &st); err != nil {
		return nil
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	if total == 0 {
		return nil
	}
	avail := st.Bavail * bsize
	free := st.Bfree * bsize
	var used uint64
	if total > free {
		used = total - free
	}
	nonRootTotal := used + avail
	var usedPct float64
	if nonRootTotal > 0 {
		usedPct = math.Round((float64(used)/float64(nonRootTotal))*1000) / 10
	}
	return &domain.DiskInfo{
		Mount:          mount,
		Label:          label,
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: avail,
		UsedPercent:    usedPct,
	}
}

func readLinuxNetwork(ctx context.Context, tailscaleBin string) domain.LocalNetworkInfo {
	var lanIP *string
	if ifaces, err := net.Interfaces(); err == nil {
		for _, ifc := range ifaces {
			if (ifc.Flags&net.FlagUp) == 0 || (ifc.Flags&net.FlagLoopback) != 0 {
				continue
			}
			if strings.HasPrefix(ifc.Name, "docker") || strings.HasPrefix(ifc.Name, "br-") ||
				strings.HasPrefix(ifc.Name, "veth") || strings.HasPrefix(ifc.Name, "virbr") ||
				strings.HasPrefix(ifc.Name, "tailscale") || strings.HasPrefix(ifc.Name, "tun") {
				continue
			}
			addrs, _ := ifc.Addrs()
			for _, a := range addrs {
				if ipNet, ok := a.(*net.IPNet); ok && !ipNet.IP.IsLoopback() {
					if v4 := ipNet.IP.To4(); v4 != nil {
						s := v4.String()
						lanIP = &s
						break
					}
				}
			}
			if lanIP != nil {
				break
			}
		}
	}

	tsState := "Stopped"
	var tsIP, tsDNS *string
	tsPath := tailscaleBin
	if _, err := exec.LookPath(tsPath); err != nil {
		if p, perr := exec.LookPath("tailscale"); perr == nil {
			tsPath = p
		} else {
			tsPath = ""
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

var ssProcRe = regexp.MustCompile(`users:\(\("([^"]+)"`)

func splitHostPortToken(addrPort string) (string, int) {
	idx := strings.LastIndexByte(addrPort, ':')
	if idx < 0 {
		return addrPort, 0
	}
	hostPart := strings.Trim(addrPort[:idx], "[]")
	if hostPart == "*" || hostPart == "" {
		hostPart = "0.0.0.0"
	}
	port, err := strconv.Atoi(addrPort[idx+1:])
	if err != nil {
		return hostPart, 0
	}
	return hostPart, port
}

func collectLinuxListeningPorts(ctx context.Context, dockerInv domain.DockerInventory) []domain.PortEntry {
	seen := make(map[int]bool)
	entries := make([]domain.PortEntry, 0, 16)

	for _, c := range dockerInv.Containers {
		for _, p := range c.Ports {
			if p.HostPort <= 0 || seen[p.HostPort] {
				continue
			}
			seen[p.HostPort] = true
			autoStart := "no"
			if c.RestartPolicy == "unless-stopped" || c.RestartPolicy == "always" {
				autoStart = "yes"
			}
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
				AutoStart:     autoStart,
				Status:        status,
				OpenableHttp:  p.Protocol == "tcp" && p.ContainerPort != 5432 && p.ContainerPort != 3306,
				Path:          "/",
				Note:          fmt.Sprintf("Docker container %s (%d/%s)", c.Name, p.ContainerPort, p.Protocol),
			})
		}
	}

	parsedSS := false
	if ssPath, err := exec.LookPath("ss"); err == nil {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		out, serr := exec.CommandContext(cctx, ssPath, "-ltnp").CombinedOutput()
		cancel()
		if serr == nil {
			for _, line := range strings.Split(string(out), "\n") {
				fields := strings.Fields(line)
				if len(fields) < 5 || fields[0] != "LISTEN" {
					continue
				}
				parsedSS = true
				bindAddr, port := splitHostPortToken(fields[3])
				if port <= 0 || seen[port] {
					continue
				}
				seen[port] = true
				svc := "tcp"
				if m := ssProcRe.FindStringSubmatch(line); len(m) == 2 {
					svc = m[1]
				}
				entries = append(entries, domain.PortEntry{
					Port:         port,
					Protocol:     "tcp",
					Project:      "host",
					Service:      svc,
					BindAddress:  bindAddr,
					AutoStart:    "native",
					Status:       "running",
					OpenableHttp: port == 80 || port == 443 || (port >= 3000 && port <= 9999),
					Path:         "/",
					Note:         "Listening TCP socket (ss)",
				})
			}
		}
	}

	if !parsedSS {
		for _, procPath := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
			raw, err := os.ReadFile(procPath)
			if err != nil {
				continue
			}
			for _, line := range strings.Split(string(raw), "\n")[1:] {
				fields := strings.Fields(line)
				if len(fields) < 4 || fields[3] != "0A" { // 0A = TCP_LISTEN
					continue
				}
				parts := strings.SplitN(fields[1], ":", 2)
				if len(parts) != 2 {
					continue
				}
				port64, perr := strconv.ParseUint(parts[1], 16, 16)
				if perr != nil || port64 == 0 {
					continue
				}
				port := int(port64)
				if seen[port] {
					continue
				}
				seen[port] = true
				bind := parseProcNetIP(parts[0])
				entries = append(entries, domain.PortEntry{
					Port:         port,
					Protocol:     "tcp",
					Project:      "host",
					Service:      fmt.Sprintf("port-%d", port),
					BindAddress:  bind,
					AutoStart:    "native",
					Status:       "running",
					OpenableHttp: port == 80 || port == 443 || (port >= 3000 && port <= 9999),
					Path:         "/",
					Note:         "Listening TCP socket (/proc/net)",
				})
			}
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Port < entries[j].Port
	})
	return entries
}

func parseProcNetIP(hexIP string) string {
	if len(hexIP) == 8 {
		v, err := strconv.ParseUint(hexIP, 16, 32)
		if err == nil {
			ip := net.IPv4(byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
			return ip.String()
		}
	}
	if len(hexIP) == 32 {
		if hexIP == "00000000000000000000000000000000" {
			return "::"
		}
		if hexIP == "00000000000000000000000001000000" {
			return "::1"
		}
	}
	return "0.0.0.0"
}

func collectLinuxSystemdServices(ctx context.Context) []domain.HostServiceInfo {
	scPath, err := exec.LookPath("systemctl")
	if err != nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, scPath, "list-units", "--type=service", "--state=running", "--no-pager", "--no-legend", "--plain").CombinedOutput()
	if err != nil {
		return nil
	}
	var services []domain.HostServiceInfo
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		unit := fields[0]
		desc := strings.Join(fields[4:], " ")
		services = append(services, domain.HostServiceInfo{
			ID:      "systemd:" + unit,
			Name:    strings.TrimSuffix(unit, ".service"),
			Kind:    "systemd",
			Status:  "running",
			Command: unit,
			Detail:  desc,
			HasLogs: true,
		})
	}
	return services
}

func collectPlatformTelemetry(ctx context.Context, a *agentClient) (domain.LocalHostInfo, domain.DockerInventory, []domain.PortEntry, []domain.HostServiceInfo) {
	var (
		cpuUsage, cpuUser, cpuSys *float64
		totalMem, usedMem         uint64
		memPct                    float64
		uptimeSec                 float64
		load                      [3]float64
		disks                     []domain.DiskInfo
		netInfo                   domain.LocalNetworkInfo
		dockerInv                 domain.DockerInventory
		services                  []domain.HostServiceInfo
	)

	var wg sync.WaitGroup
	wg.Add(6)
	go func() { defer wg.Done(); cpuUsage, cpuUser, cpuSys = readLinuxCPUUsage() }()
	go func() { defer wg.Done(); totalMem, usedMem, memPct = readLinuxMemory() }()
	go func() { defer wg.Done(); uptimeSec, load = readLinuxUptimeAndLoad() }()
	go func() { defer wg.Done(); disks = collectLinuxDisks() }()
	go func() { defer wg.Done(); netInfo = readLinuxNetwork(ctx, a.cfg.TailscaleBin) }()
	go func() {
		defer wg.Done()
		dockerInv = a.dockerClient.Collect(ctx, a.rtCfg.DeviceID)
		services = collectLinuxSystemdServices(ctx)
	}()
	wg.Wait()

	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = a.rtCfg.DeviceID
	}
	chip, model := readLinuxCPUModelAndMachine()
	portList := collectLinuxListeningPorts(ctx, dockerInv)

	hostInfo := domain.LocalHostInfo{
		Hostname:          hostname,
		Model:             model,
		Chip:              chip,
		OSVersion:         readLinuxOSRelease(),
		UptimeSeconds:     uptimeSec,
		CPUCores:          runtime.NumCPU(),
		CPUUsagePercent:   cpuUsage,
		CPUUserPercent:    cpuUser,
		CPUSystemPercent:  cpuSys,
		LoadAvg:           load,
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

func platformCapabilities(a *agentClient, _ bool, vncReady bool) []string {
	caps := []string{"telemetry", "ports", "terminal", "shell", "hostServices"}
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		caps = append(caps, "docker")
	} else if _, err := exec.LookPath("docker"); err == nil {
		caps = append(caps, "docker")
	}
	if vncReady {
		caps = append(caps, "vnc")
	}
	return caps
}

func handlePlatformDockerCommand(ctx context.Context, a *agentClient, kind, name string, action domain.ContainerAction, tail int) (any, error) {
	switch kind {
	case "docker_action":
		if err := a.dockerClient.Control(ctx, name, action); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	case "docker_logs":
		logs, err := a.dockerClient.Logs(ctx, name, tail)
		if err != nil {
			return nil, err
		}
		return map[string]string{"logs": logs}, nil
	default:
		return nil, nil
	}
}

func platformToolSpecs(_ *localToolRunner) []agenthub.RemoteToolSpec {
	return []agenthub.RemoteToolSpec{
		{
			Name:                 "run_shell",
			Description:          "Run a shell command on this Linux server (bash -lc). Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"command": {"type": "string", "description": "Shell command to run"},
					"cwd": {"type": "string", "description": "Optional working directory path"}
				},
				"required": ["command"]
			}`),
		},
		{
			Name:        "get_storage_breakdown",
			Description: "Inspect detailed disk usage breakdown (mounted volumes, Docker disk usage, logs, caches, and top directories) on this Linux server.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"path": {"type": "string", "description": "Optional directory path to drill down into top largest entries"},
					"top_n": {"type": "integer", "description": "Number of top entries to return in drill-down mode (1-20, default 10)"}
				}
			}`),
		},
	}
}

func platformExecuteTool(ctx context.Context, r *localToolRunner, toolName string, rawArgs json.RawMessage) (string, error) {
	switch toolName {
	case "run_shell":
		return runLinuxShell(ctx, rawArgs)
	case "get_storage_breakdown":
		return linuxStorageBreakdown(ctx, r, rawArgs)
	case "__mac_save_file", "save_file":
		return r.saveUploadedFileToMac(rawArgs)
	default:
		return "", fmt.Errorf("tool %q is not supported on Linux", toolName)
	}
}

func runLinuxShell(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil || strings.TrimSpace(p.Command) == "" {
		return "", errors.New("command is required")
	}
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	shellBin := "bash"
	shellArgs := []string{"-lc", p.Command}
	if _, err := exec.LookPath("bash"); err != nil {
		shellBin = "/bin/sh"
		shellArgs = []string{"-c", p.Command}
	}
	cmd := exec.CommandContext(runCtx, shellBin, shellArgs...)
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

func linuxStorageBreakdown(ctx context.Context, r *localToolRunner, rawArgs json.RawMessage) (string, error) {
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
		home = "/root"
	}

	if reqPath := strings.TrimSpace(p.Path); reqPath != "" {
		resolved := expandHomePath(reqPath, home)
		info, err := os.Stat(resolved)
		if err != nil {
			return "", fmt.Errorf("path %q inaccessible: %w", resolved, err)
		}
		if !info.IsDir() {
			return mustJSON(map[string]any{
				"device": r.deviceID,
				"mode":   "drilldown",
				"path":   resolved,
				"entries": []host.StorageEntry{{
					Name:      filepath.Base(resolved),
					Path:      resolved,
					Type:      "file",
					SizeBytes: uint64(info.Size()),
					SizeGB:    host.BytesToGB(uint64(info.Size())),
				}},
			}), nil
		}
		entries, partial := host.TopDirEntries(ctx, resolved, resolved, topN, 12*time.Second)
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
	for _, d := range collectLinuxDisks() {
		vols = append(vols, volSummary{
			Label:       d.Label,
			Mount:       d.Mount,
			UsedGB:      host.BytesToGB(d.UsedBytes),
			FreeGB:      host.BytesToGB(d.AvailableBytes),
			TotalGB:     host.BytesToGB(d.TotalBytes),
			UsedPercent: d.UsedPercent,
		})
	}

	var dockerSummary *storageDockerSummary
	if r.dockerClient != nil {
		if df, derr := r.dockerClient.SystemDF(ctx); derr == nil {
			dockerSummary = summarizeDockerDF(df)
		}
	}
	if dockerSummary == nil {
		dockerSummary = &storageDockerSummary{Reachable: false}
	}

	specs := []struct {
		Path string
		Risk string
		Note string
	}{
		{Path: "/var/log", Risk: "review_first", Note: "System and service logs; prune with journalctl --vacuum-time=7d"},
		{Path: "/var/lib/docker", Risk: "review_first", Note: "Docker images, containers, volumes, and build cache"},
		{Path: "/tmp", Risk: "safe_cache", Note: "Temporary files"},
		{Path: "/var/cache", Risk: "safe_cache", Note: "Package manager and system caches (apt/dnf/yum)"},
		{Path: filepath.Join(home, ".cache"), Risk: "safe_cache", Note: "User application caches"},
		{Path: filepath.Join(home, "Downloads"), Risk: "review_first", Note: "User downloads"},
		{Path: "/opt", Risk: "review_first", Note: "Optional installed software"},
		{Path: "/srv", Risk: "review_first", Note: "Service data directory"},
	}

	const minBytes uint64 = 10 * 1024 * 1024
	var buckets []host.StorageEntry
	for _, sp := range specs {
		if _, err := os.Stat(sp.Path); err != nil {
			continue
		}
		sz, partial := host.DirSizeBytes(ctx, sp.Path, 3*time.Second)
		if sz < minBytes {
			continue
		}
		buckets = append(buckets, host.StorageEntry{
			Name:      filepath.Base(sp.Path),
			Path:      sp.Path,
			Type:      "dir",
			SizeBytes: sz,
			SizeGB:    host.BytesToGB(sz),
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
		"docker":  dockerSummary,
		"buckets": buckets,
	}), nil
}
