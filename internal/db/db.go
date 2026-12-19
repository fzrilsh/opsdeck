package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// DB wraps a pgxpool.Pool and an optional stdlib *sql.DB bridge for PostgreSQL + pgvector.
type DB struct {
	pool  *pgxpool.Pool
	sqlDB *sql.DB
}

// Open connects to PostgreSQL using databaseURL, verifies connectivity, and runs
// idempotent schema migrations (including pgvector extension setup).
func Open(ctx context.Context, databaseURL string) (*DB, error) {
	dsn := strings.TrimSpace(databaseURL)
	if dsn == "" {
		return nil, errors.New("database URL is required")
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	if cfg.MaxConns == 0 {
		cfg.MaxConns = 15
	}
	if cfg.MinConns == 0 {
		cfg.MinConns = 1
	}
	if cfg.MaxConnLifetime == 0 {
		cfg.MaxConnLifetime = 30 * time.Minute
	}
	if cfg.MaxConnIdleTime == 0 {
		cfg.MaxConnIdleTime = 5 * time.Minute
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres pool: %w", err)
	}

	d, err := NewFromPool(ctx, pool, true)
	if err != nil {
		pool.Close()
		return nil, err
	}
	return d, nil
}

// NewFromPool wraps an existing pgxpool.Pool, verifies ping, and optionally runs migrations.
func NewFromPool(ctx context.Context, pool *pgxpool.Pool, runMigrations bool) (*DB, error) {
	if pool == nil {
		return nil, errors.New("pgx pool is nil")
	}

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	d := &DB{
		pool:  pool,
		sqlDB: stdlib.OpenDBFromPool(pool),
	}
	if runMigrations {
		if err := RunMigrations(ctx, d); err != nil {
			_ = d.sqlDB.Close()
			return nil, err
		}
	}
	return d, nil
}

// Pool returns the underlying *pgxpool.Pool.
func (d *DB) Pool() *pgxpool.Pool {
	if d == nil {
		return nil
	}
	return d.pool
}

// SQL returns a *sql.DB backed by the same pgxpool.
func (d *DB) SQL() *sql.DB {
	if d == nil {
		return nil
	}
	return d.sqlDB
}

// Ping verifies database connectivity.
func (d *DB) Ping(ctx context.Context) error {
	if d == nil || d.pool == nil {
		return errors.New("database is not initialized")
	}
	return d.pool.Ping(ctx)
}

// Close closes the stdlib wrapper and underlying connection pool.
func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	var err error
	if d.sqlDB != nil {
		err = d.sqlDB.Close()
	}
	if d.pool != nil {
		d.pool.Close()
	}
	return err
}

// FormatVectorLiteral formats a float32 slice into pgvector text literal syntax "[v1,v2,...]".
func FormatVectorLiteral(vec []float32) string {
	if len(vec) == 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(vec)*10 + 2)
	b.WriteByte('[')
	for i, v := range vec {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(v), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// ParseVectorLiteral parses pgvector text literal syntax "[v1,v2,...]" into []float32.
func ParseVectorLiteral(raw string) ([]float32, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	if strings.TrimSpace(trimmed) == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	vec := make([]float32, 0, len(parts))
	for _, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return nil, fmt.Errorf("invalid vector element %q: %w", p, err)
		}
		vec = append(vec, float32(f))
	}
	return vec, nil
}
