package host

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/docker"
	"opsdeck/internal/domain"
	"opsdeck/internal/ports"
)

const (
	tmuxSocket        = "/tmp/tmux-1001/default"
	tmuxUIDGID        = "1001:1001"
	syncBanjirLogPath = "/host-logs/sync-banjir.log"
	clockTicksPerSec  = 100.0
)

var (
	tmuxSessionRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)
	cronErrorRe   = regexp.MustCompile(`(?i)(Failed to connect|Connection refused|error|failed|curl: \(\d+\)|HTTP/\d\.\d [45]\d\d)`)
)

type procEntry struct {
	pid       int
	ppid      int
	cmdline   string
	args      []string
	memBytes  *uint64
	uptimeSec *float64
}

func formatShortElapsed(sec float64) string {
	total := int(math.Max(0, sec))
	days := total / 86400
	hours := (total % 86400) / 3600
	mins := (total % 3600) / 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, mins)
	}
	if mins < 1 {
		mins = 1
	}
	return fmt.Sprintf("%dm", mins)
}

func readHostHostname() string {
	if raw, err := os.ReadFile("/etc/host_hostname"); err == nil {
		if h := strings.TrimSpace(string(raw)); h != "" {
			return h
		}
	}
	if h := strings.TrimSpace(os.Getenv("SERVER_ALIAS")); h != "" {
		return h
	}
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "neolite"
}

func readKernelRelease() *string {
	osType, err1 := os.ReadFile("/proc/sys/kernel/ostype")
	osRel, err2 := os.ReadFile("/proc/sys/kernel/osrelease")
	if err1 == nil && err2 == nil {
		combined := strings.TrimSpace(string(osType)) + " " + strings.TrimSpace(string(osRel))
		if combined != " " {
			return &combined
		}
	}
	return nil
}

func parseProcMeminfo(raw string) (memTotal, memUsed, swapTotal, swapUsed *uint64, memPct, swapPct *float64) {
	vals := make(map[string]uint64, 4)
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		switch key {
		case "MemTotal", "MemAvailable", "SwapTotal", "SwapFree":
			if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				vals[key] = kb * 1024
			}
		}
	}

	if mt, ok := vals["MemTotal"]; ok {
		memTotal = &mt
		if ma, ok2 := vals["MemAvailable"]; ok2 {
			var used uint64
			if mt > ma {
				used = mt - ma
			}
			memUsed = &used
			if mt > 0 {
				pct := math.Round((float64(used)/float64(mt))*1000) / 10
				memPct = &pct
			}
		}
	}

	if st, ok := vals["SwapTotal"]; ok {
		swapTotal = &st
		if sf, ok2 := vals["SwapFree"]; ok2 {
			var used uint64
			if st > sf {
				used = st - sf
			}
			swapUsed = &used
			pct := 0.0
			if st > 0 {
				pct = math.Round((float64(used)/float64(st))*1000) / 10
			}
			swapPct = &pct
		}
	}
	return
}

func scanHostProcesses(hostUptimeSec float64) []procEntry {
	dirEntries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}

	procs := make([]procEntry, 0, 128)
	for _, de := range dirEntries {
		if !de.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(de.Name())
		if err != nil || pid <= 0 {
			continue
		}

		cmdRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil || len(cmdRaw) == 0 {
			continue
		}
		parts := bytes.Split(cmdRaw, []byte{0})
		args := make([]string, 0, len(parts))
		for _, p := range parts {
			if len(p) > 0 {
				args = append(args, string(p))
			}
		}
		if len(args) == 0 {
			continue
		}

		var ppid int
		var upSec *float64
		if statRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			s := string(statRaw)
			if idx := strings.LastIndexByte(s, ')'); idx != -1 && idx+2 < len(s) {
				rest := strings.Fields(s[idx+2:])
				if len(rest) > 19 {
					ppid, _ = strconv.Atoi(rest[1])
					if ticks, err := strconv.ParseFloat(rest[19], 64); err == nil && hostUptimeSec > 0 {
						up := math.Max(0, hostUptimeSec-(ticks/clockTicksPerSec))
						upSec = &up
					}
				}
			}
		}

		var memBytes *uint64
		if statusRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
			for _, line := range strings.Split(string(statusRaw), "\n") {
				if strings.HasPrefix(line, "VmRSS:") {
					fields := strings.Fields(line)
					if len(fields) >= 2 {
						if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
							b := kb * 1024
							memBytes = &b
						}
					}
					break
				}
			}
		}

		procs = append(procs, procEntry{
			pid:       pid,
			ppid:      ppid,
			cmdline:   strings.Join(args, " "),
			args:      args,
			memBytes:  memBytes,
			uptimeSec: upSec,
		})
	}
	return procs
}

func findDeepestChild(rootPID int, procs []procEntry) *procEntry {
	byParent := make(map[int][]procEntry)
	var root *procEntry
	for i := range procs {
		p := procs[i]
		if p.pid == rootPID {
			copyP := p
			root = &copyP
		}
		byParent[p.ppid] = append(byParent[p.ppid], p)
	}
	direct := byParent[rootPID]
	if len(direct) == 0 {
		return root
	}
	curr := direct[0]
	for depth := 0; depth < 5; depth++ {
		next := byParent[curr.pid]
		if len(next) == 0 {
			break
		}
		curr = next[0]
	}
	return &curr
}

func probeTCP(addr string, timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func readTailFromFile(filePath string, maxBytes int64, maxLines int) ([]string, time.Time, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	size := st.Size()
	readSize := size
	if readSize > maxBytes {
		readSize = maxBytes
	}
	if readSize <= 0 {
		return make([]string, 0), st.ModTime(), nil
	}
	if _, err := f.Seek(size-readSize, io.SeekStart); err != nil {
		return nil, st.ModTime(), err
	}
	buf := make([]byte, readSize)
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, st.ModTime(), err
	}
	lines := strings.Split(string(buf), "\n")
	if size > readSize && len(lines) > 1 {
		lines = lines[1:]
	}
	filtered := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			filtered = append(filtered, l)
		}
	}
	if len(filtered) > maxLines {
		filtered = filtered[len(filtered)-maxLines:]
	}
	return filtered, st.ModTime(), nil
}

func runCmdTimeout(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

func collectTmuxServices(ctx context.Context, procs []procEntry) []domain.HostServiceInfo {
	out, err := runCmdTimeout(
		ctx,
		3*time.Second,
		"su-exec",
		tmuxUIDGID,
		"tmux",
		"-S",
		tmuxSocket,
		"list-panes",
		"-a",
		"-F",
		"#{session_name}|||#{pane_pid}|||#{pane_current_command}|||#{pane_current_path}|||#{pane_dead}",
	)
	if err != nil {
		return make([]domain.HostServiceInfo, 0)
	}

	seen := make(map[string]bool)
	items := make([]domain.HostServiceInfo, 0)

	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|||")
		if len(parts) < 5 {
			continue
		}
		sessionName, panePidRaw, paneCmd, paneCwd, paneDeadRaw := parts[0], parts[1], parts[2], parts[3], parts[4]
		if !tmuxSessionRe.MatchString(sessionName) || seen[sessionName] {
			continue
		}
		seen[sessionName] = true

		panePID, _ := strconv.Atoi(panePidRaw)
		var proc *procEntry
		if panePID > 0 {
			proc = findDeepestChild(panePID, procs)
		}
		isDead := paneDeadRaw == "1"

		latestLine := fmt.Sprintf("tmux session %s", sessionName)
		if isDead {
			latestLine = "Pane exited"
		}
		if capOut, cerr := runCmdTimeout(
			ctx,
			2500*time.Millisecond,
			"su-exec",
			tmuxUIDGID,
			"tmux",
			"-S",
			tmuxSocket,
			"capture-pane",
			"-t",
			sessionName,
			"-p",
			"-S",
			"-12",
		); cerr == nil {
			var lastNonEmpty string
			for _, cl := range strings.Split(capOut, "\n") {
				if trimmed := strings.TrimSpace(cl); trimmed != "" {
					lastNonEmpty = trimmed
				}
			}
			if lastNonEmpty != "" {
				if len(lastNonEmpty) > 140 {
					lastNonEmpty = lastNonEmpty[:140]
				}
				latestLine = lastNonEmpty
			}
		}

		status := "running"
		if isDead {
			status = "stopped"
		}
		cmdStr := paneCmd
		if proc != nil && proc.cmdline != "" {
			cmdStr = proc.cmdline
		} else if cmdStr == "" {
			cmdStr = sessionName
		}

		var cwdPtr *string
		if paneCwd != "" {
			c := paneCwd
			cwdPtr = &c
		}
		var pidPtr *int
		var upPtr *string
		var memPtr *uint64
		if proc != nil {
			p := proc.pid
			pidPtr = &p
			if proc.uptimeSec != nil {
				u := "up " + formatShortElapsed(*proc.uptimeSec)
				upPtr = &u
			}
			memPtr = proc.memBytes
		} else if panePID > 0 {
			p := panePID
			pidPtr = &p
		}

		items = append(items, domain.HostServiceInfo{
			ID:         "tmux:" + sessionName,
			Name:       sessionName,
			Kind:       "tmux",
			Status:     status,
			Command:    cmdStr,
			Cwd:        cwdPtr,
			PID:        pidPtr,
			UptimeText: upPtr,
			MemBytes:   memPtr,
			Detail:     latestLine,
			HasLogs:    true,
		})
	}
	return items
}

func collectSyncBanjirCron() domain.HostServiceInfo {
	cwd := "/home/deploy"
	base := domain.HostServiceInfo{
		ID:         "cron:sync-banjir",
		Name:       "sync-banjir",
		Kind:       "cron",
		Status:     "stopped",
		Command:    "*/15 * * * * curl -fsS http://127.0.0.1:40000/api/banjir/sync",
		Cwd:        &cwd,
		PID:        nil,
		UptimeText: nil,
		MemBytes:   nil,
		Detail:     "Cron log file not found",
		HasLogs:    false,
	}

	lines, mtime, err := readTailFromFile(syncBanjirLogPath, 8192, 6)
	if err != nil {
		return base
	}

	ageSec := time.Since(mtime).Seconds()
	if ageSec < 0 {
		ageSec = 0
	}
	up := "ran " + formatShortElapsed(ageSec) + " ago"
	latest := "Log is empty"
	if len(lines) > 0 {
		latest = lines[len(lines)-1]
		if len(latest) > 140 {
			latest = latest[:140]
		}
	}

	hasError := false
	startIdx := len(lines) - 2
	if startIdx < 0 {
		startIdx = 0
	}
	for _, l := range lines[startIdx:] {
		if cronErrorRe.MatchString(l) {
			hasError = true
			break
		}
	}

	status := "running"
	if len(lines) == 0 {
		status = "stopped"
	} else if hasError {
		status = "warning"
	}

	base.Status = status
	base.UptimeText = &up
	base.Detail = latest
	base.HasLogs = true
	return base
}

func collectHostDaemons(procs []procEntry) []domain.HostServiceInfo {
	var torProc, adbProc *procEntry
	for i := range procs {
		p := &procs[i]
		base := filepath.Base(p.args[0])
		if torProc == nil && base == "tor" {
			torProc = p
		}
		if adbProc == nil && base == "adb" && (strings.Contains(p.cmdline, "fork-server") || strings.Contains(p.cmdline, "5037")) {
			adbProc = p
		}
	}

	torSvc := domain.HostServiceInfo{
		ID:      "daemon:tor",
		Name:    "tor",
		Kind:    "daemon",
		Status:  "stopped",
		Command: "/usr/bin/tor --defaults-torrc /usr/share/tor/tor-service-defaults-torrc",
		Detail:  "Tor daemon process not running",
		HasLogs: false,
	}
	if torProc != nil {
		torReachable := probeTCP("172.17.0.1:9050", 800*time.Millisecond)
		p := torProc.pid
		torSvc.Status = "running"
		torSvc.Command = torProc.cmdline
		torSvc.PID = &p
		torSvc.MemBytes = torProc.memBytes
		if torProc.uptimeSec != nil {
			u := "up " + formatShortElapsed(*torProc.uptimeSec)
			torSvc.UptimeText = &u
		}
		if torReachable {
			torSvc.Detail = "SOCKS5 172.17.0.1:9050 reachable"
		} else {
			torSvc.Detail = "Daemon active (172.17.0.1:9050 bridge probe closed)"
		}
	}

	adbSvc := domain.HostServiceInfo{
		ID:      "daemon:adb",
		Name:    "adb",
		Kind:    "daemon",
		Status:  "stopped",
		Command: "adb -L tcp:5037 fork-server server",
		Detail:  "ADB server process not running",
		HasLogs: false,
	}
	if adbProc != nil {
		p := adbProc.pid
		adbSvc.Status = "running"
		adbSvc.Command = adbProc.cmdline
		adbSvc.PID = &p
		adbSvc.MemBytes = adbProc.memBytes
		if adbProc.uptimeSec != nil {
			u := "up " + formatShortElapsed(*adbProc.uptimeSec)
			adbSvc.UptimeText = &u
		}
		adbSvc.Detail = "Listening on tcp:5037"
	}

	return []domain.HostServiceInfo{torSvc, adbSvc}
}

type cpuSample struct {
	user   uint64
	system uint64
	idle   uint64
	total  uint64
}

var (
	neoliteCPUMu   sync.Mutex
	prevNeoliteCPU *cpuSample
)

func parseProcStatCPU(raw string) (cpuSample, bool) {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return cpuSample{}, false
		}
		parse := func(idx int) uint64 {
			if idx >= len(fields) {
				return 0
			}
			v, _ := strconv.ParseUint(fields[idx], 10, 64)
			return v
		}
		user := parse(1) + parse(2)                     // user + nice
		system := parse(3) + parse(6) + parse(7)        // system + irq + softirq
		idle := parse(4) + parse(5)                     // idle + iowait
		steal := parse(8)
		total := user + system + idle + steal
		if total == 0 {
			return cpuSample{}, false
		}
		return cpuSample{user: user, system: system, idle: idle, total: total}, true
	}
	return cpuSample{}, false
}

func computeCPUDelta(prev, curr cpuSample) (usagePct, userPct, sysPct *float64, ok bool) {
	if curr.total <= prev.total {
		return nil, nil, nil, false
	}
	totalDelta := float64(curr.total - prev.total)
	var idleDelta, userDelta, sysDelta float64
	if curr.idle > prev.idle {
		idleDelta = float64(curr.idle - prev.idle)
	}
	if curr.user > prev.user {
		userDelta = float64(curr.user - prev.user)
	}
	if curr.system > prev.system {
		sysDelta = float64(curr.system - prev.system)
	}
	clamp := func(v float64) float64 {
		r := math.Round(v*10) / 10
		if r < 0 {
			return 0
		}
		if r > 100 {
			return 100
		}
		return r
	}
	usage := clamp(((totalDelta - idleDelta) / totalDelta) * 100)
	u := clamp((userDelta / totalDelta) * 100)
	s := clamp((sysDelta / totalDelta) * 100)
	return &usage, &u, &s, true
}

func readLinuxCPUUsage(ctx context.Context) (usagePct, userPct, sysPct *float64) {
	raw1, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil, nil, nil
	}
	s1, ok := parseProcStatCPU(string(raw1))
	if !ok {
		return nil, nil, nil
	}

	neoliteCPUMu.Lock()
	prev := prevNeoliteCPU
	neoliteCPUMu.Unlock()

	if prev != nil {
		if u, us, sy, okDelta := computeCPUDelta(*prev, s1); okDelta {
			neoliteCPUMu.Lock()
			copyS := s1
			prevNeoliteCPU = &copyS
			neoliteCPUMu.Unlock()
			return u, us, sy
		}
	}

	// First run: short 150ms sample window so first telemetry has real CPU% immediately.
	select {
	case <-ctx.Done():
		return nil, nil, nil
	case <-time.After(150 * time.Millisecond):
	}
	raw2, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil, nil, nil
	}
	s2, ok2 := parseProcStatCPU(string(raw2))
	if !ok2 {
		return nil, nil, nil
	}
	neoliteCPUMu.Lock()
	copyS := s2
	prevNeoliteCPU = &copyS
	neoliteCPUMu.Unlock()

	u, us, sy, _ := computeCPUDelta(s1, s2)
	return u, us, sy
}

func CollectNeoliteLocal(ctx context.Context, dockerClient *docker.Client, sshHost string, sshPort int) domain.RemoteServerInfo {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	hostname := readHostHostname()

	memRaw, errMem := os.ReadFile("/proc/meminfo")
	loadRaw, errLoad := os.ReadFile("/proc/loadavg")
	uptimeRaw, errUp := os.ReadFile("/proc/uptime")
	if errMem != nil || errLoad != nil || errUp != nil {
		errStr := "unable to read /proc telemetry"
		if errMem != nil {
			errStr = errMem.Error()
		}
		return domain.RemoteServerInfo{
			Alias:        hostname,
			Host:         sshHost,
			Port:         sshPort,
			Reachable:    false,
			Error:        &errStr,
			Docker:       domain.DockerInventory{Target: "remote", Reachable: false, Error: &errStr, Containers: make([]domain.DockerContainerInfo, 0), CollectedAt: now},
			HostServices: make([]domain.HostServiceInfo, 0),
			Ports:        make([]domain.PortEntry, 0),
			CollectedAt:  now,
		}
	}

	memTotal, memUsed, swapTotal, swapUsed, memPct, swapPct := parseProcMeminfo(string(memRaw))

	var loadAvg *[3]float64
	loadFields := strings.Fields(string(loadRaw))
	if len(loadFields) >= 3 {
		l0, _ := strconv.ParseFloat(loadFields[0], 64)
		l1, _ := strconv.ParseFloat(loadFields[1], 64)
		l2, _ := strconv.ParseFloat(loadFields[2], 64)
		loadAvg = &[3]float64{l0, l1, l2}
	}

	var uptimeSec float64
	if upFields := strings.Fields(string(uptimeRaw)); len(upFields) > 0 {
		uptimeSec, _ = strconv.ParseFloat(upFields[0], 64)
	}
	upText := "up " + formatShortElapsed(uptimeSec)
	cores := runtime.NumCPU()
	latencyZero := 0
	cpuUsagePct, cpuUserPct, cpuSysPct := readLinuxCPUUsage(ctx)

	procs := scanHostProcesses(uptimeSec)
	tmuxItems := collectTmuxServices(ctx, procs)
	cronItem := collectSyncBanjirCron()
	daemonItems := collectHostDaemons(procs)
	hostServices := make([]domain.HostServiceInfo, 0, len(tmuxItems)+1+len(daemonItems))
	hostServices = append(hostServices, tmuxItems...)
	hostServices = append(hostServices, cronItem)
	hostServices = append(hostServices, daemonItems...)

	dockerInv := dockerClient.Collect(ctx, "remote")

	return domain.RemoteServerInfo{
		Alias:             hostname,
		Host:              sshHost,
		Port:              sshPort,
		Reachable:         true,
		LatencyMs:         &latencyZero,
		Error:             nil,
		Hostname:          &hostname,
		Kernel:            readKernelRelease(),
		UptimeText:        &upText,
		CPUCores:          &cores,
		CPUUsagePercent:   cpuUsagePct,
		CPUUserPercent:    cpuUserPct,
		CPUSystemPercent:  cpuSysPct,
		LoadAvg:           loadAvg,
		MemoryTotalBytes:  memTotal,
		MemoryUsedBytes:   memUsed,
		MemoryUsedPercent: memPct,
		SwapTotalBytes:    swapTotal,
		SwapUsedBytes:     swapUsed,
		SwapUsedPercent:   swapPct,
		Disk:              readRootDiskLinux(),
		Docker:            dockerInv,
		HostServices:      hostServices,
		Ports:             ports.BuildServerRegistry(sshPort, dockerInv, hostServices),
		CollectedAt:       now,
	}
}

func GetNeoliteHostServiceLogs(ctx context.Context, id string, tail int) (string, error) {
	if tail <= 0 {
		tail = 100
	}
	if tail < 10 {
		tail = 10
	}
	if tail > 300 {
		tail = 300
	}

	if id == "cron:sync-banjir" {
		lines, _, err := readTailFromFile(syncBanjirLogPath, 65536, tail)
		if err != nil {
			return "", err
		}
		return strings.Join(lines, "\n"), nil
	}

	if strings.HasPrefix(id, "tmux:") {
		sessionName := strings.TrimPrefix(id, "tmux:")
		if !tmuxSessionRe.MatchString(sessionName) {
			return "", fmt.Errorf("invalid tmux session name")
		}
		out, err := runCmdTimeout(
			ctx,
			5*time.Second,
			"su-exec",
			tmuxUIDGID,
			"tmux",
			"-S",
			tmuxSocket,
			"capture-pane",
			"-t",
			sessionName,
			"-p",
			"-S",
			fmt.Sprintf("-%d", tail),
		)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(out, "\r\n "), nil
	}

	return "", fmt.Errorf("logs are only available for tmux sessions and sync-banjir cron")
}
