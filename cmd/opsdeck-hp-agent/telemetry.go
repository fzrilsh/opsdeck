package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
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
	svLineRe       = regexp.MustCompile(`^(run|down|want up|want down|paused):\s+([^:]+):\s+(.*)$`)
	svPIDRe        = regexp.MustCompile(`\(pid\s+(\d+)\)`)
	svSecsRe       = regexp.MustCompile(`(\d+)s(?:\s*;|$)`)
	uptimeDaysRe   = regexp.MustCompile(`up\s+(?:(\d+)\s+days?,\s*)?(?:(\d+):(\d+)|(\d+)\s+min)`)
)

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func parseMemInfo(r io.Reader) (totalBytes, usedBytes uint64, usedPct float64) {
	vals := make(map[string]uint64)
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		vals[key] = kb * 1024
	}
	total := vals["MemTotal"]
	if total == 0 {
		return 0, 0, 0
	}
	avail, hasAvail := vals["MemAvailable"]
	if !hasAvail {
		avail = vals["MemFree"] + vals["Buffers"] + vals["Cached"]
	}
	if avail > total {
		avail = total
	}
	used := total - avail
	pct := round1(float64(used) * 100 / float64(total))
	return total, used, pct
}

func parseUptimeOutput(out string) (float64, bool) {
	m := uptimeDaysRe.FindStringSubmatch(strings.TrimSpace(out))
	if len(m) == 0 {
		return 0, false
	}
	var totalSecs float64
	if m[1] != "" {
		if days, err := strconv.Atoi(m[1]); err == nil {
			totalSecs += float64(days) * 86400
		}
	}
	if m[2] != "" && m[3] != "" {
		hrs, _ := strconv.Atoi(m[2])
		mins, _ := strconv.Atoi(m[3])
		totalSecs += float64(hrs*3600 + mins*60)
	} else if m[4] != "" {
		mins, _ := strconv.Atoi(m[4])
		totalSecs += float64(mins * 60)
	}
	return totalSecs, totalSecs > 0
}

func readUptimeSeconds(ctx context.Context) float64 {
	if secs, ok := sysUptimeSeconds(); ok && secs > 0 {
		return secs
	}
	if raw, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) > 0 {
			if v, perr := strconv.ParseFloat(fields[0], 64); perr == nil && v > 0 {
				return v
			}
		}
	}
	uctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(uctx, "uptime").Output()
	if err == nil {
		if secs, ok := parseUptimeOutput(string(out)); ok {
			return secs
		}
	}
	return 0
}

func readStorageDisk(srvDir string) *domain.DiskInfo {
	total, used, avail, ok := statfsBytes(srvDir)
	if !ok || total == 0 {
		return nil
	}
	pct := round1(float64(used) * 100 / float64(total))
	return &domain.DiskInfo{
		Mount:          srvDir,
		Label:          "~/srv",
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: avail,
		UsedPercent:    pct,
	}
}

func parseSVStatusOutput(out string) []domain.StandbyServiceStatus {
	var list []domain.StandbyServiceStatus
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		// Ignore secondary "; run: log: ..." trailing part when matching prefix, keep short detail
		mainPart := line
		if idx := strings.Index(mainPart, ";"); idx >= 0 {
			mainPart = strings.TrimSpace(mainPart[:idx])
		}
		m := svLineRe.FindStringSubmatch(mainPart)
		if len(m) == 0 {
			continue
		}
		rawState := m[1]
		state := "unknown"
		if rawState == "run" {
			state = "run"
		} else if rawState == "down" || rawState == "paused" {
			state = "down"
		}
		svcName := filepath.Base(strings.TrimSpace(m[2]))
		rest := strings.TrimSpace(m[3])

		item := domain.StandbyServiceStatus{
			Name:   svcName,
			State:  state,
			Detail: rest,
		}
		if pm := svPIDRe.FindStringSubmatch(rest); len(pm) == 2 {
			if pid, err := strconv.Atoi(pm[1]); err == nil && pid > 0 {
				item.PID = &pid
			}
		}
		if sm := svSecsRe.FindStringSubmatch(rest); len(sm) == 2 {
			if secs, err := strconv.ParseInt(sm[1], 10, 64); err == nil && secs >= 0 {
				item.UptimeSeconds = &secs
			}
		}
		list = append(list, item)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Name < list[j].Name
	})
	return list
}

func collectRunitServices(ctx context.Context, serviceDir string) []domain.StandbyServiceStatus {
	entries, err := os.ReadDir(serviceDir)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.IsDir() {
			continue
		}
		dirs = append(dirs, filepath.Join(serviceDir, name))
	}
	if len(dirs) == 0 {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append([]string{"status"}, dirs...)
	cmd := exec.CommandContext(sctx, "sv", args...)
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	_ = cmd.Run() // `sv status` may return non-zero if a service is down while still printing all lines
	return parseSVStatusOutput(combined.String())
}

func runHTTPHealthCheck(ctx context.Context, client *http.Client, name, urlStr string) domain.StandbyHealthCheck {
	started := time.Now()
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return domain.StandbyHealthCheck{
			Name:      name,
			Target:    urlStr,
			Healthy:   false,
			LatencyMs: time.Since(started).Milliseconds(),
			Detail:    err.Error(),
		}
	}
	resp, err := client.Do(req)
	latency := time.Since(started).Milliseconds()
	if err != nil {
		return domain.StandbyHealthCheck{
			Name:      name,
			Target:    urlStr,
			Healthy:   false,
			LatencyMs: latency,
			Detail:    err.Error(),
		}
	}
	_ = resp.Body.Close()
	code := resp.StatusCode
	healthy := code >= 200 && code < 400
	detail := fmt.Sprintf("HTTP %d", code)
	return domain.StandbyHealthCheck{
		Name:       name,
		Target:     urlStr,
		Healthy:    healthy,
		StatusCode: &code,
		LatencyMs:  latency,
		Detail:     detail,
	}
}

func runPGHealthCheck(ctx context.Context, pgHost string, pgPort int) domain.StandbyHealthCheck {
	started := time.Now()
	target := fmt.Sprintf("%s:%d", pgHost, pgPort)
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(pctx, "pg_isready", "-h", pgHost, "-p", strconv.Itoa(pgPort)).CombinedOutput()
	latency := time.Since(started).Milliseconds()
	detail := strings.TrimSpace(string(out))
	if err != nil {
		if detail == "" {
			detail = err.Error()
		}
		return domain.StandbyHealthCheck{
			Name:      "postgresql",
			Target:    target,
			Healthy:   false,
			LatencyMs: latency,
			Detail:    detail,
		}
	}
	return domain.StandbyHealthCheck{
		Name:      "postgresql",
		Target:    target,
		Healthy:   true,
		LatencyMs: latency,
		Detail:    detail,
	}
}

func collectHealthChecks(ctx context.Context, localHTTP *http.Client, pgHost string, pgPort int) []domain.StandbyHealthCheck {
	checks := make([]domain.StandbyHealthCheck, 4)
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		checks[0] = runHTTPHealthCheck(ctx, localHTTP, "portfolio", "http://127.0.0.1:8081/")
	}()
	go func() {
		defer wg.Done()
		checks[1] = runHTTPHealthCheck(ctx, localHTTP, "whanjir-backend", "http://127.0.0.1:3002/health")
	}()
	go func() {
		defer wg.Done()
		checks[2] = runHTTPHealthCheck(ctx, localHTTP, "pkt-mail-relay", "http://127.0.0.1:8080/healthz")
	}()
	go func() {
		defer wg.Done()
		checks[3] = runPGHealthCheck(ctx, pgHost, pgPort)
	}()
	wg.Wait()
	return checks
}

func readFlagFile(p string) (bool, string) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return false, ""
	}
	return true, strings.TrimSpace(string(raw))
}

func readFailoverState(srvDir string) domain.StandbyFailoverState {
	stateDir := filepath.Join(srvDir, "state")
	fa, faSince := readFlagFile(filepath.Join(stateDir, "failover.active"))
	dirty, dirtySince := readFlagFile(filepath.Join(stateDir, "db-dirty.lock"))
	mode := "standby"
	if fa {
		mode = "active"
	}
	return domain.StandbyFailoverState{
		FailoverActive: fa,
		FailoverSince:  faSince,
		DBDirtyLock:    dirty,
		DBDirtySince:   dirtySince,
		Mode:           mode,
	}
}

func detectHostname(fallback string) string {
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" && h != "localhost" {
		return strings.TrimSpace(h)
	}
	return fallback
}

func detectAndroidOSVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "getprop", "ro.build.version.release").Output(); err == nil {
		ver := strings.TrimSpace(string(out))
		if ver != "" {
			return "Android " + ver + " (Termux)"
		}
	}
	return "Android (Termux)"
}

func collectStandbySnapshot(ctx context.Context, cfg HPConfig, localHTTP *http.Client, syncMgr *SyncManager) domain.StandbyDeviceSnapshot {
	var memTotal, memUsed uint64
	var memPct float64
	if f, err := os.Open("/proc/meminfo"); err == nil {
		memTotal, memUsed, memPct = parseMemInfo(f)
		_ = f.Close()
	}

	var syncStatus domain.StandbySyncStatus
	if syncMgr != nil {
		syncStatus = syncMgr.Status()
	}

	return domain.StandbyDeviceSnapshot{
		DeviceID:          cfg.DeviceID,
		Label:             cfg.DeviceLabel,
		Hostname:          detectHostname(cfg.DeviceID),
		OSVersion:         detectAndroidOSVersion(),
		Arch:              runtime.GOARCH,
		UptimeSeconds:     readUptimeSeconds(ctx),
		MemoryTotalBytes:  memTotal,
		MemoryUsedBytes:   memUsed,
		MemoryUsedPercent: memPct,
		Storage:           readStorageDisk(cfg.SrvDir),
		Services:          collectRunitServices(ctx, cfg.ServiceDir),
		HealthChecks:      collectHealthChecks(ctx, localHTTP, cfg.PGHost, cfg.PGPort),
		Failover:          readFailoverState(cfg.SrvDir),
		Sync:              syncStatus,
		CollectedAt:       time.Now().UTC().Format(time.RFC3339Nano),
	}
}
