package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/alerts"
	"opsdeck/internal/backup"
	"opsdeck/internal/cache"
	"opsdeck/internal/config"
	"opsdeck/internal/devices"
	"opsdeck/internal/docker"
	"opsdeck/internal/domain"
	"opsdeck/internal/github"
	"opsdeck/internal/host"
	"opsdeck/internal/prbot"
	"opsdeck/internal/push"
)

const (
	alertCooldown       = 15 * time.Minute
	diskAlertCooldown   = 12 * time.Hour
	backupAlertCooldown = 6 * time.Hour
	tickInterval        = 30 * time.Second
	githubInterval      = 60 * time.Second
	initialDelay        = 10 * time.Second
)

func alertTabURL(source string) string {
	switch source {
	case "prbot":
		return "/?tab=prbot"
	case "server":
		return "/?tab=devices&device=neolite"
	case "local", "docker":
		return "/?tab=devices&device=macbook"
	case "backup":
		return "/?tab=backup"
	default:
		return "/"
	}
}

func alertURLForAlert(al domain.AlertItem) string {
	if strings.TrimSpace(al.Link) != "" {
		return al.Link
	}
	if strings.TrimSpace(al.DeviceID) != "" {
		return "/?tab=devices&device=" + al.DeviceID
	}
	return alertTabURL(al.Source)
}

type Runner struct {
	cfg          config.ServerConfig
	store        *cache.Store
	hub          *agenthub.Hub
	devStore     *devices.Store
	remoteDocker *docker.Client
	ghClient     *github.Client
	ghWatcher    *github.Watcher
	prClient     *prbot.Client
	pushMgr      *push.Manager
	backupMgr    *backup.Manager

	lastSent    map[string]time.Time
	lastGHCheck time.Time
	statePath   string
}

func NewRunner(
	cfg config.ServerConfig,
	store *cache.Store,
	hub *agenthub.Hub,
	remoteDocker *docker.Client,
	ghClient *github.Client,
	ghWatcher *github.Watcher,
	prClient *prbot.Client,
	pushMgr *push.Manager,
	backupMgr *backup.Manager,
) *Runner {
	statePath := ""
	if strings.TrimSpace(cfg.DataDir) != "" {
		statePath = filepath.Join(cfg.DataDir, "alert-state.json")
	}
	r := &Runner{
		cfg:          cfg,
		store:        store,
		hub:          hub,
		remoteDocker: remoteDocker,
		ghClient:     ghClient,
		ghWatcher:    ghWatcher,
		prClient:     prClient,
		pushMgr:      pushMgr,
		backupMgr:    backupMgr,
		lastSent:     make(map[string]time.Time),
		statePath:    statePath,
	}
	r.loadAlertState()
	return r
}

func (r *Runner) SetDeviceStore(devStore *devices.Store) {
	r.devStore = devStore
}

func (r *Runner) Start(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(initialDelay):
		}

		r.tick(ctx)

		ticker := time.NewTicker(tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.tick(ctx)
			}
		}
	}()
}

func (r *Runner) tick(ctx context.Context) {
	if r.pushMgr.GetSubscriptionCount() == 0 {
		return
	}

	now := time.Now()
	doGitHub := r.lastGHCheck.IsZero() || now.Sub(r.lastGHCheck) >= githubInterval
	if doGitHub {
		r.lastGHCheck = now
	}

	agentStatus := r.hub.Status()
	snap := r.hub.Snapshot()

	var remote *domain.RemoteServerInfo
	if remVal, err := cache.Get(r.store, "remote:neolite", 8*time.Second, false, func() (domain.RemoteServerInfo, error) {
		return host.CollectNeoliteLocal(ctx, r.remoteDocker, r.cfg.SSHHost, r.cfg.SSHPort), nil
	}); err == nil {
		remote = &remVal
	}

	var prSummary *domain.PrAutomationSummary
	if r.prClient != nil && r.prClient.IsEnabled() {
		if prVal, err := cache.Get(r.store, "pr:summary", 15*time.Second, false, func() (domain.PrAutomationSummary, error) {
			s := r.prClient.CollectSummary(ctx, false)
			s.Enabled = true
			return s, nil
		}); err == nil {
			prVal.Enabled = true
			prSummary = &prVal
		}
	}

	if doGitHub {
		if ghSummary, err := cache.Get(r.store, "github:summary", 55*time.Second, false, func() (domain.GitHubSummary, error) {
			return r.ghClient.Collect(ctx), nil
		}); err == nil {
			if werr := r.ghWatcher.ProcessAndPush(ctx, r.ghClient, ghSummary, r.pushMgr); werr != nil {
				log.Printf("[monitor] github watcher failed: %v", werr)
			}
		}
	}

	var activeAlerts []domain.AlertItem
	if r.devStore != nil {
		if devs, derr := r.devStore.ListDevices(ctx); derr == nil {
			managed := make([]domain.ManagedDevice, 0, len(devs))
			for _, d := range devs {
				managed = append(managed, agenthub.BuildManagedDevice(d, r.hub, remote, false))
			}
			activeAlerts = alerts.ComputeForDevices(managed, prSummary)
		}
	}
	if activeAlerts == nil {
		activeAlerts = alerts.Compute(snap.Host, snap.Docker, remote, prSummary, agentStatus.Connected)
	}
	activeAlerts = append(activeAlerts, r.collectBackupAlerts(ctx, now)...)
	toSend := r.filterAlertsToNotify(activeAlerts, now)

	for _, al := range toSend {
		if _, err := r.pushMgr.SendToAll(push.Payload{
			Title: "OpsDeck: " + al.Title,
			Body:  al.Detail,
			Tag:   al.ID,
			URL:   alertURLForAlert(al),
		}); err != nil {
			log.Printf("[monitor] push failed: %v", err)
		}
	}
}

func (r *Runner) collectBackupAlerts(ctx context.Context, now time.Time) []domain.AlertItem {
	if r.backupMgr == nil {
		return nil
	}
	cfg := r.backupMgr.Store().Config()
	if !cfg.Enabled {
		return nil
	}
	var readErr error
	if r.backupMgr.Store().HasRcloneConfig() {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, readErr = r.backupMgr.ReadClusterState(rctx)
		cancel()
	}
	overdue, hours := r.backupMgr.CheckSLA(now)
	if !overdue {
		return nil
	}
	// If Drive could not be reached and we have no cached timestamp yet, wait before alerting.
	if readErr != nil && hours == nil {
		return nil
	}
	detail := "No successful offsite backup has been recorded yet."
	if hours != nil {
		detail = fmt.Sprintf("Last successful offsite backup was %.1f hours ago (SLA threshold: 36h).", *hours)
	}
	return []domain.AlertItem{{
		ID:       "backup-sla-overdue",
		Severity: "critical",
		Source:   "backup",
		Title:    "Offsite backup SLA overdue (>36h)",
		Detail:   detail,
	}}
}

func isDiskAlertID(id string) bool {
	return strings.HasPrefix(id, "local-disk-") || strings.HasPrefix(id, "remote-disk-") || strings.HasPrefix(id, "device-disk-")
}

func cooldownForAlert(al domain.AlertItem) time.Duration {
	if isDiskAlertID(al.ID) {
		return diskAlertCooldown
	}
	if al.ID == "backup-sla-overdue" {
		return backupAlertCooldown
	}
	return alertCooldown
}

func alertFingerprint(al domain.AlertItem) string {
	return al.ID + "::" + al.Severity
}

func (r *Runner) filterAlertsToNotify(activeAlerts []domain.AlertItem, now time.Time) []domain.AlertItem {
	activeFingerprints := make(map[string]bool, len(activeAlerts))
	toSend := make([]domain.AlertItem, 0, len(activeAlerts))
	changed := false

	for _, al := range activeAlerts {
		fp := alertFingerprint(al)
		activeFingerprints[fp] = true
		cd := cooldownForAlert(al)
		if prev, ok := r.lastSent[fp]; ok && now.Sub(prev) < cd {
			continue
		}
		r.lastSent[fp] = now
		changed = true
		toSend = append(toSend, al)
	}

	for fp, prev := range r.lastSent {
		idPart := fp
		if idx := strings.Index(fp, "::"); idx >= 0 {
			idPart = fp[:idx]
		}
		if isDiskAlertID(idPart) {
			if now.Sub(prev) >= diskAlertCooldown {
				delete(r.lastSent, fp)
				changed = true
			}
			continue
		}
		if !activeFingerprints[fp] {
			delete(r.lastSent, fp)
			changed = true
		}
	}

	if changed {
		r.saveAlertState()
	}
	return toSend
}

func (r *Runner) loadAlertState() {
	if r.statePath == "" {
		return
	}
	raw, err := os.ReadFile(r.statePath)
	if err != nil {
		return
	}
	var saved map[string]time.Time
	if err := json.Unmarshal(raw, &saved); err != nil {
		return
	}
	for k, v := range saved {
		r.lastSent[k] = v
	}
}

func (r *Runner) saveAlertState() {
	if r.statePath == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(r.statePath), 0o755); err != nil {
		return
	}
	raw, err := json.Marshal(r.lastSent)
	if err != nil {
		return
	}
	tmp := r.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, r.statePath)
}
