package db

import (
	"context"
	"errors"
	"fmt"
)

var migrationStatements = []string{
	`CREATE EXTENSION IF NOT EXISTS vector;`,

	`CREATE TABLE IF NOT EXISTS devices (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT 'workstation',
		os TEXT NOT NULL DEFAULT '',
		arch TEXT NOT NULL DEFAULT '',
		transport TEXT NOT NULL DEFAULT 'ws',
		token_hash TEXT NOT NULL DEFAULT '',
		legacy_secret_allowed BOOLEAN NOT NULL DEFAULT FALSE,
		capabilities JSONB NOT NULL DEFAULT '[]'::jsonb,
		tags JSONB NOT NULL DEFAULT '[]'::jsonb,
		alert_offline BOOLEAN NOT NULL DEFAULT FALSE,
		disk_threshold_gb DOUBLE PRECISION NOT NULL DEFAULT 5,
		enabled BOOLEAN NOT NULL DEFAULT TRUE,
		last_seen_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,

	`CREATE TABLE IF NOT EXISTS device_enrollment_tokens (
		token_hash TEXT PRIMARY KEY,
		device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
		expires_at TIMESTAMPTZ NOT NULL,
		used_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,
	`CREATE INDEX IF NOT EXISTS idx_device_enrollment_device ON device_enrollment_tokens(device_id, expires_at);`,

	`CREATE TABLE IF NOT EXISTS app_settings (
		key TEXT PRIMARY KEY,
		value JSONB NOT NULL DEFAULT '{}'::jsonb,
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,

	`CREATE TABLE IF NOT EXISTS backup_audit (
		id BIGSERIAL PRIMARY KEY,
		timestamp TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		ip TEXT NOT NULL DEFAULT '',
		fingerprint TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL DEFAULT 'recovery_kit_download'
	);`,
	`CREATE INDEX IF NOT EXISTS idx_backup_audit_ts ON backup_audit(timestamp DESC);`,

	`CREATE TABLE IF NOT EXISTS push_subscriptions (
		endpoint TEXT PRIMARY KEY,
		p256dh TEXT NOT NULL,
		auth TEXT NOT NULL,
		expiration_time BIGINT,
		user_agent TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,

	`CREATE TABLE IF NOT EXISTS sessions (
		id TEXT PRIMARY KEY,
		title TEXT NOT NULL,
		mode TEXT NOT NULL DEFAULT 'chat',
		tier TEXT NOT NULL DEFAULT 'fast',
		pinned BOOLEAN NOT NULL DEFAULT FALSE,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,
	`CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(pinned DESC, updated_at DESC);`,

	`CREATE TABLE IF NOT EXISTS messages (
		id BIGSERIAL PRIMARY KEY,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		role TEXT NOT NULL,
		content TEXT NOT NULL DEFAULT '',
		model_used TEXT NOT NULL DEFAULT '',
		tool_calls_json TEXT NOT NULL DEFAULT '',
		tool_call_id TEXT NOT NULL DEFAULT '',
		metadata_json TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,
	`CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, id);`,

	// embedding uses untyped pgvector `vector` so variable embedding models
	// (e.g. 768-dim text-embedding-004, 3072-dim gemini-embedding-001, or test vectors)
	// are stored and queried cleanly via embedding_dim + cosine <=>.
	`CREATE TABLE IF NOT EXISTS memories (
		id BIGSERIAL PRIMARY KEY,
		category TEXT NOT NULL DEFAULT 'note',
		title TEXT NOT NULL DEFAULT '',
		content TEXT NOT NULL,
		source TEXT NOT NULL DEFAULT 'agent',
		embedding vector,
		embedding_dim INTEGER NOT NULL DEFAULT 0,
		embedding_model TEXT NOT NULL DEFAULT '',
		search_tsv tsvector GENERATED ALWAYS AS (
			to_tsvector('simple', coalesce(title, '') || ' ' || coalesce(content, ''))
		) STORED,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,
	`CREATE INDEX IF NOT EXISTS idx_memories_tsv ON memories USING GIN(search_tsv);`,

	`CREATE TABLE IF NOT EXISTS provider_keys (
		id TEXT PRIMARY KEY,
		provider TEXT NOT NULL,
		label TEXT NOT NULL,
		api_key TEXT NOT NULL,
		enabled BOOLEAN NOT NULL DEFAULT TRUE,
		priority INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		cooldown_until TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,
	`CREATE INDEX IF NOT EXISTS idx_provider_keys_provider ON provider_keys(provider, enabled, priority);`,

	`CREATE TABLE IF NOT EXISTS async_jobs (
		id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL,
		device_id TEXT NOT NULL,
		tool_name TEXT NOT NULL,
		conversation_id TEXT NOT NULL DEFAULT '',
		title TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL,
		summary TEXT NOT NULL DEFAULT '',
		output TEXT NOT NULL DEFAULT '',
		error TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,
	`CREATE INDEX IF NOT EXISTS idx_async_jobs_session ON async_jobs(session_id, updated_at DESC);`,

	`CREATE TABLE IF NOT EXISTS desktop_flows (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		app_name TEXT NOT NULL DEFAULT '',
		app_bundle_id TEXT NOT NULL DEFAULT '',
		os TEXT NOT NULL DEFAULT 'darwin',
		params_json JSONB NOT NULL DEFAULT '[]'::jsonb,
		steps_json JSONB NOT NULL DEFAULT '[]'::jsonb,
		embedding vector,
		embedding_dim INTEGER NOT NULL DEFAULT 0,
		success_count INTEGER NOT NULL DEFAULT 0,
		fail_count INTEGER NOT NULL DEFAULT 0,
		last_used_at TIMESTAMPTZ,
		search_tsv tsvector GENERATED ALWAYS AS (
			to_tsvector('simple', coalesce(name, '') || ' ' || coalesce(description, '') || ' ' || coalesce(app_name, ''))
		) STORED,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`,
	`ALTER TABLE desktop_flows ADD COLUMN IF NOT EXISTS os TEXT NOT NULL DEFAULT 'darwin';`,
	`CREATE INDEX IF NOT EXISTS idx_desktop_flows_app ON desktop_flows(app_name, updated_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_desktop_flows_tsv ON desktop_flows USING GIN(search_tsv);`,
}

// RunMigrations executes all idempotent PostgreSQL DDL migrations inside d.
func RunMigrations(ctx context.Context, d *DB) error {
	if d == nil || d.pool == nil {
		return errors.New("database is not initialized")
	}
	for i, stmt := range migrationStatements {
		if _, err := d.pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("migration statement %d failed: %w", i+1, err)
		}
	}
	return nil
}
