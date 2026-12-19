package host

import (
	"context"
	"encoding/json"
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

	"opsdeck/internal/domain"
)

var (
	battPctRe    = regexp.MustCompile(`(\d+)%;\s*([^;]+);`)
	battSourceRe = regexp.MustCompile(`Now drawing from '([^']+)'`)
	vmPageSizeRe = regexp.MustCompile(`page size of (\d+) bytes`)
	topCPURe     = regexp.MustCompile(`CPU usage:\s*([\d.]+)%\s*user,\s*([\d.]+)%\s*sys,\s*([\d.]+)%\s*idle`)
)

func runMacCmd(ctx context.Context, timeout time.Duration, env []string, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func readMacMemory(ctx context.Context) (totalBytes uint64, usedBytes uint64, usedPct float64) {
	if out, err := runMacCmd(ctx, 2*time.Second, nil, "/usr/sbin/sysctl", "-n", "hw.memsize"); err == nil {
		totalBytes, _ = strconv.ParseUint(strings.TrimSpace(out), 10, 64)
	}
	if totalBytes == 0 {
		return 0, 0, 0
	}

	out, err := runMacCmd(ctx, 3*time.Second, nil, "/usr/bin/vm_stat")
	if err != nil {
		return totalBytes, 0, 0
	}

	pageSize := uint64(16384)
	if m := vmPageSizeRe.FindStringSubmatch(out); len(m) == 2 {
		if ps, err := strconv.ParseUint(m[1], 10, 64); err == nil && ps > 0 {
			pageSize = ps
		}
	}

	var active, wired, compressed uint64
	for _, line := range strings.Split(out, "\n") {
		if idx := strings.IndexByte(line, ':'); idx > 0 {
			label := strings.TrimSpace(line[:idx])
			valStr := strings.TrimSuffix(strings.TrimSpace(line[idx+1:]), ".")
			val, _ := strconv.ParseUint(valStr, 10, 64)
			switch label {
			case "Pages active":
				active = val
			case "Pages wired down":
				wired = val
			case "Pages occupied by compressor":
				compressed = val
			}
		}
	}

	usedBytes = (active + wired + compressed) * pageSize
	if usedBytes > totalBytes {
		usedBytes = totalBytes
	}
	usedPct = math.Round((float64(usedBytes)/float64(totalBytes))*1000) / 10
	return
}

func parseMacDFOutput(out, expectedMount, label string) *domain.DiskInfo {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return nil
	}
	cols := strings.Fields(lines[len(lines)-1])
	if len(cols) < 5 {
		return nil
	}
	if len(cols) >= 9 && expectedMount != "" {
		mountedOn := strings.Join(cols[8:], " ")
		if mountedOn != expectedMount {
			return nil
		}
	}
	blocks, err1 := strconv.ParseUint(cols[1], 10, 64)
	used, err2 := strconv.ParseUint(cols[2], 10, 64)
	avail, err3 := strconv.ParseUint(cols[3], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || blocks == 0 {
		return nil
	}
	capStr := strings.TrimSuffix(cols[4], "%")
	usedPct, errPct := strconv.ParseFloat(capStr, 64)
	totalBytes := blocks * 1024
	usedBytes := used * 1024
	availBytes := avail * 1024
	if expectedMount == "/" && totalBytes >= availBytes {
		// On macOS APFS, "/" only reports the sealed system snapshot in Used while
		// user data shares the same container under /System/Volumes/Data.
		usedBytes = totalBytes - availBytes
		usedPct = math.Round((float64(usedBytes)/float64(totalBytes))*1000) / 10
	} else if errPct != nil {
		usedPct = math.Round((float64(usedBytes)/float64(totalBytes))*1000) / 10
	}
	return &domain.DiskInfo{
		Mount:          expectedMount,
		Label:          label,
		TotalBytes:     totalBytes,
		UsedBytes:      usedBytes,
		AvailableBytes: availBytes,
		UsedPercent:    usedPct,
	}
}

func readMacDisk(ctx context.Context, mount, label string) *domain.DiskInfo {
	out, err := runMacCmd(ctx, 3*time.Second, nil, "/bin/df", "-k", mount)
	if err != nil {
		return nil
	}
	return parseMacDFOutput(out, mount, label)
}

func readMacExternalDisks(ctx context.Context) []domain.DiskInfo {
	entries, err := os.ReadDir("/Volumes")
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		if name == "Recovery" || name == "Preboot" || name == "VM" || strings.HasPrefix(name, "com.apple.TimeMachine.") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	disks := make([]domain.DiskInfo, 0, len(names))
	for _, name := range names {
		mount := filepath.Join("/Volumes", name)
		if info := readMacDisk(ctx, mount, name); info != nil {
			disks = append(disks, *info)
		}
	}
	return disks
}

// CollectMacDisks collects disk metrics for Macintosh HD ("/") and any mounted /Volumes/* drives.
func CollectMacDisks(ctx context.Context) []domain.DiskInfo {
	var (
		rootDisk *domain.DiskInfo
		extDisks []domain.DiskInfo
		wg       sync.WaitGroup
	)
	wg.Add(2)
	go func() { defer wg.Done(); rootDisk = readMacDisk(ctx, "/", "Macintosh HD") }()
	go func() { defer wg.Done(); extDisks = readMacExternalDisks(ctx) }()
	wg.Wait()

	disks := make([]domain.DiskInfo, 0, 1+len(extDisks))
	if rootDisk != nil {
		disks = append(disks, *rootDisk)
	}
	disks = append(disks, extDisks...)
	return disks
}

func readMacBattery(ctx context.Context) domain.BatteryInfo {
	out, err := runMacCmd(ctx, 3*time.Second, nil, "/usr/bin/pmset", "-g", "batt")
	if err != nil {
		return domain.BatteryInfo{Present: false, State: "Unknown", PowerSource: "Unknown"}
	}
	powerSource := "Unknown"
	if m := battSourceRe.FindStringSubmatch(out); len(m) == 2 {
		powerSource = m[1]
	}
	m := battPctRe.FindStringSubmatch(out)
	if len(m) < 3 {
		return domain.BatteryInfo{Present: false, State: "Unknown", PowerSource: powerSource}
	}
	pct, _ := strconv.ParseFloat(m[1], 64)
	if powerSource == "Unknown" {
		powerSource = "Battery"
	}
	return domain.BatteryInfo{
		Present:     true,
		Percent:     &pct,
		State:       strings.TrimSpace(m[2]),
		PowerSource: powerSource,
	}
}

func readMacNetwork(ctx context.Context, tailscaleBin string) domain.LocalNetworkInfo {
	var lanIP *string
	for _, iface := range []string{"en0", "en1"} {
		if out, err := runMacCmd(ctx, 2*time.Second, nil, "/usr/sbin/ipconfig", "getifaddr", iface); err == nil {
			if ip := strings.TrimSpace(out); ip != "" {
				lanIP = &ip
				break
			}
		}
	}
	if lanIP == nil {
		if ifaces, err := net.Interfaces(); err == nil {
			for _, ifc := range ifaces {
				if strings.HasPrefix(ifc.Name, "utun") || strings.HasPrefix(ifc.Name, "lo") || (ifc.Flags&net.FlagUp) == 0 {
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
	}

	tailscaleState := "Stopped"
	var tailscaleIP, tailscaleDNS *string
	if out, err := runMacCmd(ctx, 3*time.Second, nil, tailscaleBin, "status", "--json"); err == nil {
		var parsed struct {
			BackendState string   `json:"BackendState"`
			TailscaleIPs []string `json:"TailscaleIPs"`
			Self         *struct {
				DNSName string `json:"DNSName"`
			} `json:"Self"`
		}
		if json.Unmarshal([]byte(out), &parsed) == nil {
			if parsed.BackendState != "" {
				tailscaleState = parsed.BackendState
			}
			if tailscaleState == "Running" {
				for _, ip := range parsed.TailscaleIPs {
					if strings.Contains(ip, ".") {
						v := ip
						tailscaleIP = &v
						break
					}
				}
			}
			if parsed.Self != nil && parsed.Self.DNSName != "" {
				dns := strings.TrimSuffix(parsed.Self.DNSName, ".")
				tailscaleDNS = &dns
			}
		}
	}

	return domain.LocalNetworkInfo{
		LanIP:            lanIP,
		TailscaleIP:      tailscaleIP,
		TailscaleDNSName: tailscaleDNS,
		TailscaleState:   tailscaleState,
	}
}

func readMacUptimeAndLoad(ctx context.Context) (uptimeSec float64, load [3]float64) {
	if out, err := runMacCmd(ctx, 2*time.Second, nil, "/usr/sbin/sysctl", "-n", "kern.boottime"); err == nil {
		// format: { sec = 1765423456, usec = 0 } ...
		if idx := strings.Index(out, "sec = "); idx != -1 {
			sub := out[idx+6:]
			if comma := strings.IndexByte(sub, ','); comma != -1 {
				if sec, err := strconv.ParseInt(strings.TrimSpace(sub[:comma]), 10, 64); err == nil {
					diff := float64(time.Now().Unix() - sec)
					if diff > 0 {
						uptimeSec = diff
					}
				}
			}
		}
	}
	if out, err := runMacCmd(ctx, 2*time.Second, nil, "/usr/sbin/sysctl", "-n", "vm.loadavg"); err == nil {
		trimmed := strings.Trim(strings.TrimSpace(out), "{}")
		fields := strings.Fields(trimmed)
		if len(fields) >= 3 {
			l0, _ := strconv.ParseFloat(fields[0], 64)
			l1, _ := strconv.ParseFloat(fields[1], 64)
			l2, _ := strconv.ParseFloat(fields[2], 64)
			load = [3]float64{
				math.Round(l0*100) / 100,
				math.Round(l1*100) / 100,
				math.Round(l2*100) / 100,
			}
		}
	}
	return
}

func parseTopCPUUsage(out string) (usagePct, userPct, sysPct *float64) {
	matches := topCPURe.FindAllStringSubmatch(out, -1)
	if len(matches) == 0 {
		return nil, nil, nil
	}
	last := matches[len(matches)-1]
	u, err1 := strconv.ParseFloat(last[1], 64)
	s, err2 := strconv.ParseFloat(last[2], 64)
	idle, err3 := strconv.ParseFloat(last[3], 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, nil, nil
	}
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
	usageVal := round1(100 - idle)
	userVal := round1(u)
	sysVal := round1(s)
	return &usageVal, &userVal, &sysVal
}

func readMacCPUUsage(ctx context.Context) (usagePct, userPct, sysPct *float64) {
	out, err := runMacCmd(ctx, 4*time.Second, nil, "/usr/bin/top", "-l", "2", "-n", "0", "-s", "1")
	if err != nil {
		return nil, nil, nil
	}
	return parseTopCPUUsage(out)
}

func CollectLocalHostMac(ctx context.Context, tailscaleBin string) domain.LocalHostInfo {
	var (
		totalMem, usedMem uint64
		memPct            float64
		cpuUsagePct       *float64
		cpuUserPct        *float64
		cpuSysPct         *float64
		rootDisk          *domain.DiskInfo
		extDisks          []domain.DiskInfo
		battery           domain.BatteryInfo
		network           domain.LocalNetworkInfo
		chip              = "Apple Silicon"
		osVersion         = "macOS"
		model             = "Mac"
		uptimeSec         float64
		load              [3]float64
	)

	var wg sync.WaitGroup
	wg.Add(8)
	go func() { defer wg.Done(); totalMem, usedMem, memPct = readMacMemory(ctx) }()
	go func() { defer wg.Done(); cpuUsagePct, cpuUserPct, cpuSysPct = readMacCPUUsage(ctx) }()
	go func() { defer wg.Done(); rootDisk = readMacDisk(ctx, "/", "Macintosh HD") }()
	go func() { defer wg.Done(); extDisks = readMacExternalDisks(ctx) }()
	go func() { defer wg.Done(); battery = readMacBattery(ctx) }()
	go func() { defer wg.Done(); network = readMacNetwork(ctx, tailscaleBin) }()
	go func() { defer wg.Done(); uptimeSec, load = readMacUptimeAndLoad(ctx) }()
	go func() {
		defer wg.Done()
		if out, err := runMacCmd(ctx, 2*time.Second, nil, "/usr/sbin/sysctl", "-n", "machdep.cpu.brand_string"); err == nil && strings.TrimSpace(out) != "" {
			chip = strings.TrimSpace(out)
		}
		if out, err := runMacCmd(ctx, 2*time.Second, nil, "/usr/bin/sw_vers", "-productVersion"); err == nil && strings.TrimSpace(out) != "" {
			osVersion = "macOS " + strings.TrimSpace(out)
		}
		if out, err := runMacCmd(ctx, 2*time.Second, nil, "/usr/sbin/sysctl", "-n", "hw.model"); err == nil && strings.TrimSpace(out) != "" {
			model = strings.TrimSpace(out)
		}
	}()
	wg.Wait()

	disks := make([]domain.DiskInfo, 0, 1+len(extDisks))
	if rootDisk != nil {
		disks = append(disks, *rootDisk)
	}
	disks = append(disks, extDisks...)

	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "MacBook-Pro"
	}

	return domain.LocalHostInfo{
		Hostname:          hostname,
		Model:             model,
		Chip:              chip,
		OSVersion:         osVersion,
		UptimeSeconds:     uptimeSec,
		CPUCores:          runtime.NumCPU(),
		CPUUsagePercent:   cpuUsagePct,
		CPUUserPercent:    cpuUserPct,
		CPUSystemPercent:  cpuSysPct,
		LoadAvg:           load,
		MemoryTotalBytes:  totalMem,
		MemoryUsedBytes:   usedMem,
		MemoryUsedPercent: memPct,
		Disks:             disks,
		Battery:           battery,
		Network:           network,
		CollectedAt:       time.Now().UTC().Format(time.RFC3339Nano),
	}
}
