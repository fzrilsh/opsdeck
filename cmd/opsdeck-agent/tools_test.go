package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opsdeck/internal/agenthub"
)

func TestOpenTargetClassificationAndAppDiscovery(t *testing.T) {
	if !looksLikeURL("https://opsdeck.example.com") || !looksLikeURL("http://localhost:3000") {
		t.Fatalf("expected http/https URLs to match looksLikeURL")
	}
	if looksLikeURL("WhatsApp") || looksLikeURL("/Applications/WhatsApp.app") {
		t.Fatalf("did not expect app name or path to match looksLikeURL")
	}

	appsRoot := t.TempDir()
	for _, rel := range []string{
		"WhatsApp.app",
		"Visual Studio Code.app",
		"Utilities/Activity Monitor.app",
	} {
		if err := os.MkdirAll(filepath.Join(appsRoot, rel), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}

	dirs := []string{appsRoot}
	if got, _ := findMatchingApp("whatsapp", dirs); got.Name != "WhatsApp" {
		t.Fatalf("expected WhatsApp for 'whatsapp', got %+v", got)
	}
	if got, _ := findMatchingApp("vscode", dirs); got.Name != "Visual Studio Code" {
		t.Fatalf("expected Visual Studio Code for 'vscode', got %+v", got)
	}
	if got, _ := findMatchingApp("activity", dirs); got.Name != "Activity Monitor" {
		t.Fatalf("expected Activity Monitor for 'activity', got %+v", got)
	}
	if got, sample := findMatchingApp("DoesNotExistApp", dirs); got.Path != "" || len(sample) != 3 {
		t.Fatalf("expected empty match and 3 samples, got %+v sample=%v", got, sample)
	}
}

func TestAntigravityLoginFlowMock(t *testing.T) {
	tmpDir := t.TempDir()
	stateFile := filepath.Join(tmpDir, "auth_state.txt")
	if err := os.WriteFile(stateFile, []byte("olduser@gmail.com"), 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}

	mockBin := filepath.Join(tmpDir, "agy")
	script := `#!/bin/sh
STATE_FILE="` + stateFile + `"
if [ "$1" = "login" ] && [ "$2" = "--status" ]; then
  if [ -s "$STATE_FILE" ]; then
    echo "Signed in as $(cat "$STATE_FILE") (Google OAuth)."
    exit 0
  fi
  echo "Not signed in."
  exit 1
fi
if [ "$1" = "logout" ]; then
  rm -f "$STATE_FILE"
  echo "Signed out."
  exit 0
fi
if [ "$1" = "login" ] && [ "$2" = "--no-browser" ]; then
  echo "Open this URL in a browser to sign in with Google:"
  echo ""
  echo "  https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=mock&state=abc123"
  echo ""
  printf "Paste the authorization code (or full callback URL) and press Enter: "
  IFS= read -r code
  if [ "$code" = "VALID_CODE_42" ]; then
    printf "newuser@gmail.com" > "$STATE_FILE"
    echo "Successfully signed in as newuser@gmail.com!"
    exit 0
  fi
  echo "Invalid code: $code"
  exit 1
fi
exit 1
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock agy: %v", err)
	}
	t.Setenv("OPSDECK_AGY_BIN", mockBin)

	runner := newLocalToolRunner(nil)
	ctx := context.Background()

	// 1. Check initial status (logged in as olduser)
	statusRaw, err := runner.Execute(ctx, "antigravity_auth_status", nil)
	if err != nil || !strings.Contains(statusRaw, "olduser@gmail.com") {
		t.Fatalf("unexpected initial auth status: %q err=%v", statusRaw, err)
	}

	// 2. Start login (logs out previous user, returns OAuth URL)
	startRaw, err := runner.Execute(ctx, "antigravity_login_start", json.RawMessage(`{"open_in_mac_browser":false}`))
	if err != nil {
		t.Fatalf("antigravity_login_start failed: %v", err)
	}
	var startRes struct {
		AuthURL           string `json:"authUrl"`
		LoggedOutPrevious bool   `json:"loggedOutPrevious"`
	}
	if err := json.Unmarshal([]byte(startRaw), &startRes); err != nil {
		t.Fatalf("decode startRes: %v", err)
	}
	if !startRes.LoggedOutPrevious || !strings.HasPrefix(startRes.AuthURL, "https://accounts.google.com/o/oauth2/auth?") {
		t.Fatalf("unexpected startRes: %+v", startRes)
	}

	// 3. Submit code and verify new user signed in
	submitRaw, err := runner.Execute(ctx, "antigravity_login_submit_code", json.RawMessage(`{"code":"VALID_CODE_42"}`))
	if err != nil {
		t.Fatalf("antigravity_login_submit_code failed: %v", err)
	}
	if !strings.Contains(submitRaw, `"loggedIn": true`) || !strings.Contains(submitRaw, "newuser@gmail.com") {
		t.Fatalf("unexpected submit response: %s", submitRaw)
	}
}

func seedSummaryDB(t *testing.T, rootDir, id, title, preview, wsURI, modified string) {
	t.Helper()
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rootDir, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(rootDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatalf("open summary db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id text PRIMARY KEY, title text, preview text, status text, workspace_uris text, last_modified_time text)`); err != nil {
		t.Fatalf("create summary table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?, 'CASCADE_RUN_STATUS_IDLE', ?, ?)`, id, title, preview, wsURI, modified); err != nil {
		t.Fatalf("insert summary: %v", err)
	}
}

func TestAntigravityDualListReadAndPromptRouting(t *testing.T) {
	geminiDir := t.TempDir()
	t.Setenv("OPSDECK_GEMINI_DIR", geminiDir)

	appRoot := filepath.Join(geminiDir, "antigravity")
	cliRoot := filepath.Join(geminiDir, "antigravity-cli")

	wsDir := t.TempDir()
	wsURI, _ := json.Marshal([]string{"file://" + wsDir})

	appID := "app-1111"
	cliID := "cli-2222"
	seedSummaryDB(t, appRoot, appID, "ITAT Project", "PR Nathan check", string(wsURI), "2026-12-13 19:00:00")
	seedSummaryDB(t, cliRoot, cliID, "CLI Deploy", "Deploy task", "[]", "2026-12-13 18:00:00")

	// Mark cliID as an actual CLI DB file, and create Desktop App transcript.jsonl for appID.
	if err := os.MkdirAll(filepath.Join(cliRoot, "conversations"), 0o755); err != nil {
		t.Fatalf("mkdir cli conversations: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cliRoot, "conversations", cliID+".db"), []byte("sqlite"), 0o600); err != nil {
		t.Fatalf("write cli db marker: %v", err)
	}
	appLogsDir := filepath.Join(appRoot, "brain", appID, ".system_generated", "logs")
	if err := os.MkdirAll(appLogsDir, 0o755); err != nil {
		t.Fatalf("mkdir app logs: %v", err)
	}
	transcriptData := strings.Join([]string{
		`{"type":"USER_INPUT","created_at":"2026-12-13T18:50:00Z","content":"Tolong cek PR Nathan terbaru"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T18:51:00Z","content":"PR #42 dari Nathan sudah dicek dan butuh review UI."}`,
		`{"type":"CHECKPOINT","created_at":"2026-12-13T18:52:00Z","content":"PR #42 waiting review."}`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(appLogsDir, "transcript.jsonl"), []byte(transcriptData), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	// Verify list merges both sources cleanly
	evCh := make(chan agenthub.JobEvent, 8)
	runner := newLocalToolRunner(func(ev agenthub.JobEvent) { evCh <- ev })
	ctx := context.Background()

	listRaw, err := runner.Execute(ctx, "antigravity_list_conversations", json.RawMessage(`{"limit":10}`))
	if err != nil {
		t.Fatalf("listConversations failed: %v", err)
	}
	if !strings.Contains(listRaw, `"source": "app"`) || !strings.Contains(listRaw, `"source": "cli"`) || !strings.Contains(listRaw, wsDir) {
		t.Fatalf("expected dual cli+app entries with workspacePath, got:\n%s", listRaw)
	}

	// Verify read_conversation extracts turns & rejects traversal ID
	readRaw, err := runner.Execute(ctx, "antigravity_read_conversation", json.RawMessage(`{"conversation_id":"app-1111","limit":5}`))
	if err != nil {
		t.Fatalf("readConversation failed: %v", err)
	}
	if !strings.Contains(readRaw, "PR #42 dari Nathan sudah dicek") || !strings.Contains(readRaw, "PR #42 waiting review.") {
		t.Fatalf("expected transcript turns + checkpoint, got:\n%s", readRaw)
	}
	if _, err := runner.Execute(ctx, "antigravity_read_conversation", json.RawMessage(`{"conversation_id":"../etc/passwd"}`)); err == nil {
		t.Fatalf("expected path traversal rejection")
	}

	// Mock agy binary capturing CLI args & cwd
	argsDump := filepath.Join(geminiDir, "agy_args.txt")
	mockAgy := filepath.Join(geminiDir, "agy")
	mockScript := `#!/bin/sh
if [ "$1" = "login" ] && [ "$2" = "--status" ]; then
  echo "Signed in as user@gmail.com."
  exit 0
fi
printf "%s\n" "$@" > "` + argsDump + `"
printf '{"conversation_id":"new-cli-999","status":"SUCCESS","response":"PR Nathan #42 butuh review Anda."}\n'
`
	if err := os.WriteFile(mockAgy, []byte(mockScript), 0o755); err != nil {
		t.Fatalf("write mock agy: %v", err)
	}
	t.Setenv("OPSDECK_AGY_BIN", mockAgy)

	// App conversation routes WITHOUT --resume and injects transcript context
	startRaw, err := runner.Execute(ctx, "antigravity_send_prompt", json.RawMessage(`{"conversation_id":"app-1111","prompt":"apakah butuh review?"}`))
	if err != nil {
		t.Fatalf("send_prompt app failed: %v", err)
	}
	if !strings.Contains(startRaw, `"mode": "new_cli_from_app_context"`) {
		t.Fatalf("expected new_cli_from_app_context mode, got: %s", startRaw)
	}
	deadline := time.After(3 * time.Second)
	var completed agenthub.JobEvent
	for completed.Status != "completed" {
		select {
		case ev := <-evCh:
			if ev.Status == "completed" || ev.Status == "failed" {
				completed = ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for mock agy job completion")
		}
	}
	if completed.Status != "completed" || completed.ConversationID != "new-cli-999" {
		t.Fatalf("unexpected completed event: %+v", completed)
	}
	argsBytes, err := os.ReadFile(argsDump)
	if err != nil {
		t.Fatalf("read argsDump: %v", err)
	}
	argsStr := string(argsBytes)
	if strings.Contains(argsStr, "--resume") || !strings.Contains(argsStr, "PR #42 dari Nathan sudah dicek") {
		t.Fatalf("expected no --resume and injected app context, got args:\n%s", argsStr)
	}

	// CLI conversation routes WITH --resume <cliID>
	startCliRaw, err := runner.Execute(ctx, "antigravity_send_prompt", json.RawMessage(`{"conversation_id":"cli-2222","prompt":"lanjut"}`))
	if err != nil || !strings.Contains(startCliRaw, `"mode": "cli_resume"`) {
		t.Fatalf("expected cli_resume mode, got %q err=%v", startCliRaw, err)
	}
	deadline2 := time.After(3 * time.Second)
	for {
		select {
		case ev := <-evCh:
			if ev.Status == "completed" || ev.Status == "failed" {
				argsBytes2, _ := os.ReadFile(argsDump)
				if !strings.Contains(string(argsBytes2), "--resume\ncli-2222") {
					t.Fatalf("expected --resume cli-2222, got:\n%s", string(argsBytes2))
				}
				return
			}
		case <-deadline2:
			t.Fatalf("timed out waiting for cli_resume job")
		}
	}
}

func TestWaitForMacAppReadySlowLaunchAndSplashTransition(t *testing.T) {
	var calls atomic.Int32
	runner := &localToolRunner{
		pollInterval:  10 * time.Millisecond,
		splashWaitMax: 500 * time.Millisecond,
		activateDelay: 200 * time.Millisecond,
		skipSettle:    true,
		probeAppState: func(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
			n := calls.Add(1)
			switch {
			case n == 1:
				return macAppWindowState{FrontmostName: "Brave Browser", Running: false}, nil
			case n == 2:
				return macAppWindowState{
					FrontmostName: "Brave Browser", Running: true, MatchedName: "Cisco Packet Tracer",
					MatchedBundleID: bundleID, FinishedLaunching: true, Frontmost: false, WindowCount: 0,
				}, nil
			case n <= 4:
				return macAppWindowState{
					FrontmostName: "Cisco Packet Tracer", Running: true, MatchedName: "Cisco Packet Tracer",
					MatchedBundleID: bundleID, FinishedLaunching: true, Frontmost: true,
					WindowCount: 1, LargestWidth: 420, LargestHeight: 260,
				}, nil
			default:
				return macAppWindowState{
					FrontmostName: "Cisco Packet Tracer", Running: true, MatchedName: "Cisco Packet Tracer",
					MatchedBundleID: bundleID, FinishedLaunching: true, Frontmost: true,
					WindowCount: 1, LargestWidth: 1440, LargestHeight: 875,
				}, nil
			}
		},
	}

	res := runner.waitForMacAppReady(
		context.Background(),
		macAppTarget{AppName: "Cisco Packet Tracer", BundleID: "com.netacad.PacketTracer8.2.2"},
		macAppWindowState{Running: false, FrontmostBundleID: "com.brave.Browser"},
		appWaitOptions{Timeout: 1 * time.Second, Kind: "file"},
	)
	if !res.Ready || !res.Frontmost || res.LargestWidth != 1440 || res.LargestHeight != 875 {
		t.Fatalf("expected ready main workspace window after splash transition, got %+v", res)
	}
	if calls.Load() < 5 {
		t.Fatalf("expected >= 5 polls to wait past splash screen, got %d", calls.Load())
	}
}

func TestWaitForMacAppReadyActivatesBackgroundApp(t *testing.T) {
	var activated atomic.Int32
	runner := &localToolRunner{
		pollInterval:  10 * time.Millisecond,
		splashWaitMax: 50 * time.Millisecond,
		activateDelay: 25 * time.Millisecond,
		skipSettle:    true,
		probeAppState: func(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
			isFront := activated.Load() > 0
			frontName := "Brave Browser"
			if isFront {
				frontName = "Cisco Packet Tracer"
			}
			return macAppWindowState{
				FrontmostName:     frontName,
				Running:           true,
				MatchedName:       "Cisco Packet Tracer",
				MatchedBundleID:   bundleID,
				FinishedLaunching: true,
				Frontmost:         isFront,
				WindowCount:       1,
				LargestWidth:      1200,
				LargestHeight:     800,
			}, nil
		},
		activateApp: func(ctx context.Context, bundleID, appName string) error {
			activated.Add(1)
			return nil
		},
	}

	res := runner.waitForMacAppReady(
		context.Background(),
		macAppTarget{AppName: "Cisco Packet Tracer", BundleID: "com.netacad.PacketTracer8.2.2"},
		macAppWindowState{Running: true, FrontmostBundleID: "com.brave.Browser"},
		appWaitOptions{Timeout: 500 * time.Millisecond, Kind: "app"},
	)
	if !res.Ready || !res.Frontmost {
		t.Fatalf("expected ready frontmost app after activate nudge, got %+v", res)
	}
	if activated.Load() != 1 {
		t.Fatalf("expected activateApp called once, got %d", activated.Load())
	}
}

func TestWaitForMacAppReadyTimeoutReturnsDiagnostic(t *testing.T) {
	runner := &localToolRunner{
		pollInterval:  15 * time.Millisecond,
		splashWaitMax: 50 * time.Millisecond,
		activateDelay: 40 * time.Millisecond,
		skipSettle:    true,
		probeAppState: func(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
			return macAppWindowState{
				FrontmostName:     "Brave Browser",
				FrontmostBundleID: "com.brave.Browser",
				Running:           true,
				MatchedName:       "Cisco Packet Tracer",
				MatchedBundleID:   bundleID,
				FinishedLaunching: true,
				Frontmost:         false,
				WindowCount:       0,
			}, nil
		},
		activateApp: func(ctx context.Context, bundleID, appName string) error { return nil },
	}

	res := runner.waitForMacAppReady(
		context.Background(),
		macAppTarget{AppName: "Cisco Packet Tracer", BundleID: "com.netacad.PacketTracer8.2.2"},
		macAppWindowState{Running: false, FrontmostBundleID: "com.brave.Browser"},
		appWaitOptions{Timeout: 120 * time.Millisecond, Kind: "file"},
	)
	if res.Ready {
		t.Fatalf("expected Ready=false on timeout, got %+v", res)
	}
	if res.FrontmostApp != "Brave Browser" || !strings.Contains(res.Note, "wait_for_app") {
		t.Fatalf("expected diagnostic FrontmostApp and wait_for_app note, got %+v", res)
	}
}

func TestWaitForMacAppReadyAlreadyRunningSmallApp(t *testing.T) {
	runner := &localToolRunner{
		pollInterval:  10 * time.Millisecond,
		splashWaitMax: 45 * time.Millisecond,
		activateDelay: 30 * time.Millisecond,
		skipSettle:    true,
		probeAppState: func(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
			return macAppWindowState{
				FrontmostName:     "Calculator",
				FrontmostBundleID: "com.apple.calculator",
				Running:           true,
				MatchedName:       "Calculator",
				MatchedBundleID:   "com.apple.calculator",
				FinishedLaunching: true,
				Frontmost:         true,
				WindowCount:       1,
				LargestWidth:      360,
				LargestHeight:     400,
			}, nil
		},
	}

	res := runner.waitForMacAppReady(
		context.Background(),
		macAppTarget{AppName: "Calculator", BundleID: "com.apple.calculator"},
		macAppWindowState{Running: false, FrontmostBundleID: "com.brave.Browser"},
		appWaitOptions{Timeout: 500 * time.Millisecond, Kind: "app"},
	)
	if !res.Ready || !res.Frontmost || res.WindowCount != 1 {
		t.Fatalf("expected small persistent window to stabilize after splashWaitMax, got %+v", res)
	}
}

func TestSaveUploadedFileDefaultDownloadsAndCollision(t *testing.T) {
	tempHome := t.TempDir()
	t.Setenv("HOME", tempHome)

	runner := newLocalToolRunner(nil)
	ctx := context.Background()
	payload1 := base64.StdEncoding.EncodeToString([]byte("packet-v1"))
	payload2 := base64.StdEncoding.EncodeToString([]byte("packet-v2"))
	payload3 := base64.StdEncoding.EncodeToString([]byte("packet-v3"))

	// 1. Default destination saves into ~/Downloads and auto-creates it.
	raw1, err := runner.Execute(ctx, "__mac_save_file", json.RawMessage(`{"filename":"../sample.pkt","data_base64":"`+payload1+`"}`))
	if err != nil {
		t.Fatalf("first save failed: %v", err)
	}
	expected1 := filepath.Join(tempHome, "Downloads", "sample.pkt")
	if !strings.Contains(raw1, `"path": "`+expected1+`"`) {
		t.Fatalf("expected save into %s, got: %s", expected1, raw1)
	}
	b1, _ := os.ReadFile(expected1)
	if string(b1) != "packet-v1" {
		t.Fatalf("unexpected file contents: %q", string(b1))
	}

	// 2. Second save without overwrite auto-numbers to sample (1).pkt.
	raw2, err := runner.Execute(ctx, "__mac_save_file", json.RawMessage(`{"filename":"sample.pkt","data_base64":"`+payload2+`"}`))
	if err != nil {
		t.Fatalf("collision save failed: %v", err)
	}
	expected2 := filepath.Join(tempHome, "Downloads", "sample (1).pkt")
	if !strings.Contains(raw2, `"path": "`+expected2+`"`) {
		t.Fatalf("expected numbered save into %s, got: %s", expected2, raw2)
	}

	// 3. Overwrite=true updates existing sample.pkt cleanly.
	raw3, err := runner.Execute(ctx, "__mac_save_file", json.RawMessage(`{"filename":"sample.pkt","data_base64":"`+payload3+`","overwrite":true}`))
	if err != nil || !strings.Contains(raw3, `"overwritten": true`) {
		t.Fatalf("expected overwrite=true on %s, got: %s err=%v", expected1, raw3, err)
	}
	b3, _ := os.ReadFile(expected1)
	if string(b3) != "packet-v3" {
		t.Fatalf("expected overwritten contents, got: %q", string(b3))
	}

	// 4. Custom destination directory works with tilde expansion.
	customOut, err := runner.Execute(ctx, "__mac_save_file", json.RawMessage(`{"filename":"notes.txt","destination_dir":"~/Desktop/LabFiles","data_base64":"`+payload1+`"}`))
	if err != nil {
		t.Fatalf("custom destination save failed: %v", err)
	}
	expectedCustom := filepath.Join(tempHome, "Desktop", "LabFiles", "notes.txt")
	if !strings.Contains(customOut, `"path": "`+expectedCustom+`"`) {
		t.Fatalf("expected custom path %s, got: %s", expectedCustom, customOut)
	}
}

func TestReadTranscriptDetailsModelAndSkills(t *testing.T) {
	geminiDir := t.TempDir()
	t.Setenv("OPSDECK_GEMINI_DIR", geminiDir)

	appRoot := filepath.Join(geminiDir, "antigravity")
	orchID := "app-orch-1"
	hydroID := "app-hydro-2"
	seedSummaryDB(t, appRoot, orchID, "Orch Chat", "check", "", "2026-12-13 20:00:00")
	seedSummaryDB(t, appRoot, hydroID, "Hydro Chat", "check", "", "2026-12-13 20:01:00")

	sampleWorkspace, _ := filepath.Abs("../..")
	orchLog := filepath.Join(appRoot, "brain", orchID, ".system_generated", "logs", "transcript.jsonl")
	_ = os.MkdirAll(filepath.Dir(orchLog), 0o755)
	_ = os.WriteFile(orchLog, []byte(strings.Join([]string{
		`{"type":"USER_INPUT","created_at":"2026-12-13T12:00:00Z","content":"read /Users/tester/.gemini/config/plugins/antislop/skills/antislop/SKILL.md and ` + sampleWorkspace + `"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T12:00:05Z","model":"gemini-4-neon-high","content":"Planning with exit_plan_mode"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T12:00:10Z","model":"gemini-4-hydrogen-high","content":"Implementing fix"}`,
	}, "\n")), 0o600)

	hydroLog := filepath.Join(appRoot, "brain", hydroID, ".system_generated", "logs", "transcript.jsonl")
	_ = os.MkdirAll(filepath.Dir(hydroLog), 0o755)
	_ = os.WriteFile(hydroLog, []byte(strings.Join([]string{
		`{"type":"USER_INPUT","created_at":"2026-12-13T12:05:00Z","content":"fix bug quickly"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T12:05:04Z","model":"gemini-4-hydrogen-high","content":"Done"}`,
	}, "\n")), 0o600)

	dOrch, err := readTranscriptDetails(orchID, 6)
	if err != nil {
		t.Fatalf("readTranscriptDetails orch failed: %v", err)
	}
	if dOrch.DetectedModel != "gemini-pro-orchestrator-neon" {
		t.Fatalf("expected gemini-pro-orchestrator-neon, got %q", dOrch.DetectedModel)
	}
	if len(dOrch.ActiveSkills) != 1 || !strings.HasSuffix(dOrch.ActiveSkills[0], "antislop/SKILL.md") {
		t.Fatalf("expected active antislop SKILL.md extracted, got %+v", dOrch.ActiveSkills)
	}
	if projectPathRe.MatchString(sampleWorkspace) {
		if dOrch.DetectedWorkspace != sampleWorkspace {
			t.Fatalf("expected workspace fallback detected (%q), got %q", sampleWorkspace, dOrch.DetectedWorkspace)
		}
	}

	dHydro, err := readTranscriptDetails(hydroID, 6)
	if err != nil {
		t.Fatalf("readTranscriptDetails hydro failed: %v", err)
	}
	if dHydro.DetectedModel != "gemini-4-hydrogen-high" {
		t.Fatalf("expected gemini-4-hydrogen-high, got %q", dHydro.DetectedModel)
	}

	if got := normalizeAgyModel("Orchestrator"); got != "gemini-pro-orchestrator-neon" {
		t.Fatalf("unexpected alias for Orchestrator: %q", got)
	}
	if got := normalizeAgyModel("hydrogen high"); got != "gemini-4-hydrogen-high" {
		t.Fatalf("unexpected alias for hydrogen high: %q", got)
	}

	// Verify startAntigravityPrompt forwards auto-detected --model & explicit --model/--effort overrides to agy CLI.
	tmpDir := t.TempDir()
	argsDump := filepath.Join(tmpDir, "agy_args.txt")
	mockBin := filepath.Join(tmpDir, "agy")
	script := `#!/bin/sh
if [ "$1" = "login" ] && [ "$2" = "--status" ]; then
  echo "Signed in"
  exit 0
fi
printf "%s\n" "$@" > "` + argsDump + `"
echo '{"conversation_id":"cli-fork-1","status":"SUCCESS","response":"ok"}'
`
	_ = os.WriteFile(mockBin, []byte(script), 0o755)
	t.Setenv("OPSDECK_AGY_BIN", mockBin)

	evCh := make(chan agenthub.JobEvent, 4)
	runner := newLocalToolRunner(func(ev agenthub.JobEvent) { evCh <- ev })

	resRaw, err := runner.Execute(context.Background(), "antigravity_send_prompt", json.RawMessage(`{"conversation_id":"`+orchID+`","prompt":"lanjut","effort":"high"}`))
	if err != nil {
		t.Fatalf("antigravity_send_prompt failed: %v", err)
	}
	if !strings.Contains(resRaw, `"model": "gemini-pro-orchestrator-neon"`) || !strings.Contains(resRaw, `"effort": "high"`) {
		t.Fatalf("expected carried model and effort in response, got: %s", resRaw)
	}

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-evCh:
			if ev.Status == "completed" || ev.Status == "failed" {
				rawArgs, _ := os.ReadFile(argsDump)
				argsStr := string(rawArgs)
				if !strings.Contains(argsStr, "--model\ngemini-pro-orchestrator-neon") ||
					!strings.Contains(argsStr, "--effort\nhigh") ||
					!strings.Contains(argsStr, "antislop/SKILL.md") {
					t.Fatalf("expected --model, --effort, and active SKILL.md in forked CLI args, got:\n%s", argsStr)
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for agy CLI job")
		}
	}
}

func TestAntigravityListFiltersMirroredAppRowsAndDeleteTool(t *testing.T) {
	geminiDir := t.TempDir()
	t.Setenv("OPSDECK_GEMINI_DIR", geminiDir)

	appRoot := filepath.Join(geminiDir, "antigravity")
	cliRoot := filepath.Join(geminiDir, "antigravity-cli")

	appMirroredID := "app-mirrored-99"
	cliRealID := "cli-del-1"

	// Mirror an app session into cliRoot summaries DB without a cli conversations/*.db file,
	// while giving appRoot its actual conversations/*.db file.
	seedSummaryDB(t, appRoot, appMirroredID, "Desktop App Only", "app chat", "[]", "2026-12-13 20:05:00")
	seedSummaryDB(t, cliRoot, appMirroredID, "Desktop App Only", "app chat", "[]", "2026-12-13 20:05:00")
	seedSummaryDB(t, cliRoot, cliRealID, "Real CLI Chat", "cli chat", "[]", "2026-12-13 20:06:00")

	_ = os.MkdirAll(filepath.Join(appRoot, "conversations"), 0o755)
	_ = os.WriteFile(filepath.Join(appRoot, "conversations", appMirroredID+".db"), []byte("app-db"), 0o600)
	_ = os.MkdirAll(filepath.Join(cliRoot, "conversations"), 0o755)
	_ = os.WriteFile(filepath.Join(cliRoot, "conversations", cliRealID+".db"), []byte("cli-db"), 0o600)
	_ = os.MkdirAll(filepath.Join(cliRoot, "brain", cliRealID), 0o755)

	tmpDir := t.TempDir()
	cleanDump := filepath.Join(tmpDir, "clean_args.txt")
	mockBin := filepath.Join(tmpDir, "agy")
	script := `#!/bin/sh
printf "%s\n" "$@" > "` + cleanDump + `"
echo "Cleaned 1 conversation"
`
	_ = os.WriteFile(mockBin, []byte(script), 0o755)
	t.Setenv("OPSDECK_AGY_BIN", mockBin)

	runner := newLocalToolRunner(nil)
	ctx := context.Background()

	// source="cli" must ONLY return cliRealID, filtering out appMirroredID.
	cliListRaw, err := runner.Execute(ctx, "antigravity_list_conversations", json.RawMessage(`{"source":"cli","limit":10}`))
	if err != nil {
		t.Fatalf("list source=cli failed: %v", err)
	}
	if strings.Contains(cliListRaw, appMirroredID) || !strings.Contains(cliListRaw, cliRealID) {
		t.Fatalf("expected only %s in source=cli listing, got: %s", cliRealID, cliListRaw)
	}

	// Deleting both IDs must skip appMirroredID and delete cliRealID.
	delRaw, err := runner.Execute(ctx, "antigravity_delete_conversation", json.RawMessage(`{"conversation_ids":["`+appMirroredID+`","`+cliRealID+`"]}`))
	if err != nil {
		t.Fatalf("antigravity_delete_conversation failed: %v", err)
	}
	var delRes struct {
		Deleted           []string `json:"deleted"`
		SkippedDesktopApp []struct {
			ConversationID string `json:"conversationId"`
		} `json:"skippedDesktopApp"`
	}
	if err := json.Unmarshal([]byte(delRaw), &delRes); err != nil {
		t.Fatalf("decode delete response: %v (raw=%s)", err, delRaw)
	}
	if len(delRes.Deleted) != 1 || delRes.Deleted[0] != cliRealID {
		t.Fatalf("expected [%s] deleted, got: %+v", cliRealID, delRes)
	}
	if len(delRes.SkippedDesktopApp) != 1 || delRes.SkippedDesktopApp[0].ConversationID != appMirroredID {
		t.Fatalf("expected [%s] skipped as Desktop App chat, got: %+v", appMirroredID, delRes)
	}

	cleanArgs, _ := os.ReadFile(cleanDump)
	if !strings.Contains(string(cleanArgs), "conversations\nclean\n--yes\n"+cliRealID) {
		t.Fatalf("expected agy conversations clean --yes %s, got:\n%s", cliRealID, string(cleanArgs))
	}
	if _, err := os.Stat(filepath.Join(appRoot, "conversations", appMirroredID+".db")); err != nil {
		t.Fatalf("Desktop App DB must remain untouched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cliRoot, "conversations", cliRealID+".db")); !os.IsNotExist(err) {
		t.Fatalf("expected CLI DB removed, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(cliRoot, "brain", cliRealID)); !os.IsNotExist(err) {
		t.Fatalf("expected CLI brain dir removed, got err=%v", err)
	}
}
