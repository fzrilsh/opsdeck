package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// GetSettingRaw retrieves the raw JSONB value for key from app_settings.
func (d *DB) GetSettingRaw(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if d == nil || d.pool == nil {
		return nil, false, errors.New("database is not initialized")
	}
	var raw []byte
	err := d.pool.QueryRow(ctx, `SELECT value FROM app_settings WHERE key = $1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return json.RawMessage(raw), true, nil
}

// GetSetting unmarshals the JSONB value for key from app_settings into dest.
// Returns (false, nil) if the key does not exist.
func (d *DB) GetSetting(ctx context.Context, key string, dest any) (bool, error) {
	raw, ok, err := d.GetSettingRaw(ctx, key)
	if err != nil || !ok {
		return ok, err
	}
	if dest == nil {
		return true, nil
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return true, err
	}
	return true, nil
}

// SetSetting marshals val (or uses json.RawMessage directly) and upserts it into app_settings.
func (d *DB) SetSetting(ctx context.Context, key string, val any) error {
	if d == nil || d.pool == nil {
		return errors.New("database is not initialized")
	}
	var raw []byte
	switch v := val.(type) {
	case json.RawMessage:
		if len(v) == 0 {
			raw = []byte("{}")
		} else {
			raw = v
		}
	case []byte:
		if len(v) == 0 {
			raw = []byte("{}")
		} else {
			raw = v
		}
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return err
		}
		raw = b
	}

	_, err := d.pool.Exec(
		ctx,
		`INSERT INTO app_settings (key, value, updated_at)
		 VALUES ($1, $2::jsonb, $3)
		 ON CONFLICT (key) DO UPDATE SET
			value = excluded.value,
			updated_at = excluded.updated_at`,
		key, string(raw), time.Now().UTC(),
	)
	return err
}

// DeleteSetting deletes a key from app_settings.
func (d *DB) DeleteSetting(ctx context.Context, key string) error {
	if d == nil || d.pool == nil {
		return errors.New("database is not initialized")
	}
	_, err := d.pool.Exec(ctx, `DELETE FROM app_settings WHERE key = $1`, key)
	return err
}
