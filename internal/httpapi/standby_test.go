package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/config"
	"opsdeck/internal/domain"
)

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestSyncManifestAndFileEndpoints(t *testing.T) {
	tmp := t.TempDir()
	portfolioDir := filepath.Join(tmp, "portfolio-dist")
	whanjirDir := filepath.Join(tmp, "whanjir-data")
	prSocialDir := filepath.Join(tmp, "pr-social")
	infraDir := filepath.Join(tmp, "infra")

	mustWrite := func(relRoot, relPath string, data []byte) {
		t.Helper()
		full := filepath.Join(relRoot, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(portfolioDir, "index.html", []byte("<h1>portfolio</h1>"))
	mustWrite(whanjirDir, "datasets/roads.json", []byte(`{"ok":true}`))
	mustWrite(whanjirDir, "outputs/latest.geojson", []byte(`{"type":"FeatureCollection"}`))
	mustWrite(whanjirDir, "sources/ignored.json", []byte(`{"ignored":true}`))
	mustWrite(prSocialDir, "data/state.db", []byte("sqlite-bytes"))
	mustWrite(prSocialDir, "profiles/acc1/cookies.json", []byte("[]"))
	mustWrite(prSocialDir, "secret.env", []byte("SHOULD_NOT_SYNC"))
	mustWrite(infraDir, "docker-compose.yml", []byte("services: {}"))
	mustWrite(infraDir, "node_modules/pkg/index.js", []byte("ignored"))

	hub := agenthub.NewHub("sync-secret")
	srv := &Server{
		cfg: config.ServerConfig{
			SyncPortfolioDir: portfolioDir,
			SyncWhanjirDir:   whanjirDir,
			SyncPrSocialDir:  prSocialDir,
			SyncInfraDir:     infraDir,
			SyncPostgresDBs:  "whanjir,portfolio",
		},
		hub: hub,
	}

	// 1. Unauthorized manifest must fail with 401.
	rec := httptest.NewRecorder()
	srv.handleAgentSyncManifest(rec, httptest.NewRequest(http.MethodGet, "/api/agent/sync/manifest", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without Bearer token, got %d", rec.Code)
	}

	// 2. Authorized manifest returns scoped targets & hashes.
	req := httptest.NewRequest(http.MethodGet, "/api/agent/sync/manifest", nil)
	req.Header.Set("Authorization", "Bearer sync-secret")
	rec = httptest.NewRecorder()
	srv.handleAgentSyncManifest(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 manifest, got %d: %s", rec.Code, rec.Body.String())
	}

	var manifest SyncManifestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.PGDatabases) != 2 || manifest.PGDatabases[0] != "portfolio" || manifest.PGDatabases[1] != "whanjir" {
		t.Fatalf("unexpected pgDatabases: %v", manifest.PGDatabases)
	}
	if got := manifest.Targets["portfolio_dist"].Files; len(got) != 1 || got[0].SHA256 != shaHex([]byte("<h1>portfolio</h1>")) {
		t.Fatalf("unexpected portfolio_dist files: %+v", got)
	}
	if got := manifest.Targets["whanjir_state"].Files; len(got) != 2 {
		t.Fatalf("expected 2 scoped files in whanjir_state (datasets + outputs), got %+v", got)
	}
	if got := manifest.Targets["pr_social"].Files; len(got) != 2 {
		t.Fatalf("expected 2 scoped files in pr_social (data + profiles), got %+v", got)
	}
	if got := manifest.Targets["infra"].Files; len(got) != 1 || got[0].Path != "docker-compose.yml" {
		t.Fatalf("expected node_modules excluded from infra, got %+v", got)
	}

	// 3. Path traversal & forbidden subdir must be rejected on /api/agent/sync/file.
	for _, badQuery := range []string{
		"target=portfolio_dist&path=../secret.txt",
		"target=pr_social&path=secret.env",
		"target=whanjir_state&path=sources/ignored.json",
		"target=unknown&path=foo",
	} {
		fReq := httptest.NewRequest(http.MethodGet, "/api/agent/sync/file?"+badQuery, nil)
		fReq.Header.Set("Authorization", "Bearer sync-secret")
		fRec := httptest.NewRecorder()
		srv.handleAgentSyncFile(fRec, fReq)
		if fRec.Code == http.StatusOK {
			t.Fatalf("expected failure for %q, got 200", badQuery)
		}
	}

	// 4. Valid file fetch returns body + X-Content-SHA256 header.
	fReq := httptest.NewRequest(http.MethodGet, "/api/agent/sync/file?target=whanjir_state&path=datasets/roads.json", nil)
	fReq.Header.Set("Authorization", "Bearer sync-secret")
	fRec := httptest.NewRecorder()
	srv.handleAgentSyncFile(fRec, fReq)
	if fRec.Code != http.StatusOK {
		t.Fatalf("expected 200 file fetch, got %d: %s", fRec.Code, fRec.Body.String())
	}
	if fRec.Body.String() != `{"ok":true}` {
		t.Fatalf("unexpected file body: %q", fRec.Body.String())
	}
	if fRec.Header().Get("X-Content-SHA256") != shaHex([]byte(`{"ok":true}`)) {
		t.Fatalf("unexpected X-Content-SHA256: %q", fRec.Header().Get("X-Content-SHA256"))
	}
}

func TestStandbyInfoAndSyncTriggerRoundtrip(t *testing.T) {
	hub := agenthub.NewHub("test-secret")
	wsSrv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	defer wsSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "?deviceId=oppo-a58"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer test-secret")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.WriteJSON(map[string]any{
		"type": "standby_telemetry",
		"standby": domain.StandbyDeviceSnapshot{
			DeviceID:  "oppo-a58",
			Label:     "OPPO A58 Standby",
			Hostname:  "oppo-a58",
			OSVersion: "Android 15 (Termux)",
			Failover:  domain.StandbyFailoverState{Mode: "standby"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	go func() {
		for {
			_, raw, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var cmd struct {
				Type  string `json:"type"`
				ReqID string `json:"reqId"`
				Kind  string `json:"kind"`
			}
			if json.Unmarshal(raw, &cmd) == nil && cmd.Type == "cmd" {
				_ = conn.WriteJSON(map[string]any{
					"type":  "cmd_result",
					"reqId": cmd.ReqID,
					"ok":    true,
					"data":  map[string]any{"state": "running", "kind": cmd.Kind},
				})
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.DeviceStatus("oppo-a58").Connected && hub.StandbyInfo("oppo-a58").Snapshot != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	srv := &Server{hub: hub}

	infoReq := httptest.NewRequest(http.MethodGet, "/api/standby/oppo-a58", nil)
	infoReq.SetPathValue("deviceId", "oppo-a58")
	infoRec := httptest.NewRecorder()
	srv.handleStandbyInfo(infoRec, infoReq)
	if infoRec.Code != http.StatusOK {
		t.Fatalf("expected 200 standby info, got %d", infoRec.Code)
	}
	var info domain.StandbyDeviceInfo
	if err := json.Unmarshal(infoRec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.Connected || info.Snapshot == nil || info.Snapshot.Hostname != "oppo-a58" {
		t.Fatalf("unexpected standby info response: %+v", info)
	}

	syncReq := httptest.NewRequest(http.MethodPost, "/api/standby/oppo-a58/sync", nil)
	syncReq.SetPathValue("deviceId", "oppo-a58")
	syncRec := httptest.NewRecorder()
	srv.handleStandbySync(syncRec, syncReq)
	if syncRec.Code != http.StatusOK || !strings.Contains(syncRec.Body.String(), `"running"`) {
		t.Fatalf("unexpected sync trigger response (%d): %s", syncRec.Code, syncRec.Body.String())
	}
}
