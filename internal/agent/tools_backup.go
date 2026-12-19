package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/backup"
)

func registerBackupAndStandbyTools(reg *ToolRegistry, deps BuiltinDeps) {
	// Read-only: 1. get_backup_status
	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_backup_status",
		Description: "Get live offsite backup pipeline state, _cluster_state.json, sanitized config (rootPath, scheduleTime, retention, excludes, hpBwLimit, hasRcloneConfig), keyFingerprint, recoveryKeyDownloaded, and SLA overdue status.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
		if deps.Backup == nil {
			return "", errors.New("offsite backup manager unavailable")
		}
		st := deps.Backup.Status(ctx)
		return mustJSON(st), nil
	})

	// Read-only: 2. list_backup_snapshots
	reg.RegisterBuiltin(ToolSpec{
		Name:        "list_backup_snapshots",
		Description: "List restic offsite backup snapshots with optional limit (default 15), runner ('biznet' or 'oppo-a58'), and tag filters.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"limit": {"type": "integer", "description": "Maximum snapshots to return (default 15)"},
				"runner": {"type": "string", "description": "Optional runner filter: 'biznet' or 'oppo-a58'"},
				"tag": {"type": "string", "description": "Optional restic tag filter"}
			}
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		if deps.Backup == nil {
			return "", errors.New("offsite backup manager unavailable")
		}
		var p struct {
			Limit  int    `json:"limit"`
			Runner string `json:"runner"`
			Tag    string `json:"tag"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return "", err
			}
		}
		if p.Limit <= 0 {
			p.Limit = 15
		}
		runner := strings.ToLower(strings.TrimSpace(p.Runner))
		if runner != "" && runner != backup.RunnerBiznet && runner != backup.RunnerOppoA58 {
			return "", errors.New("runner must be 'biznet' or 'oppo-a58'")
		}
		snaps, err := deps.Backup.ListSnapshots(ctx, backup.SnapshotFilter{
			Limit:  p.Limit,
			Runner: runner,
			Tag:    strings.TrimSpace(p.Tag),
		})
		if err != nil {
			if errors.Is(err, backup.ErrRepoNotInitialized) {
				return mustCompactJSON(map[string]any{
					"count":           0,
					"repoInitialized": false,
					"snapshots":       []backup.SnapshotInfo{},
					"message":         "Restic repository is not initialized yet. Run Init Repo first.",
				}), nil
			}
			return "", err
		}
		if snaps == nil {
			snaps = []backup.SnapshotInfo{}
		}
		return mustCompactJSON(map[string]any{
			"count":           len(snaps),
			"repoInitialized": true,
			"snapshots":       snaps,
		}), nil
	})

	// Read-only: 3. get_standby_status
	reg.RegisterBuiltin(ToolSpec{
		Name:        "get_standby_status",
		Description: "Get detailed OPPO A58 standby node status: connected state, RAM, ~/srv storage, 4 service health checks, failover.active, db-dirty.lock, and last Biznet-to-HP sync.",
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(_ context.Context, _ string, _ json.RawMessage) (string, error) {
		if deps.Hub == nil {
			return "", errors.New("agent hub unavailable")
		}
		return mustJSON(buildStandbyDetailMap(deps)), nil
	})

	// Action: 4. trigger_offsite_backup
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "trigger_offsite_backup",
		Description:          "Trigger an offsite backup run on 'auto', 'biznet', or 'oppo-a58'. Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"runner": {"type": "string", "description": "Target runner: 'auto' (default), 'biznet', or 'oppo-a58'"}
			}
		}`),
	}, func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
		var p struct {
			Runner string `json:"runner"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return "", err
			}
		}
		runner := strings.ToLower(strings.TrimSpace(p.Runner))
		if runner == "" {
			runner = backup.RunnerAuto
		}
		switch runner {
		case backup.RunnerOppoA58:
			if deps.Hub == nil {
				return "", errors.New("agent hub unavailable")
			}
			data, err := deps.Hub.SendCommandToDevice(
				agenthub.DefaultStandbyDeviceID,
				agenthub.CommandPayload{Kind: "backup_now"},
				20*time.Second,
			)
			if err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"ok":         true,
				"runner":     backup.RunnerOppoA58,
				"dispatched": true,
				"response":   decodeJSONOrString(data),
			}), nil
		case backup.RunnerAuto, backup.RunnerBiznet:
			if deps.Backup == nil {
				return "", errors.New("offsite backup manager unavailable")
			}
			st, err := deps.Backup.TriggerBackup(ctx)
			if err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"ok":       true,
				"runner":   backup.RunnerBiznet,
				"pipeline": st,
			}), nil
		default:
			return "", errors.New("runner must be 'auto', 'biznet', or 'oppo-a58'")
		}
	})

	// Action: 5. verify_backup_integrity
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "verify_backup_integrity",
		Description:          "Verify restic offsite backup repository integrity (restic check --read-data-subset=5%). Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
		if deps.Backup == nil {
			return "", errors.New("offsite backup manager unavailable")
		}
		res, err := deps.Backup.VerifyIntegrity(ctx)
		if err != nil {
			return "", err
		}
		return mustJSON(res), nil
	})

	// Action: 6. trigger_standby_sync
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "trigger_standby_sync",
		Description:          "Trigger an immediate Biznet-to-OPPO-A58 standby sync (sync_now). Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(_ context.Context, _ string, _ json.RawMessage) (string, error) {
		if deps.Hub == nil {
			return "", errors.New("agent hub unavailable")
		}
		data, err := deps.Hub.SendCommandToDevice(
			agenthub.DefaultStandbyDeviceID,
			agenthub.CommandPayload{Kind: "sync_now"},
			15*time.Second,
		)
		if err != nil {
			return "", err
		}
		return mustJSON(map[string]any{
			"ok":       true,
			"deviceId": agenthub.DefaultStandbyDeviceID,
			"kind":     "sync_now",
			"result":   decodeJSONOrString(data),
		}), nil
	})

	// Action: 7. update_backup_config
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "update_backup_config",
		Description:          "Update offsite backup settings (rootPath, scheduleTime, keepDaily, keepWeekly, keepMonthly, excludes, hpBwLimit, enabled, timezone, weeklyVerifyDay) and push sync_backup_config to oppo-a58 if online. Never accepts or outputs rcloneConf or RESTIC_PASSWORD. Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"enabled": {"type": "boolean", "description": "Enable or disable scheduled offsite backups"},
				"rootPath": {"type": "string", "description": "rclone destination in <remote>:<path> format"},
				"scheduleTime": {"type": "string", "description": "Daily backup time in HH:MM (24-hour)"},
				"timezone": {"type": "string", "description": "IANA timezone, e.g. Asia/Jakarta"},
				"keepDaily": {"type": "integer", "description": "Daily snapshots to retain (1-365)"},
				"keepWeekly": {"type": "integer", "description": "Weekly snapshots to retain (0-104)"},
				"keepMonthly": {"type": "integer", "description": "Monthly snapshots to retain (0-60)"},
				"excludes": {"type": "array", "items": {"type": "string"}, "description": "Exclude glob patterns"},
				"hpBwLimit": {"type": "string", "description": "OPPO A58 upload bandwidth limit (e.g. '2M', '500K', 'off')"},
				"weeklyVerifyDay": {"type": "string", "description": "Weekday for integrity check (e.g. 'Sunday')"}
			}
		}`),
	}, func(_ context.Context, _ string, raw json.RawMessage) (string, error) {
		if deps.Backup == nil {
			return "", errors.New("offsite backup manager unavailable")
		}
		if len(raw) > 0 {
			var rawKeys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &rawKeys); err != nil {
				return "", err
			}
			for k := range rawKeys {
				lk := strings.ToLower(strings.TrimSpace(k))
				if lk == "rcloneconf" || lk == "rclone_conf" || lk == "resticpassword" || lk == "restic_password" {
					return "", errors.New("secret credentials (rcloneConf, RESTIC_PASSWORD) are never accepted by agent tools; manage them in OpsDeck Backup Settings UI")
				}
			}
		}

		var p struct {
			Enabled         *bool     `json:"enabled"`
			RootPath        *string   `json:"rootPath"`
			ScheduleTime    *string   `json:"scheduleTime"`
			Timezone        *string   `json:"timezone"`
			KeepDaily       *int      `json:"keepDaily"`
			KeepWeekly      *int      `json:"keepWeekly"`
			KeepMonthly     *int      `json:"keepMonthly"`
			Excludes        *[]string `json:"excludes"`
			HPBwLimit       *string   `json:"hpBwLimit"`
			WeeklyVerifyDay *string   `json:"weeklyVerifyDay"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return "", err
			}
		}

		req := backup.ConfigUpdateRequest{
			Enabled:         p.Enabled,
			RootPath:        p.RootPath,
			ScheduleTime:    p.ScheduleTime,
			Timezone:        p.Timezone,
			Excludes:        p.Excludes,
			HPBwLimit:       p.HPBwLimit,
			WeeklyVerifyDay: p.WeeklyVerifyDay,
		}
		if p.KeepDaily != nil || p.KeepWeekly != nil || p.KeepMonthly != nil {
			ret := deps.Backup.Store().Config().Retention
			if p.KeepDaily != nil {
				ret.KeepDaily = *p.KeepDaily
			}
			if p.KeepWeekly != nil {
				ret.KeepWeekly = *p.KeepWeekly
			}
			if p.KeepMonthly != nil {
				ret.KeepMonthly = *p.KeepMonthly
			}
			req.Retention = &ret
		}

		updated, err := deps.Backup.UpdateConfig(req)
		if err != nil {
			return "", err
		}

		syncedToHP := false
		var syncErr string
		if deps.Hub != nil && deps.Hub.DeviceStatus(agenthub.DefaultStandbyDeviceID).Connected {
			if _, err := deps.Hub.SendCommandToDevice(
				agenthub.DefaultStandbyDeviceID,
				agenthub.CommandPayload{Kind: "sync_backup_config"},
				15*time.Second,
			); err != nil {
				syncErr = err.Error()
			} else {
				syncedToHP = true
			}
		}

		res := map[string]any{
			"status":          updated,
			"syncedToOppoA58": syncedToHP,
		}
		if syncErr != "" {
			res["syncError"] = syncErr
		}
		return mustJSON(res), nil
	})

	// Action: 8. prune_backup_snapshots
	reg.RegisterBuiltin(ToolSpec{
		Name:                 "prune_backup_snapshots",
		Description:          "Prune expired offsite backup snapshots using the configured retention policy (restic forget --prune). Requires user confirmation.",
		RequiresConfirmation: true,
		ParametersSchema: json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
	}, func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
		if deps.Backup == nil {
			return "", errors.New("offsite backup manager unavailable")
		}
		res, err := deps.Backup.PruneNow(ctx)
		if err != nil {
			return "", err
		}
		return mustJSON(res), nil
	})
}

func buildStandbyCompactSummary(deps BuiltinDeps) map[string]any {
	if deps.Hub == nil {
		return map[string]any{
			"id":     agenthub.DefaultStandbyDeviceID,
			"label":  "OPPO A58 Standby",
			"online": false,
		}
	}
	info := deps.Hub.StandbyInfo(agenthub.DefaultStandbyDeviceID)
	out := map[string]any{
		"id":         info.DeviceID,
		"label":      info.Label,
		"online":     info.Connected,
		"lastSeenAt": info.LastSeenAt,
	}
	if info.Snapshot != nil {
		out["memoryTotalBytes"] = info.Snapshot.MemoryTotalBytes
		out["memoryUsedBytes"] = info.Snapshot.MemoryUsedBytes
		out["memoryUsedPercent"] = info.Snapshot.MemoryUsedPercent
		out["srvStorage"] = info.Snapshot.Storage
		out["failover"] = info.Snapshot.Failover
		out["sync"] = map[string]any{
			"running":       info.Snapshot.Sync.Running,
			"state":         info.Snapshot.Sync.State,
			"lastSuccessAt": info.Snapshot.Sync.LastSuccessAt,
		}
	}
	return out
}

func buildStandbyDetailMap(deps BuiltinDeps) map[string]any {
	if deps.Hub == nil {
		return map[string]any{
			"deviceId":          agenthub.DefaultStandbyDeviceID,
			"label":             "OPPO A58 Standby",
			"connected":         false,
			"online":            false,
			"snapshotAvailable": false,
		}
	}
	info := deps.Hub.StandbyInfo(agenthub.DefaultStandbyDeviceID)
	out := map[string]any{
		"deviceId":   info.DeviceID,
		"label":      info.Label,
		"connected":  info.Connected,
		"online":     info.Connected,
		"lastSeenAt": info.LastSeenAt,
	}
	if info.Snapshot == nil {
		out["snapshotAvailable"] = false
		return out
	}
	snap := info.Snapshot
	out["snapshotAvailable"] = true
	out["hostname"] = snap.Hostname
	out["osVersion"] = snap.OSVersion
	out["arch"] = snap.Arch
	out["uptimeSeconds"] = snap.UptimeSeconds
	out["collectedAt"] = snap.CollectedAt
	out["ram"] = map[string]any{
		"totalBytes":  snap.MemoryTotalBytes,
		"usedBytes":   snap.MemoryUsedBytes,
		"usedPercent": snap.MemoryUsedPercent,
	}
	out["memoryTotalBytes"] = snap.MemoryTotalBytes
	out["memoryUsedBytes"] = snap.MemoryUsedBytes
	out["memoryUsedPercent"] = snap.MemoryUsedPercent
	out["srvStorage"] = snap.Storage
	out["services"] = snap.Services
	out["healthChecks"] = snap.HealthChecks
	out["failover"] = snap.Failover
	out["sync"] = snap.Sync
	return out
}

func buildBackupCompactSummary(ctx context.Context, mgr *backup.Manager) map[string]any {
	if mgr == nil {
		return map[string]any{"configured": false}
	}
	st := mgr.Status(ctx)
	return map[string]any{
		"configured":            st.Config.HasRcloneConfig,
		"enabled":               st.Config.Enabled,
		"rootPath":              st.Config.RootPath,
		"scheduleTime":          st.Config.ScheduleTime,
		"keyFingerprint":        st.KeyFingerprint,
		"recoveryKeyDownloaded": st.RecoveryKeyDownloaded,
		"pipeline":              st.Pipeline,
		"clusterState":          st.ClusterState,
		"slaOverdue":            st.SLAOverdue,
		"hoursSinceLastSuccess": st.HoursSinceLastSuccess,
	}
}

func decodeJSONOrString(raw json.RawMessage) any {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	var out any
	if err := json.Unmarshal(raw, &out); err == nil {
		return out
	}
	return fmt.Sprintf("%s", trimmed)
}
