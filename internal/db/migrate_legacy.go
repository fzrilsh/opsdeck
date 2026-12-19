package db

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	_ "modernc.org/sqlite"
)

type LegacyMigrationReport struct {
	Done       bool           `json:"done"`
	MigratedAt string         `json:"migratedAt"`
	Counts     map[string]int `json:"counts"`
}

// MigrateLegacyData imports existing SQLite (opsdeck-agent.db) and JSON state files
// from dataDir into PostgreSQL exactly once, guarded by app_settings key "legacy_migrated_v1".
// Binary and raw secret files (media/, rclone.conf, backup-secret.key, restic.key) remain on disk.
func MigrateLegacyData(ctx context.Context, pgDB *DB, dataDir string) error {
	if pgDB == nil || pgDB.pool == nil {
		return errors.New("database is not initialized")
	}

	var existing LegacyMigrationReport
	found, err := pgDB.GetSetting(ctx, "legacy_migrated_v1", &existing)
	if err != nil {
		return fmt.Errorf("check legacy_migrated_v1: %w", err)
	}
	if found && existing.Done {
		return nil
	}

	counts := make(map[string]int)
	cleanDir := strings.TrimSpace(dataDir)

	tx, err := pgDB.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin legacy migration tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if cleanDir != "" {
		sqlitePath := filepath.Join(cleanDir, "opsdeck-agent.db")
		if info, statErr := os.Stat(sqlitePath); statErr == nil && !info.IsDir() {
			if err := migrateSQLiteAgentDB(ctx, tx, sqlitePath, counts); err != nil {
				return fmt.Errorf("migrate sqlite %s: %w", sqlitePath, err)
			}
		}

		if err := migrateLegacyJSONFiles(ctx, tx, cleanDir, counts); err != nil {
			return fmt.Errorf("migrate json files in %s: %w", cleanDir, err)
		}
	}

	report := LegacyMigrationReport{
		Done:       true,
		MigratedAt: time.Now().UTC().Format(time.RFC3339),
		Counts:     counts,
	}
	reportJSON, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO app_settings (key, value, updated_at)
		 VALUES ('legacy_migrated_v1', $1::jsonb, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		string(reportJSON),
	); err != nil {
		return fmt.Errorf("record legacy_migrated_v1: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit legacy migration: %w", err)
	}
	return nil
}

func sqliteTableExists(sdb *sql.DB, name string) bool {
	var found string
	err := sdb.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&found)
	return err == nil && found == name
}

func sqliteColumnExists(sdb *sql.DB, table, col string) bool {
	rows, err := sdb.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil && name == col {
			return true
		}
	}
	return false
}

func parseFlexibleTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Now().UTC()
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

func parseOptionalTime(raw string) *time.Time {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	t := parseFlexibleTime(raw)
	return &t
}

func decodeFloat32Blob(raw []byte) []float32 {
	if len(raw) == 0 || len(raw)%4 != 0 {
		return nil
	}
	n := len(raw) / 4
	vec := make([]float32, n)
	for i := 0; i < n; i++ {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return vec
}

func insertAppSettingIfAbsent(ctx context.Context, tx pgx.Tx, key string, rawJSON []byte, updatedAt time.Time) error {
	if !json.Valid(rawJSON) {
		return nil
	}
	_, err := tx.Exec(
		ctx,
		`INSERT INTO app_settings (key, value, updated_at)
		 VALUES ($1, $2::jsonb, $3)
		 ON CONFLICT (key) DO NOTHING`,
		key, string(rawJSON), updatedAt,
	)
	return err
}

func migrateSQLiteAgentDB(ctx context.Context, tx pgx.Tx, sqlitePath string, counts map[string]int) error {
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(5000)", sqlitePath)
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer sdb.Close()

	// 1. sessions
	if sqliteTableExists(sdb, "sessions") {
		rows, err := sdb.Query(`SELECT id, title, mode, tier, pinned, created_at, updated_at FROM sessions`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, title, mode, tier, createdAt, updatedAt string
			var pinned int
			if err := rows.Scan(&id, &title, &mode, &tier, &pinned, &createdAt, &updatedAt); err != nil {
				_ = rows.Close()
				return err
			}
			tag, err := tx.Exec(
				ctx,
				`INSERT INTO sessions (id, title, mode, tier, pinned, created_at, updated_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7)
				 ON CONFLICT (id) DO NOTHING`,
				id, title, mode, tier, pinned != 0, parseFlexibleTime(createdAt), parseFlexibleTime(updatedAt),
			)
			if err != nil {
				_ = rows.Close()
				return err
			}
			counts["sessions"] += int(tag.RowsAffected())
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}

	// 2. messages
	if sqliteTableExists(sdb, "messages") {
		rows, err := sdb.Query(`SELECT id, session_id, role, content, model_used, tool_calls_json, tool_call_id, metadata_json, created_at FROM messages`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var sessionID, role, content, modelUsed, tcJSON, tcID, metaJSON, createdAt string
			if err := rows.Scan(&id, &sessionID, &role, &content, &modelUsed, &tcJSON, &tcID, &metaJSON, &createdAt); err != nil {
				_ = rows.Close()
				return err
			}
			tag, err := tx.Exec(
				ctx,
				`INSERT INTO messages (id, session_id, role, content, model_used, tool_calls_json, tool_call_id, metadata_json, created_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
				 ON CONFLICT (id) DO NOTHING`,
				id, sessionID, role, content, modelUsed, tcJSON, tcID, metaJSON, parseFlexibleTime(createdAt),
			)
			if err != nil {
				_ = rows.Close()
				return err
			}
			counts["messages"] += int(tag.RowsAffected())
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		if _, err := tx.Exec(ctx, `SELECT setval(pg_get_serial_sequence('messages', 'id'), COALESCE((SELECT MAX(id) FROM messages), 1), (SELECT COUNT(*) > 0 FROM messages))`); err != nil {
			return err
		}
	}

	// 3. memories + memories_vec
	if sqliteTableExists(sdb, "memories") {
		hasVecTable := sqliteTableExists(sdb, "memories_vec")
		query := `SELECT m.id, m.category, m.title, m.content, m.source, m.created_at, 0, '', NULL FROM memories m`
		if hasVecTable {
			query = `SELECT m.id, m.category, m.title, m.content, m.source, m.created_at,
			                COALESCE(v.dim, 0), COALESCE(v.model, ''), v.vec
			         FROM memories m
			         LEFT JOIN memories_vec v ON v.memory_id = m.id`
		}
		rows, err := sdb.Query(query)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var dim int
			var category, title, content, source, createdAt, model string
			var blob []byte
			if err := rows.Scan(&id, &category, &title, &content, &source, &createdAt, &dim, &model, &blob); err != nil {
				_ = rows.Close()
				return err
			}
			vec := decodeFloat32Blob(blob)
			var vecLit *string
			if len(vec) > 0 {
				lit := FormatVectorLiteral(vec)
				vecLit = &lit
				if dim == 0 {
					dim = len(vec)
				}
			} else {
				dim = 0
			}
			tag, err := tx.Exec(
				ctx,
				`INSERT INTO memories (id, category, title, content, source, embedding, embedding_dim, embedding_model, created_at)
				 VALUES ($1, $2, $3, $4, $5, $6::vector, $7, $8, $9)
				 ON CONFLICT (id) DO NOTHING`,
				id, category, title, content, source, vecLit, dim, model, parseFlexibleTime(createdAt),
			)
			if err != nil {
				_ = rows.Close()
				return err
			}
			counts["memories"] += int(tag.RowsAffected())
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		if _, err := tx.Exec(ctx, `SELECT setval(pg_get_serial_sequence('memories', 'id'), COALESCE((SELECT MAX(id) FROM memories), 1), (SELECT COUNT(*) > 0 FROM memories))`); err != nil {
			return err
		}
	}

	// 4. provider_keys
	if sqliteTableExists(sdb, "provider_keys") {
		rows, err := sdb.Query(`SELECT id, provider, label, api_key, enabled, priority, last_error, cooldown_until, created_at, updated_at FROM provider_keys`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, provider, label, apiKey, lastErr, cooldown, createdAt, updatedAt string
			var enabled, priority int
			if err := rows.Scan(&id, &provider, &label, &apiKey, &enabled, &priority, &lastErr, &cooldown, &createdAt, &updatedAt); err != nil {
				_ = rows.Close()
				return err
			}
			tag, err := tx.Exec(
				ctx,
				`INSERT INTO provider_keys (id, provider, label, api_key, enabled, priority, last_error, cooldown_until, created_at, updated_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				 ON CONFLICT (id) DO NOTHING`,
				id, provider, label, apiKey, enabled != 0, priority, lastErr, cooldown, parseFlexibleTime(createdAt), parseFlexibleTime(updatedAt),
			)
			if err != nil {
				_ = rows.Close()
				return err
			}
			counts["provider_keys"] += int(tag.RowsAffected())
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}

	// 5. agent_settings
	if sqliteTableExists(sdb, "agent_settings") {
		rows, err := sdb.Query(`SELECT key, value, updated_at FROM agent_settings`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var key, value, updatedAt string
			if err := rows.Scan(&key, &value, &updatedAt); err != nil {
				_ = rows.Close()
				return err
			}
			targetKey := key
			if targetKey != "agent_config" {
				targetKey = "agent_setting:" + key
			}
			raw := []byte(strings.TrimSpace(value))
			if !json.Valid(raw) {
				b, _ := json.Marshal(value)
				raw = b
			}
			if err := insertAppSettingIfAbsent(ctx, tx, targetKey, raw, parseFlexibleTime(updatedAt)); err != nil {
				_ = rows.Close()
				return err
			}
			counts["agent_settings"]++
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}

	// 6. async_jobs
	if sqliteTableExists(sdb, "async_jobs") {
		rows, err := sdb.Query(`SELECT id, session_id, device_id, tool_name, conversation_id, title, status, summary, output, error, created_at, updated_at FROM async_jobs`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, sessID, devID, toolName, convID, title, status, summary, output, jobErr, createdAt, updatedAt string
			if err := rows.Scan(&id, &sessID, &devID, &toolName, &convID, &title, &status, &summary, &output, &jobErr, &createdAt, &updatedAt); err != nil {
				_ = rows.Close()
				return err
			}
			tag, err := tx.Exec(
				ctx,
				`INSERT INTO async_jobs (id, session_id, device_id, tool_name, conversation_id, title, status, summary, output, error, created_at, updated_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
				 ON CONFLICT (id) DO NOTHING`,
				id, sessID, devID, toolName, convID, title, status, summary, output, jobErr, parseFlexibleTime(createdAt), parseFlexibleTime(updatedAt),
			)
			if err != nil {
				_ = rows.Close()
				return err
			}
			counts["async_jobs"] += int(tag.RowsAffected())
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}

	// 7. desktop_flows
	if sqliteTableExists(sdb, "desktop_flows") {
		hasOS := sqliteColumnExists(sdb, "desktop_flows", "os")
		query := `SELECT id, name, description, app_name, app_bundle_id, 'darwin', params_json, steps_json, embedding_blob, success_count, fail_count, last_used_at, created_at, updated_at FROM desktop_flows`
		if hasOS {
			query = `SELECT id, name, description, app_name, app_bundle_id, os, params_json, steps_json, embedding_blob, success_count, fail_count, last_used_at, created_at, updated_at FROM desktop_flows`
		}
		rows, err := sdb.Query(query)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, name, desc, appName, appBundleID, osName, paramsJSON, stepsJSON, lastUsedAt, createdAt, updatedAt string
			var blob []byte
			var successCount, failCount int
			if err := rows.Scan(&id, &name, &desc, &appName, &appBundleID, &osName, &paramsJSON, &stepsJSON, &blob, &successCount, &failCount, &lastUsedAt, &createdAt, &updatedAt); err != nil {
				_ = rows.Close()
				return err
			}
			if strings.TrimSpace(osName) == "" {
				osName = "darwin"
			}
			if !json.Valid([]byte(paramsJSON)) {
				paramsJSON = "[]"
			}
			if !json.Valid([]byte(stepsJSON)) {
				stepsJSON = "[]"
			}
			vec := decodeFloat32Blob(blob)
			var vecLit *string
			dim := 0
			if len(vec) > 0 {
				lit := FormatVectorLiteral(vec)
				vecLit = &lit
				dim = len(vec)
			}
			tag, err := tx.Exec(
				ctx,
				`INSERT INTO desktop_flows (
					id, name, description, app_name, app_bundle_id, os,
					params_json, steps_json, embedding, embedding_dim,
					success_count, fail_count, last_used_at, created_at, updated_at
				) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9::vector, $10, $11, $12, $13, $14, $15)
				ON CONFLICT (id) DO NOTHING`,
				id, name, desc, appName, appBundleID, osName,
				paramsJSON, stepsJSON, vecLit, dim,
				successCount, failCount, parseOptionalTime(lastUsedAt), parseFlexibleTime(createdAt), parseFlexibleTime(updatedAt),
			)
			if err != nil {
				_ = rows.Close()
				return err
			}
			counts["desktop_flows"] += int(tag.RowsAffected())
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}

	return nil
}

func firstExistingFile(candidates ...string) ([]byte, string, bool) {
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			return raw, p, true
		}
	}
	return nil, "", false
}

func migrateLegacyJSONFiles(ctx context.Context, tx pgx.Tx, dataDir string, counts map[string]int) error {
	// 1. PIN auth (pin-auth.json / auth-state.json)
	if raw, _, ok := firstExistingFile(
		filepath.Join(dataDir, "pin-auth.json"),
		filepath.Join(dataDir, "auth-state.json"),
	); ok && json.Valid(raw) {
		if err := insertAppSettingIfAbsent(ctx, tx, "pin_auth", raw, time.Now().UTC()); err != nil {
			return err
		}
		counts["pin_auth"]++
	}

	// 2. Backup config (backup-config.json / backup/backup-config.json)
	if raw, _, ok := firstExistingFile(
		filepath.Join(dataDir, "backup", "backup-config.json"),
		filepath.Join(dataDir, "backup-config.json"),
	); ok && json.Valid(raw) {
		if err := insertAppSettingIfAbsent(ctx, tx, "backup_config", raw, time.Now().UTC()); err != nil {
			return err
		}
		counts["backup_config"]++
	}

	// 3. Backup audit (backup-audit.json / backup-recovery-audit.json / backup/backup-recovery-audit.json)
	if raw, _, ok := firstExistingFile(
		filepath.Join(dataDir, "backup", "backup-recovery-audit.json"),
		filepath.Join(dataDir, "backup-recovery-audit.json"),
		filepath.Join(dataDir, "backup-audit.json"),
	); ok {
		var existingCount int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM backup_audit`).Scan(&existingCount); err != nil {
			return err
		}
		if existingCount == 0 {
			var entries []struct {
				DownloadedAt string `json:"downloadedAt"`
				Timestamp    string `json:"timestamp"`
				IP           string `json:"ip"`
				Fingerprint  string `json:"fingerprint"`
				Action       string `json:"action"`
			}
			if json.Unmarshal(raw, &entries) == nil {
				for _, e := range entries {
					tsRaw := e.Timestamp
					if tsRaw == "" {
						tsRaw = e.DownloadedAt
					}
					action := strings.TrimSpace(e.Action)
					if action == "" {
						action = "recovery_kit_download"
					}
					if _, err := tx.Exec(
						ctx,
						`INSERT INTO backup_audit (timestamp, ip, fingerprint, action) VALUES ($1, $2, $3, $4)`,
						parseFlexibleTime(tsRaw), strings.TrimSpace(e.IP), strings.TrimSpace(e.Fingerprint), action,
					); err != nil {
						return err
					}
					counts["backup_audit"]++
				}
			}
		}
	}

	// 4. Push subscriptions (push-subscriptions.json) + VAPID keys (vapid.json)
	if raw, _, ok := firstExistingFile(filepath.Join(dataDir, "push-subscriptions.json")); ok {
		var subs []struct {
			Endpoint       string `json:"endpoint"`
			ExpirationTime *int64 `json:"expirationTime"`
			Keys           struct {
				P256dh string `json:"p256dh"`
				Auth   string `json:"auth"`
			} `json:"keys"`
			UserAgent string `json:"userAgent"`
			CreatedAt string `json:"createdAt"`
		}
		if json.Unmarshal(raw, &subs) == nil {
			for _, s := range subs {
				if strings.TrimSpace(s.Endpoint) == "" {
					continue
				}
				tag, err := tx.Exec(
					ctx,
					`INSERT INTO push_subscriptions (endpoint, p256dh, auth, expiration_time, user_agent, created_at)
					 VALUES ($1, $2, $3, $4, $5, $6)
					 ON CONFLICT (endpoint) DO NOTHING`,
					s.Endpoint, s.Keys.P256dh, s.Keys.Auth, s.ExpirationTime, s.UserAgent, parseFlexibleTime(s.CreatedAt),
				)
				if err != nil {
					return err
				}
				counts["push_subscriptions"] += int(tag.RowsAffected())
			}
		}
	}
	if raw, _, ok := firstExistingFile(filepath.Join(dataDir, "vapid.json")); ok && json.Valid(raw) {
		if err := insertAppSettingIfAbsent(ctx, tx, "vapid_keys", raw, time.Now().UTC()); err != nil {
			return err
		}
		counts["vapid_keys"]++
	}

	// 5. PR Bot session (pr-session.json)
	if raw, _, ok := firstExistingFile(filepath.Join(dataDir, "pr-session.json")); ok {
		var sess struct {
			Cookie string `json:"cookie"`
		}
		if json.Unmarshal(raw, &sess) == nil && strings.TrimSpace(sess.Cookie) != "" {
			payload, _ := json.Marshal(map[string]any{
				"cookie": strings.TrimSpace(sess.Cookie),
			})
			if err := insertAppSettingIfAbsent(ctx, tx, "prbot_config", payload, time.Now().UTC()); err != nil {
				return err
			}
			counts["prbot_config"]++
		}
	}

	// 6. Monitor alert state (alert-state.json)
	if raw, _, ok := firstExistingFile(filepath.Join(dataDir, "alert-state.json")); ok && json.Valid(raw) {
		if err := insertAppSettingIfAbsent(ctx, tx, "monitor_state", raw, time.Now().UTC()); err != nil {
			return err
		}
		counts["monitor_state"]++
	}

	return nil
}
