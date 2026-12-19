package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMemInfo(t *testing.T) {
	sample := `
MemTotal:        8000000 kB
MemFree:          500000 kB
MemAvailable:    4000000 kB
Buffers:            2000 kB
Cached:          3000000 kB
`
	total, used, pct := parseMemInfo(strings.NewReader(sample))
	if total != 8000000*1024 || used != 4000000*1024 || pct != 50.0 {
		t.Fatalf("unexpected mem parse: total=%d used=%d pct=%.1f", total, used, pct)
	}
}

func TestParseUptimeOutput(t *testing.T) {
	cases := []struct {
		line string
		want float64
	}{
		{" 16:49:15 up  8:54,  0 users,  load average: 17.87, 19.44, 20.38", 8*3600 + 54*60},
		{" 09:00:00 up 2 days,  3:15,  1 user", 2*86400 + 3*3600 + 15*60},
		{" 09:00:00 up 45 min,  0 users", 45 * 60},
	}
	for _, tc := range cases {
		got, ok := parseUptimeOutput(tc.line)
		if !ok || got != tc.want {
			t.Fatalf("parseUptimeOutput(%q) = (%.0f, %v), want %.0f", tc.line, got, ok, tc.want)
		}
	}
}

func TestParseSVStatusOutput(t *testing.T) {
	sample := `
down: /data/data/com.termux/files/usr/var/service/cf-failover: 289s; run: log: (pid 22632) 289s
run: /data/data/com.termux/files/usr/var/service/nginx: (pid 22636) 289s; run: log: (pid 22634) 289s
run: /data/data/com.termux/files/usr/var/service/postgres: (pid 22647) 120s; run: log: (pid 22640) 120s
`
	services := parseSVStatusOutput(sample)
	if len(services) != 3 {
		t.Fatalf("expected 3 services, got %d", len(services))
	}
	if services[0].Name != "cf-failover" || services[0].State != "down" || services[0].UptimeSeconds == nil || *services[0].UptimeSeconds != 289 {
		t.Fatalf("unexpected cf-failover entry: %+v", services[0])
	}
	if services[1].Name != "nginx" || services[1].State != "run" || services[1].PID == nil || *services[1].PID != 22636 {
		t.Fatalf("unexpected nginx entry: %+v", services[1])
	}
	if services[2].Name != "postgres" || services[2].State != "run" || services[2].UptimeSeconds == nil || *services[2].UptimeSeconds != 120 {
		t.Fatalf("unexpected postgres entry: %+v", services[2])
	}
}

func TestCheckSplitBrainGuard(t *testing.T) {
	srvDir := t.TempDir()
	stateDir := filepath.Join(srvDir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if blocked, _ := CheckSplitBrainGuard(srvDir); blocked {
		t.Fatalf("expected guard false when no state flags exist")
	}

	faPath := filepath.Join(stateDir, "failover.active")
	if err := os.WriteFile(faPath, []byte("2026-12-15T16:50:00+07:00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if blocked, reason := CheckSplitBrainGuard(srvDir); !blocked || !strings.Contains(reason, "failover.active") {
		t.Fatalf("expected guard true for failover.active, got blocked=%v reason=%q", blocked, reason)
	}
	_ = os.Remove(faPath)

	dirtyPath := filepath.Join(stateDir, "db-dirty.lock")
	if err := os.WriteFile(dirtyPath, []byte("dirty"), 0o644); err != nil {
		t.Fatal(err)
	}
	if blocked, reason := CheckSplitBrainGuard(srvDir); !blocked || !strings.Contains(reason, "db-dirty.lock") {
		t.Fatalf("expected guard true for db-dirty.lock, got blocked=%v reason=%q", blocked, reason)
	}
}

func TestIncrementalSyncAndSplitBrainProtection(t *testing.T) {
	srvDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(srvDir, "state"), 0o755)

	remoteFiles := map[string]map[string][]byte{
		"portfolio_dist": {
			"index.html": []byte("<h1>hello standby</h1>"),
		},
		"whanjir_state": {
			"datasets/pintu.json": []byte(`{"v":1}`),
			"outputs/out.geojson": []byte(`{"v":2}`),
		},
		"pr_social": {
			"data/db.json":     []byte(`{"accounts":1}`),
			"profiles/a1.json": []byte(`{"id":"a1"}`),
		},
		"infra": {
			"compose.yml": []byte("services: {}\n"),
		},
	}

	fileRequests := 0
	mockHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/agent/sync/manifest":
			targets := make(map[string]manifestTarget)
			for tName, files := range remoteFiles {
				var list []manifestFile
				for rel, data := range files {
					sum := sha256.Sum256(data)
					list = append(list, manifestFile{
						Path:   rel,
						Size:   int64(len(data)),
						SHA256: hex.EncodeToString(sum[:]),
					})
				}
				targets[tName] = manifestTarget{Name: tName, Available: true, Files: list}
			}
			_ = json.NewEncoder(w).Encode(syncManifest{Targets: targets})
		case "/api/agent/sync/file":
			fileRequests++
			target := r.URL.Query().Get("target")
			rel := r.URL.Query().Get("path")
			data, ok := remoteFiles[target][rel]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockHub.Close()

	cfg := HPConfig{
		HubHTTPURL:  mockHub.URL,
		AgentSecret: "test-secret",
		DeviceID:    "oppo-a58",
		SrvDir:      srvDir,
	}
	sm := NewSyncManager(cfg, mockHub.Client())

	// 1. Initial sync downloads all 6 files.
	st := sm.RunSync(context.Background())
	if st.State != "ok" || st.FilesUpdated != 6 || st.FilesSkipped != 0 {
		t.Fatalf("unexpected first sync result: %+v", st)
	}
	if fileRequests != 6 {
		t.Fatalf("expected 6 HTTP file downloads, got %d", fileRequests)
	}
	gotPortfolio, err := os.ReadFile(filepath.Join(srvDir, "apps", "portfolio", "dist", "index.html"))
	if err != nil || string(gotPortfolio) != "<h1>hello standby</h1>" {
		t.Fatalf("unexpected synced portfolio content: %q (%v)", string(gotPortfolio), err)
	}

	// 2. Second sync skips all 6 files via SHA-256 comparison (0 HTTP file downloads).
	st2 := sm.RunSync(context.Background())
	if st2.State != "ok" || st2.FilesUpdated != 0 || st2.FilesSkipped != 6 {
		t.Fatalf("unexpected incremental second sync: %+v", st2)
	}
	if fileRequests != 6 {
		t.Fatalf("expected still 6 total downloads after incremental skip, got %d", fileRequests)
	}

	// 3. When failover.active exists, sync MUST abort as skipped_guard and NEVER overwrite local files.
	remoteFiles["portfolio_dist"]["index.html"] = []byte("<h1>remote overwrite attempt</h1>")
	if err := os.WriteFile(filepath.Join(srvDir, "state", "failover.active"), []byte("now"), 0o644); err != nil {
		t.Fatal(err)
	}
	st3 := sm.RunSync(context.Background())
	if st3.State != "skipped_guard" {
		t.Fatalf("expected skipped_guard when failover.active present, got %+v", st3)
	}
	gotPortfolioAfterGuard, _ := os.ReadFile(filepath.Join(srvDir, "apps", "portfolio", "dist", "index.html"))
	if string(gotPortfolioAfterGuard) != "<h1>hello standby</h1>" {
		t.Fatalf("guard failed: file was overwritten to %q", string(gotPortfolioAfterGuard))
	}
}
