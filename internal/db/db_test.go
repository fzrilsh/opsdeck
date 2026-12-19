package db

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

func TestOpenRejectsEmptyURL(t *testing.T) {
	if _, err := Open(context.Background(), "   "); err == nil {
		t.Fatal("expected error for empty databaseURL")
	}
}

func TestVectorLiteralRoundTrip(t *testing.T) {
	in := []float32{0.5, -1.25, 0, 3.5}
	lit := FormatVectorLiteral(in)
	if !strings.HasPrefix(lit, "[") || !strings.HasSuffix(lit, "]") {
		t.Fatalf("unexpected vector literal format: %q", lit)
	}
	got, err := ParseVectorLiteral(lit)
	if err != nil {
		t.Fatalf("ParseVectorLiteral failed: %v", err)
	}
	if len(got) != len(in) {
		t.Fatalf("expected len %d, got %d", len(in), len(got))
	}
	for i := range in {
		if math.Abs(float64(got[i]-in[i])) > 1e-6 {
			t.Fatalf("index %d mismatch: got %v want %v", i, got[i], in[i])
		}
	}
	if empty := FormatVectorLiteral(nil); empty != "" {
		t.Fatalf("expected empty literal for nil vec, got %q", empty)
	}
}

func TestDecodeFloat32Blob(t *testing.T) {
	vec := []float32{1.0, 0.25, -0.5}
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	got := decodeFloat32Blob(buf)
	if len(got) != 3 || got[0] != 1.0 || got[1] != 0.25 || got[2] != -0.5 {
		t.Fatalf("unexpected decoded vector: %+v", got)
	}
	if bad := decodeFloat32Blob([]byte{1, 2, 3}); bad != nil {
		t.Fatalf("expected nil for unaligned blob, got %+v", bad)
	}
}

func TestMigrationStatementsAreNonEmptyAndIdempotent(t *testing.T) {
	if len(migrationStatements) < 10 {
		t.Fatalf("expected full migration statement list, got %d", len(migrationStatements))
	}
	if !strings.Contains(migrationStatements[0], "CREATE EXTENSION IF NOT EXISTS vector") {
		t.Fatalf("expected pgvector extension first, got %q", migrationStatements[0])
	}
	joined := strings.Join(migrationStatements, "\n")
	for _, table := range []string{
		"devices",
		"device_enrollment_tokens",
		"app_settings",
		"backup_audit",
		"push_subscriptions",
		"sessions",
		"messages",
		"memories",
		"provider_keys",
		"async_jobs",
		"desktop_flows",
	} {
		if !strings.Contains(joined, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Fatalf("missing table %s in migrations", table)
		}
	}
}

func TestOptionalLivePostgresIntegration(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("OPSDECK_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("OPSDECK_TEST_DATABASE_URL not set; skipping live Postgres integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pg, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open live Postgres failed: %v", err)
	}
	defer func() { _ = pg.Close() }()

	if err := pg.SetSetting(ctx, "test_kv_key", map[string]any{"ok": true, "n": 42}); err != nil {
		t.Fatalf("SetSetting failed: %v", err)
	}
	var out struct {
		OK bool `json:"ok"`
		N  int  `json:"n"`
	}
	found, err := pg.GetSetting(ctx, "test_kv_key", &out)
	if err != nil || !found || !out.OK || out.N != 42 {
		t.Fatalf("GetSetting mismatch: found=%v err=%v out=%+v", found, err, out)
	}
	if err := pg.DeleteSetting(ctx, "test_kv_key"); err != nil {
		t.Fatalf("DeleteSetting failed: %v", err)
	}
}
