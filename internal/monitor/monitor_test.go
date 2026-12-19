package monitor

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"opsdeck/internal/backup"
	"opsdeck/internal/config"
	"opsdeck/internal/domain"
)

type mockBackupExec struct {
	clusterJSON []byte
}

func (m *mockBackupExec) Run(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
	if name == "rclone" && len(args) >= 2 && args[0] == "cat" {
		return m.clusterJSON, nil, nil
	}
	return nil, nil, nil
}

func TestDiskAlertCooldownFlappingEscalationAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cfg := config.ServerConfig{DataDir: dir}
	r := NewRunner(cfg, nil, nil, nil, nil, nil, nil, nil, nil)

	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	warn1 := domain.AlertItem{
		ID:       "local-disk-/",
		Severity: "warning",
		Source:   "local",
		Title:    "Storage Macintosh HD low (4.8 GB free)",
	}
	got := r.filterAlertsToNotify([]domain.AlertItem{warn1}, t0)
	if len(got) != 1 {
		t.Fatalf("expected initial disk warning to notify, got %d", len(got))
	}

	// Title numeric change within 12h must NOT re-notify.
	warn2 := domain.AlertItem{
		ID:       "local-disk-/",
		Severity: "warning",
		Source:   "local",
		Title:    "Storage Macintosh HD low (4.3 GB free)",
	}
	got = r.filterAlertsToNotify([]domain.AlertItem{warn2}, t0.Add(30*time.Minute))
	if len(got) != 0 {
		t.Fatalf("expected numeric fluctuation within 12h to stay suppressed, got %d", len(got))
	}

	// Brief recovery across 5 GB boundary and drop back within 12h must still resist flapping.
	_ = r.filterAlertsToNotify(nil, t0.Add(1*time.Hour))
	got = r.filterAlertsToNotify([]domain.AlertItem{warn1}, t0.Add(2*time.Hour))
	if len(got) != 0 {
		t.Fatalf("expected disk boundary flapping within 12h to stay suppressed, got %d", len(got))
	}

	// Restarting Runner must preserve persisted disk alert cooldown.
	rReloaded := NewRunner(cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	got = rReloaded.filterAlertsToNotify([]domain.AlertItem{warn1}, t0.Add(3*time.Hour))
	if len(got) != 0 {
		t.Fatalf("expected reloaded runner to honor persisted 12h cooldown, got %d", len(got))
	}

	// Severity escalation (warning -> critical) must fire immediately.
	crit := domain.AlertItem{
		ID:       "local-disk-/",
		Severity: "critical",
		Source:   "local",
		Title:    "Storage Macintosh HD low (1.6 GB free)",
	}
	got = rReloaded.filterAlertsToNotify([]domain.AlertItem{crit}, t0.Add(3*time.Hour+time.Minute))
	if len(got) != 1 || got[0].Severity != "critical" {
		t.Fatalf("expected critical escalation to fire immediately, got %+v", got)
	}

	// After 12h+ cooldown elapses, disk alert may notify again.
	got = rReloaded.filterAlertsToNotify([]domain.AlertItem{warn1}, t0.Add(12*time.Hour+time.Minute))
	if len(got) != 1 {
		t.Fatalf("expected disk alert to notify again after 12h cooldown, got %d", len(got))
	}

	// Non-disk alert still clears on recovery and re-notifies on a new incident.
	prStop := domain.AlertItem{
		ID:       "prbot-stopped",
		Severity: "critical",
		Source:   "prbot",
		Title:    "PR Bot stopped unexpectedly",
	}
	if g := rReloaded.filterAlertsToNotify([]domain.AlertItem{prStop}, t0.Add(13*time.Hour)); len(g) != 1 {
		t.Fatalf("expected non-disk alert to notify, got %d", len(g))
	}
	_ = rReloaded.filterAlertsToNotify(nil, t0.Add(13*time.Hour+time.Minute))
	if g := rReloaded.filterAlertsToNotify([]domain.AlertItem{prStop}, t0.Add(13*time.Hour+2*time.Minute)); len(g) != 1 {
		t.Fatalf("expected non-disk alert to re-notify after recovery, got %d", len(g))
	}
}

func TestBackupSLAAlertAndCooldown(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	staleState, _ := json.Marshal(backup.ClusterState{
		LastSuccessAt: now.Add(-40 * time.Hour).Format(time.RFC3339),
		LastRunner:    backup.RunnerBiznet,
		SnapshotID:    "abc12345",
	})
	exec := &mockBackupExec{clusterJSON: staleState}
	bm, err := backup.NewManager(backup.ManagerConfig{
		DataDir:  dir,
		Executor: exec,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	enabled := true
	rcloneConf := "[gdrive]\ntype = drive\n"
	if _, err := bm.UpdateConfig(backup.ConfigUpdateRequest{
		Enabled:    &enabled,
		RcloneConf: &rcloneConf,
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	r := NewRunner(config.ServerConfig{DataDir: dir}, nil, nil, nil, nil, nil, nil, nil, bm)
	alerts := r.collectBackupAlerts(context.Background(), now)
	if len(alerts) != 1 || alerts[0].ID != "backup-sla-overdue" {
		t.Fatalf("expected backup-sla-overdue alert, got %+v", alerts)
	}
	if url := alertTabURL(alerts[0].Source); url != "/?tab=backup" {
		t.Fatalf("expected /?tab=backup URL, got %q", url)
	}

	if sent := r.filterAlertsToNotify(alerts, now); len(sent) != 1 {
		t.Fatalf("expected initial SLA alert to notify, got %d", len(sent))
	}
	if sent := r.filterAlertsToNotify(alerts, now.Add(2*time.Hour)); len(sent) != 0 {
		t.Fatalf("expected SLA alert to respect 6h cooldown, got %d", len(sent))
	}
	if sent := r.filterAlertsToNotify(alerts, now.Add(6*time.Hour+time.Minute)); len(sent) != 1 {
		t.Fatalf("expected SLA alert to notify after 6h cooldown, got %d", len(sent))
	}

	// Fresh backup (<36h) clears alert.
	freshState, _ := json.Marshal(backup.ClusterState{
		LastSuccessAt: now.Add(-1 * time.Hour).Format(time.RFC3339),
		LastRunner:    backup.RunnerBiznet,
		SnapshotID:    "def67890",
	})
	exec.clusterJSON = freshState
	if cleared := r.collectBackupAlerts(context.Background(), now); len(cleared) != 0 {
		t.Fatalf("expected no SLA alert after fresh backup, got %+v", cleared)
	}
}

func TestPerDeviceDiskCooldownAndAlertLink(t *testing.T) {
	if !isDiskAlertID("device-disk-win-pc-C:\\") {
		t.Fatal("expected device-disk-* to be treated as disk alert for 12h cooldown")
	}
	al := domain.AlertItem{
		ID:       "device-disk-win-pc-C:\\",
		Severity: "warning",
		Source:   "device",
		DeviceID: "win-pc",
		Link:     "/?tab=devices&device=win-pc",
	}
	if got := alertURLForAlert(al); got != "/?tab=devices&device=win-pc" {
		t.Fatalf("unexpected alert URL: %q", got)
	}
}
