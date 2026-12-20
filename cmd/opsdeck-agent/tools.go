package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/docker"
)

type localJobState struct {
	JobID          string `json:"jobId"`
	SessionID      string `json:"sessionId"`
	ConversationID string `json:"conversationId,omitempty"`
	Title          string `json:"title,omitempty"`
	Status         string `json:"status"`
	Summary        string `json:"summary,omitempty"`
	Output         string `json:"output,omitempty"`
	Error          string `json:"error,omitempty"`
	StartedAt      string `json:"startedAt"`
	FinishedAt     string `json:"finishedAt,omitempty"`
}

type pendingAgyLogin struct {
	id        string
	authURL   string
	stdin     io.WriteCloser
	cancel    context.CancelFunc
	doneCh    chan error
	bufMu     sync.Mutex
	outBuf    strings.Builder
	startedAt time.Time
}

type macAppTarget struct {
	AppName  string `json:"appName,omitempty"`
	AppPath  string `json:"appPath,omitempty"`
	BundleID string `json:"bundleId,omitempty"`
}

type macAppWindowState struct {
	FrontmostName        string `json:"frontmostName"`
	FrontmostBundleID    string `json:"frontmostBundleId"`
	Running              bool   `json:"running"`
	PID                  int    `json:"pid"`
	MatchedName          string `json:"matchedName"`
	MatchedBundleID      string `json:"matchedBundleId"`
	FinishedLaunching    bool   `json:"finishedLaunching"`
	Frontmost            bool   `json:"frontmost"`
	WindowCount          int    `json:"windowCount"`
	LargestWidth         int    `json:"largestWidth"`
	LargestHeight        int    `json:"largestHeight"`
	WindowTitle          string `json:"windowTitle,omitempty"`
	InteractiveCount     int    `json:"interactiveCount,omitempty"`
	HasProgressOnly      bool   `json:"hasProgressOnly,omitempty"`
	AccessibilityTrusted bool   `json:"accessibilityTrusted,omitempty"`
	ScreenLocked         bool   `json:"screenLocked"`
}

type appWaitOptions struct {
	Timeout    time.Duration
	Kind       string
	SkipSettle bool
}

type appWaitResult struct {
	Ready         bool   `json:"ready"`
	Frontmost     bool   `json:"frontmost"`
	Running       bool   `json:"running"`
	AppName       string `json:"appName,omitempty"`
	BundleID      string `json:"bundleId,omitempty"`
	WindowCount   int    `json:"windowCount"`
	LargestWidth  int    `json:"largestWidth,omitempty"`
	LargestHeight int    `json:"largestHeight,omitempty"`
	FrontmostApp  string `json:"frontmostApp,omitempty"`
	ScreenLocked  bool   `json:"screenLocked"`
	WaitedSeconds string `json:"waitedSeconds"`
	Note          string `json:"note,omitempty"`
}

type localToolRunner struct {
	deviceID     string
	emitJobEvent func(agenthub.JobEvent)
	dockerClient *docker.Client

	mu              sync.Mutex
	jobs            map[string]*localJobState
	pendingLogin    *pendingAgyLogin
	desktop         desktopBackend
	desktopState    *desktopEngineState
	probeAppState   func(ctx context.Context, bundleID, appName string) (macAppWindowState, error)
	activateApp     func(ctx context.Context, bundleID, appName string) error
	pollInterval    time.Duration
	splashWaitMax   time.Duration
	activateDelay   time.Duration
	canvasSettle    time.Duration
	actSettleDelay  time.Duration
	flowColdTimeout time.Duration
	flowWarmTimeout time.Duration
	skipSettle      bool
}

func newLocalToolRunner(emit func(agenthub.JobEvent)) *localToolRunner {
	backend := newDefaultDesktopBackend()
	return &localToolRunner{
		deviceID:      "macbook",
		emitJobEvent:  emit,
		jobs:          make(map[string]*localJobState),
		desktop:       backend,
		desktopState:  &desktopEngineState{activeCancels: make(map[uint64]context.CancelFunc)},
		probeAppState: backend.ProbeApp,
		activateApp:   backend.ActivateApp,
		pollInterval:  250 * time.Millisecond,
		splashWaitMax: 8 * time.Second,
		activateDelay: 2 * time.Second,
		canvasSettle:  600 * time.Millisecond,
	}
}

func (r *localToolRunner) effectiveDeviceID() string {
	if strings.TrimSpace(r.deviceID) != "" {
		return r.deviceID
	}
	return "macbook"
}

func (r *localToolRunner) toolSpecs() []agenthub.RemoteToolSpec {
	return platformToolSpecs(r)
}

func (r *localToolRunner) macToolSpecs() []agenthub.RemoteToolSpec {
	return []agenthub.RemoteToolSpec{
		{
			Name:        "antigravity_list_conversations",
			Description: "List or search Antigravity conversations on MacBook across both agy CLI (resumableByCli=true) and Antigravity Desktop App (resumableByCli=false).",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"query": {"type": "string", "description": "Optional search keyword in conversation title, preview, or workspace"},
					"source": {"type": "string", "description": "'all' (default), 'cli', or 'app'"},
					"limit": {"type": "integer", "description": "Max conversations to return (default 15)"}
				}
			}`),
		},
		{
			Name:        "antigravity_read_conversation",
			Description: "Read recent user/assistant messages and metadata from an Antigravity Desktop App or CLI conversation transcript (read-only).",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"conversation_id": {"type": "string", "description": "Antigravity conversation UUID from antigravity_list_conversations"},
					"limit": {"type": "integer", "description": "Max recent message turns to return (default 8, max 20)"}
				},
				"required": ["conversation_id"]
			}`),
		},
		{
			Name:                 "antigravity_send_prompt",
			Description:          "Send a prompt asynchronously via agy CLI. If conversation_id is a CLI conversation, resumes it directly; if it belongs to the Desktop App, automatically starts a new resumable CLI session preloaded with that chat's recent context, workspace, active SKILL.md paths, and detected model (e.g. orchestrator or hydrogen high). Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"conversation_id": {"type": "string", "description": "Antigravity conversation UUID from antigravity_list_conversations"},
					"project": {"type": "string", "description": "Optional project name/id if starting a new conversation instead of passing conversation_id"},
					"workspace_dir": {"type": "string", "description": "Optional local folder path on MacBook to run agy in"},
					"model": {"type": "string", "description": "Optional model or alias ('orchestrator', 'hydrogen high', or exact ID like 'gemini-pro-orchestrator-neon'); auto-detected from original chat if omitted"},
					"effort": {"type": "string", "description": "Optional reasoning effort level: none, low, medium, high, xhigh, or max"},
					"prompt": {"type": "string", "description": "Prompt text to send to Antigravity"},
					"dangerously_skip_permissions": {"type": "boolean", "description": "Auto-approve all CLI tool permissions without prompting"}
				},
				"required": ["prompt"]
			}`),
		},
		{
			Name:                 "antigravity_delete_conversation",
			Description:          "Delete one or more saved Antigravity CLI (agy) conversations cleanly via `agy conversations clean --yes` and remove any stale CLI summary index rows. Only deletes agy CLI sessions (never touches Antigravity Desktop App chats). Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"conversation_id": {"type": "string", "description": "Single agy CLI conversation UUID to delete"},
					"conversation_ids": {"type": "array", "items": {"type": "string"}, "description": "Multiple agy CLI conversation UUIDs to delete"}
				}
			}`),
		},
		{
			Name:        "antigravity_job_status",
			Description: "Check status or output of background Antigravity jobs launched on MacBook.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"job_id": {"type": "string", "description": "Optional specific job ID; omit to list recent jobs"}
				}
			}`),
		},
		{
			Name:        "antigravity_auth_status",
			Description: "Check whether the Antigravity CLI (`agy`) is currently signed in on MacBook and whether a login code is pending.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {}
			}`),
		},
		{
			Name:                 "antigravity_login_start",
			Description:          "Sign in (or logout and re-login to switch Google account) for the Antigravity CLI (`agy`) on MacBook. Starts `agy login --no-browser`, optionally opens the Google OAuth URL in the MacBook browser, and returns the clickable URL so the user can copy/paste the resulting authorization code back in chat. Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"open_in_mac_browser": {"type": "boolean", "description": "Open the Google OAuth URL in the MacBook default browser automatically (default true)"}
				}
			}`),
		},
		{
			Name:        "antigravity_login_submit_code",
			Description: "Submit the Google OAuth authorization code (or full callback URL) pasted by the user to finish a pending `antigravity_login_start` session.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"code": {"type": "string", "description": "Authorization code or full https://antigravity.google/oauth-callback?... URL pasted by the user"}
				},
				"required": ["code"]
			}`),
		},
		{
			Name:                 "mac_run_shell",
			Description:          "Run a zsh shell command on the user's MacBook (/bin/zsh -c). Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"command": {"type": "string", "description": "Shell command to run on MacBook"},
					"cwd": {"type": "string", "description": "Optional working directory path"}
				},
				"required": ["command"]
			}`),
		},
		{
			Name:                 "mac_open_app_or_url",
			Description:          "Open an application name (searches /Applications automatically), file/folder path (e.g. a .pkt file), or URL on the user's MacBook via macOS `open`. By default waits until the target or default-handler app finishes launching and displays a foreground window before returning. Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"target": {"type": "string", "description": "App name (e.g. 'WhatsApp'), URL (e.g. 'https://...'), or file/folder path to open"},
					"wait_until_ready": {"type": "boolean", "description": "Wait for the target/handler app to launch and show a foreground window before returning (default true)"},
					"wait_timeout_seconds": {"type": "integer", "description": "Max seconds (3-45, default 30) to wait for the app window to appear"}
				},
				"required": ["target"]
			}`),
		},
		{
			Name:        "mac_take_screenshot",
			Description: "Capture the current MacBook screen and attach the image ONLY for the user to see in the chat reply (ONLY use when the user explicitly asks for a screenshot/ss). IMPORTANT: You CANNOT see images returned by mac_take_screenshot; NEVER use it to inspect UI state, check loading, or find buttons — use desktop_observe_ui (AX View Tree) instead, or desktop_observe_screen only for true canvas areas.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"wait_for_app": {"type": "string", "description": "Optional app name (e.g. 'Cisco Packet Tracer') or bundle ID (e.g. 'com.netacad.PacketTracer8.2.2') to wait for until frontmost with a visible window before capturing"},
					"wait_timeout_seconds": {"type": "integer", "description": "Max seconds (3-45, default 25) to wait when wait_for_app is set"},
					"delay_seconds": {"type": "integer", "description": "Optional extra delay in seconds (0-30, default 0) before capturing"},
					"display": {"type": "integer", "description": "Optional display number (1-4, default 1)"},
					"caption": {"type": "string", "description": "Optional caption describing what was captured"}
				}
			}`),
		},
		{
			Name:        "desktop_list_windows",
			Description: "List visible macOS windows and frontmost app details with logical screen dimensions, Accessibility trust status, and normalized window bounds [0,1]. Fast (<15ms), zero vision tokens.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {}
			}`),
		},
		{
			Name:        "desktop_observe_ui",
			Description: "Scan the frontmost macOS app Accessibility (AXUIElement) view tree (enabling AXEnhancedUserInterface for Chromium/Electron/WhatsApp). Returns interactive elements with ref IDs (e1, e2...), normalized bounds, SemanticLocators, and canvasLikely flag.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"app": {"type": "string", "description": "Optional app name or bundle ID to wait for/focus before observing"},
					"wait_for_app": {"type": "string", "description": "Optional app name or bundle ID to wait until ready via cold-start readiness gate"},
					"wait_timeout_seconds": {"type": "integer", "description": "Optional max seconds (1-45) to wait for app readiness"},
					"max_elements": {"type": "integer", "description": "Max interactive elements to return (10-250, default 120)"},
					"max_depth": {"type": "integer", "description": "Max AX tree depth (4-40, default 28)"}
				}
			}`),
		},
		{
			Name:        "desktop_act",
			Description: "Execute a native macOS GUI action (click, double_click, right_click, type, key, scroll, drag, focus_window, wait) using cached ref IDs or normalized [0,1] coordinates, with physical mouse takeover guard and post-action UI delta.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"action": {"type": "string", "enum": ["click", "double_click", "right_click", "type", "key", "scroll", "drag", "focus_window", "wait"], "description": "GUI action to execute"},
					"ref": {"type": "string", "description": "Element ref ID from desktop_observe_ui (e.g. 'e3')"},
					"snapshot_id": {"type": "string", "description": "Optional snapshotId from desktop_observe_ui (defaults to latest)"},
					"x": {"type": "number", "description": "Normalized X coordinate [0,1] when ref is omitted"},
					"y": {"type": "number", "description": "Normalized Y coordinate [0,1] when ref is omitted"},
					"to_ref": {"type": "string", "description": "Target element ref for drag action"},
					"to_x": {"type": "number", "description": "Normalized target X [0,1] for drag action"},
					"to_y": {"type": "number", "description": "Normalized target Y [0,1] for drag action"},
					"text": {"type": "string", "description": "Text to type for type action"},
					"clear_first": {"type": "boolean", "description": "Send Cmd+A + Backspace before typing"},
					"chord": {"type": "array", "items": {"type": "string"}, "description": "Key chord array, e.g. [\"Command\",\"L\"], [\"Return\"], [\"Escape\"]"},
					"direction": {"type": "string", "enum": ["up", "down", "left", "right"], "description": "Scroll direction"},
					"amount": {"type": "integer", "description": "Scroll tick amount (default 5)"},
					"dx": {"type": "integer", "description": "Raw horizontal scroll delta"},
					"dy": {"type": "integer", "description": "Raw vertical scroll delta"},
					"app": {"type": "string", "description": "App name or bundle ID for focus_window"},
					"wait_ms": {"type": "integer", "description": "Wait duration in ms (50-10000) for wait action"},
					"wait_timeout_seconds": {"type": "integer", "description": "Timeout seconds for focus_window readiness gate"}
				},
				"required": ["action"]
			}`),
		},
		{
			Name:        "desktop_observe_screen",
			Description: "On-demand JPEG vision capture (max 1280px wide, optional normalized ROI crop) for canvas apps (e.g. Packet Tracer/Figma) or when AX view tree is insufficient.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"roi": {
						"type": "object",
						"description": "Optional normalized [0,1] region of interest crop",
						"properties": {
							"x": {"type": "number"},
							"y": {"type": "number"},
							"w": {"type": "number"},
							"h": {"type": "number"}
						}
					}
				}
			}`),
		},
		{
			Name:        "desktop_run_flow",
			Description: "Replay a parameterized multi-step desktop workflow locally on MacBook using Semantic AX Locators and Smart Cold-Start Readiness Gate. Pauses on risky steps for confirmation and returns needs_heal on locator divergence.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"flow_id": {"type": "string", "description": "Optional saved flow ID"},
					"app": {"type": "string", "description": "Default target app name or bundle ID"},
					"steps": {"type": "array", "items": {"type": "object"}, "description": "FlowStep list"},
					"params": {"type": "object", "description": "Key-value parameters for {{param}} substitution"},
					"approve_risky": {"type": "boolean", "description": "Set true only after user approved confirm_risky pause"},
					"start_index": {"type": "integer", "description": "Step index to start or resume from (default 0)"}
				},
				"required": ["steps"]
			}`),
		},
		{
			Name:        "desktop_abort",
			Description: "Immediately abort any active desktop automation/wait on MacBook and release all held modifier keys.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {}
			}`),
		},
	}
}

func (r *localToolRunner) Execute(ctx context.Context, toolName string, rawArgs json.RawMessage) (string, error) {
	return platformExecuteTool(ctx, r, toolName, rawArgs)
}

func (r *localToolRunner) executeMacTool(ctx context.Context, toolName string, rawArgs json.RawMessage) (string, error) {
	switch toolName {
	case "antigravity_list_conversations":
		return r.listConversations(ctx, rawArgs)
	case "antigravity_read_conversation":
		return r.readConversation(rawArgs)
	case "antigravity_send_prompt":
		return r.startAntigravityPrompt(rawArgs)
	case "antigravity_delete_conversation":
		return r.deleteConversations(ctx, rawArgs)
	case "antigravity_job_status":
		return r.getJobStatus(rawArgs)
	case "antigravity_auth_status":
		return r.getAgyAuthStatus(ctx)
	case "antigravity_login_start":
		return r.startAgyLogin(ctx, rawArgs)
	case "antigravity_login_submit_code":
		return r.submitAgyLoginCode(ctx, rawArgs)
	case "mac_run_shell":
		return r.runMacShell(ctx, rawArgs)
	case "mac_open_app_or_url":
		return r.openTarget(ctx, rawArgs)
	case "mac_take_screenshot":
		return r.takeScreenshot(ctx, rawArgs)
	case "desktop_list_windows":
		return r.desktopListWindows(ctx)
	case "desktop_observe_ui":
		return r.desktopObserveUI(ctx, rawArgs)
	case "desktop_act":
		return r.desktopAct(ctx, rawArgs)
	case "desktop_observe_screen":
		return r.desktopObserveScreen(ctx, rawArgs)
	case "desktop_run_flow":
		return r.desktopRunFlow(ctx, rawArgs)
	case "desktop_abort":
		return r.desktopAbort()
	case "__mac_save_file", "save_file":
		return r.saveUploadedFileToMac(rawArgs)
	default:
		return "", fmt.Errorf("unknown MacBook tool: %s", toolName)
	}
}

var validConvIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func geminiBaseDir() string {
	if custom := strings.TrimSpace(os.Getenv("OPSDECK_GEMINI_DIR")); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return filepath.Join(home, ".gemini")
	}
	return filepath.Join(os.Getenv("HOME"), ".gemini")
}

func agyCliDataDir() string {
	return filepath.Join(geminiBaseDir(), "antigravity-cli")
}

func agyAppDataDir() string {
	if custom := strings.TrimSpace(os.Getenv("OPSDECK_ANTIGRAVITY_DB")); custom != "" {
		return filepath.Dir(custom)
	}
	return filepath.Join(geminiBaseDir(), "antigravity")
}

func antigravityBinPath() string {
	if custom := strings.TrimSpace(os.Getenv("OPSDECK_AGY_BIN")); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		candidate := filepath.Join(home, ".local", "bin", "agy")
		if _, statErr := os.Stat(candidate); statErr == nil {
			return candidate
		}
	}
	if p, lookErr := exec.LookPath("agy"); lookErr == nil && p != "" {
		return p
	}
	if home != "" {
		return filepath.Join(home, ".local", "bin", "agy")
	}
	return "agy"
}

type convSummaryItem struct {
	ConversationID   string `json:"conversationId"`
	Title            string `json:"title"`
	Preview          string `json:"preview"`
	Status           string `json:"status"`
	Source           string `json:"source"`
	ResumableByCli   bool   `json:"resumableByCli"`
	WorkspacePath    string `json:"workspacePath,omitempty"`
	Workspaces       string `json:"workspaces"`
	LastModifiedTime string `json:"lastModifiedTime"`
}

func parseWorkspacePath(workspaceURIsJSON string) string {
	if strings.TrimSpace(workspaceURIsJSON) == "" {
		return ""
	}
	var uris []string
	if err := json.Unmarshal([]byte(workspaceURIsJSON), &uris); err != nil || len(uris) == 0 {
		return ""
	}
	for _, raw := range uris {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		if u.Scheme == "file" && u.Path != "" {
			decoded, err := url.PathUnescape(u.Path)
			if err == nil && decoded != "" {
				return decoded
			}
			return u.Path
		}
	}
	return ""
}

func querySummaryDB(ctx context.Context, rootDir, source string, resumable bool, query string, limit int) ([]convSummaryItem, error) {
	dbPath := filepath.Join(rootDir, "conversation_summaries.db")
	if _, err := os.Stat(dbPath); err != nil {
		return nil, nil
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(3000)", dbPath))
	if err != nil {
		return nil, err
	}
	defer db.Close()

	var rows *sql.Rows
	if query != "" {
		like := "%" + query + "%"
		rows, err = db.QueryContext(
			ctx,
			`SELECT conversation_id, title, preview, status, workspace_uris, last_modified_time
			 FROM conversation_summaries
			 WHERE title LIKE ? OR preview LIKE ? OR workspace_uris LIKE ?
			 ORDER BY last_modified_time DESC LIMIT ?`,
			like, like, like, limit,
		)
	} else {
		rows, err = db.QueryContext(
			ctx,
			`SELECT conversation_id, title, preview, status, workspace_uris, last_modified_time
			 FROM conversation_summaries
			 ORDER BY last_modified_time DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]convSummaryItem, 0)
	for rows.Next() {
		var it convSummaryItem
		if scanErr := rows.Scan(&it.ConversationID, &it.Title, &it.Preview, &it.Status, &it.Workspaces, &it.LastModifiedTime); scanErr != nil {
			return nil, scanErr
		}
		it.Source = source
		it.ResumableByCli = resumable
		it.WorkspacePath = parseWorkspacePath(it.Workspaces)
		if len(it.Preview) > 120 {
			it.Preview = it.Preview[:120] + "..."
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (r *localToolRunner) listConversations(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Query  string `json:"query"`
		Source string `json:"source"`
		Limit  int    `json:"limit"`
	}
	_ = json.Unmarshal(rawArgs, &p)
	if p.Limit <= 0 || p.Limit > 50 {
		p.Limit = 15
	}
	src := strings.ToLower(strings.TrimSpace(p.Source))
	if src == "" {
		src = "all"
	}
	q := strings.TrimSpace(p.Query)

	byID := make(map[string]convSummaryItem)
	if src == "all" || src == "app" {
		if appItems, err := querySummaryDB(ctx, agyAppDataDir(), "app", false, q, p.Limit); err == nil {
			for _, it := range appItems {
				byID[it.ConversationID] = it
			}
		}
	}
	if src == "all" || src == "cli" {
		cliLimit := p.Limit * 4
		if cliLimit < 50 {
			cliLimit = 50
		}
		if cliItems, err := querySummaryDB(ctx, agyCliDataDir(), "cli", true, q, cliLimit); err == nil {
			for _, it := range cliItems {
				// antigravity-cli/conversation_summaries.db mirrors Desktop App rows (app_data_dir='antigravity').
				// Only surface entries whose CLI `.db` actually exists on disk.
				if !isCliConversation(it.ConversationID) {
					continue
				}
				byID[it.ConversationID] = it
			}
		}
	}

	merged := make([]convSummaryItem, 0, len(byID))
	for _, it := range byID {
		merged = append(merged, it)
	}
	sort.Slice(merged, func(i, j int) bool {
		return merged[i].LastModifiedTime > merged[j].LastModifiedTime
	})
	if len(merged) > p.Limit {
		merged = merged[:p.Limit]
	}

	b, _ := json.MarshalIndent(merged, "", "  ")
	return string(b), nil
}

func isCliConversation(convID string) bool {
	if convID == "" || !validConvIDRe.MatchString(convID) {
		return false
	}
	dbFile := filepath.Join(agyCliDataDir(), "conversations", convID+".db")
	_, err := os.Stat(dbFile)
	return err == nil
}

func isAppConversation(convID string) bool {
	if convID == "" || !validConvIDRe.MatchString(convID) {
		return false
	}
	dbFile := filepath.Join(agyAppDataDir(), "conversations", convID+".db")
	_, err := os.Stat(dbFile)
	return err == nil
}

func lookupCliSummaryAppDataDir(convID string) string {
	dbPath := filepath.Join(agyCliDataDir(), "conversation_summaries.db")
	if _, err := os.Stat(dbPath); err != nil {
		return ""
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(2000)", dbPath))
	if err != nil {
		return ""
	}
	defer db.Close()
	var appDir string
	if err := db.QueryRow(`SELECT app_data_dir FROM conversation_summaries WHERE conversation_id = ?`, convID).Scan(&appDir); err != nil {
		return ""
	}
	return strings.TrimSpace(appDir)
}

func purgeCliSummaryRows(cliRoot, convID string) {
	dbPath := filepath.Join(cliRoot, "conversation_summaries.db")
	if _, err := os.Stat(dbPath); err != nil {
		return
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=busy_timeout(3000)", dbPath))
	if err != nil {
		return
	}
	defer db.Close()
	_, _ = db.Exec(`DELETE FROM conversation_summaries WHERE conversation_id = ?`, convID)
	_, _ = db.Exec(`DELETE FROM conversations_fts WHERE conversation_id = ?`, convID)
	_, _ = db.Exec(`DELETE FROM conversation_parents WHERE conversation_id = ?`, convID)
}

func (r *localToolRunner) deleteConversations(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		ConversationID  string   `json:"conversation_id"`
		ConversationIDs []string `json:"conversation_ids"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return "", err
		}
	}

	rawIDs := make([]string, 0, 1+len(p.ConversationIDs))
	if strings.TrimSpace(p.ConversationID) != "" {
		rawIDs = append(rawIDs, p.ConversationID)
	}
	rawIDs = append(rawIDs, p.ConversationIDs...)

	seen := make(map[string]bool, len(rawIDs))
	ids := make([]string, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		if !validConvIDRe.MatchString(id) {
			return "", fmt.Errorf("invalid conversation ID format: %q", id)
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return "", errors.New("provide conversation_id or conversation_ids")
	}

	type skippedEntry struct {
		ConversationID string `json:"conversationId"`
		Reason         string `json:"reason"`
	}

	cliIDs := make([]string, 0, len(ids))
	skipped := make([]skippedEntry, 0)
	for _, id := range ids {
		isCli := isCliConversation(id)
		isApp := isAppConversation(id)
		cliSummaryAppDir := lookupCliSummaryAppDataDir(id)
		if !isCli && (isApp || cliSummaryAppDir == "antigravity") {
			skipped = append(skipped, skippedEntry{
				ConversationID: id,
				Reason:         "Belongs to Antigravity Desktop App (not an agy CLI session); skipped for safety.",
			})
			continue
		}
		cliIDs = append(cliIDs, id)
	}

	cliOut := ""
	if len(cliIDs) > 0 {
		agyBin := antigravityBinPath()
		if _, err := os.Stat(agyBin); err == nil {
			cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			cmdArgs := append([]string{"conversations", "clean", "--yes"}, cliIDs...)
			cmd := exec.CommandContext(cctx, agyBin, cmdArgs...)
			cmd.Env = agyEnv()
			out, _ := cmd.CombinedOutput()
			cancel()
			cliOut = strings.TrimSpace(string(out))
		}
		cliRoot := agyCliDataDir()
		for _, id := range cliIDs {
			for _, suffix := range []string{".db", ".db-wal", ".db-shm"} {
				_ = os.Remove(filepath.Join(cliRoot, "conversations", id+suffix))
			}
			_ = os.RemoveAll(filepath.Join(cliRoot, "brain", id))
			purgeCliSummaryRows(cliRoot, id)
		}
	}

	b, _ := json.MarshalIndent(map[string]any{
		"deleted":           cliIDs,
		"skippedDesktopApp": skipped,
		"cliOutput":         cliOut,
	}, "", "  ")
	return string(b), nil
}

func lookupConversationMeta(convID string) (title, source, workspacePath string) {
	if convID == "" || !validConvIDRe.MatchString(convID) {
		return "", "", ""
	}
	for _, candidate := range []struct {
		dir string
		src string
	}{
		{agyCliDataDir(), "cli"},
		{agyAppDataDir(), "app"},
	} {
		dbPath := filepath.Join(candidate.dir, "conversation_summaries.db")
		if _, err := os.Stat(dbPath); err != nil {
			continue
		}
		db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(2000)", dbPath))
		if err != nil {
			continue
		}
		var t, ws string
		qErr := db.QueryRow(`SELECT title, workspace_uris FROM conversation_summaries WHERE conversation_id = ?`, convID).Scan(&t, &ws)
		_ = db.Close()
		if qErr == nil {
			return strings.TrimSpace(t), candidate.src, parseWorkspacePath(ws)
		}
	}
	return "", "", ""
}

type transcriptTurn struct {
	Role      string `json:"role"`
	CreatedAt string `json:"createdAt,omitempty"`
	Text      string `json:"text"`
}

type transcriptDetails struct {
	Turns             []transcriptTurn
	LatestCheckpoint  string
	Source            string
	DetectedModel     string
	ActiveSkills      []string
	DetectedWorkspace string
}

var (
	skillPathRe     = regexp.MustCompile(`(/[^\s"'\x60)]+/SKILL\.md)`)
	projectPathRe   = regexp.MustCompile(`(?:/Volumes/[^/\s]+/Projects/|/Users/[^/\s]+/Projects/|/home/[^/\s]+/Projects/)[A-Za-z0-9._-]+`)
	agyModelAliases = map[string]string{
		"orchestrator":        "gemini-pro-orchestrator-neon",
		"orchestrator neon":   "gemini-pro-orchestrator-neon",
		"orchestrator carbon": "gemini-pro-orchestrator",
		"orchestrator argon":  "gemini-pro-orchestrator-argon",
		"hydrogen":            "gemini-4-hydrogen-high",
		"hydrogen high":       "gemini-4-hydrogen-high",
		"hydrogen xhigh":      "gemini-4-hydrogen-xhigh",
		"hydrogen medium":     "gemini-4-hydrogen-medium",
		"hydrogen low":        "gemini-4-hydrogen-low",
		"neon":                "gemini-4-neon-high",
		"neon high":           "gemini-4-neon-high",
		"neon xhigh":          "gemini-4-neon-xhigh",
		"neon medium":         "gemini-4-neon-medium",
		"neon low":            "gemini-4-neon-low",
		"carbon":              "gemini-4-carbon-high",
		"carbon high":         "gemini-4-carbon-high",
		"carbon medium":       "gemini-4-carbon-medium",
		"carbon low":          "gemini-4-carbon-low",
	}
	validAgyEfforts = map[string]bool{
		"none": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true,
	}
)

func normalizeAgyModel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	low := strings.ToLower(strings.Join(strings.Fields(trimmed), " "))
	if mapped, ok := agyModelAliases[low]; ok {
		return mapped
	}
	return trimmed
}

func normalizeAgyEffort(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if validAgyEfforts[low] {
		return low
	}
	return ""
}

func readTranscriptDetails(convID string, maxTurns int) (transcriptDetails, error) {
	var res transcriptDetails
	if !validConvIDRe.MatchString(convID) {
		return res, errors.New("invalid conversation_id format")
	}
	if maxTurns <= 0 || maxTurns > 20 {
		maxTurns = 8
	}

	var logPath string
	for _, candidate := range []struct {
		dir string
		src string
	}{
		{agyCliDataDir(), "cli"},
		{agyAppDataDir(), "app"},
	} {
		p := filepath.Join(candidate.dir, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
		if _, stErr := os.Stat(p); stErr == nil {
			logPath = p
			res.Source = candidate.src
			break
		}
	}
	if logPath == "" {
		return res, fmt.Errorf("transcript log not found for conversation %s", convID)
	}

	f, err := os.Open(logPath)
	if err != nil {
		return res, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	collected := make([]transcriptTurn, 0, maxTurns)

	recentModels := make([]string, 0, 12)
	sawPlanMode := false
	seenSkills := make(map[string]bool)
	projCounts := make(map[string]int)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.Contains(line, `"exit_plan_mode"`) || strings.Contains(line, `"enter_plan_mode"`) ||
			strings.Contains(line, `"name":"exit_plan_mode"`) || strings.Contains(line, `"name":"enter_plan_mode"`) ||
			strings.Contains(line, `exit_plan_mode`) || strings.Contains(line, `enter_plan_mode`) {
			sawPlanMode = true
		}
		if len(res.ActiveSkills) < 8 {
			for _, sm := range skillPathRe.FindAllString(line, -1) {
				if !seenSkills[sm] {
					seenSkills[sm] = true
					res.ActiveSkills = append(res.ActiveSkills, sm)
					if len(res.ActiveSkills) >= 8 {
						break
					}
				}
			}
		}
		for _, pm := range projectPathRe.FindAllString(line, -1) {
			projCounts[pm]++
		}

		var row struct {
			Type      string `json:"type"`
			CreatedAt string `json:"created_at"`
			Content   string `json:"content"`
			Model     string `json:"model"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		if row.Type == "PLANNER_RESPONSE" && strings.TrimSpace(row.Model) != "" {
			m := strings.TrimSpace(row.Model)
			recentModels = append(recentModels, m)
			if len(recentModels) > 12 {
				recentModels = recentModels[len(recentModels)-12:]
			}
		}
		text := strings.TrimSpace(row.Content)
		if text == "" {
			continue
		}
		if len(text) > 500 {
			text = text[:500] + "..."
		}
		switch row.Type {
		case "USER_INPUT":
			collected = append(collected, transcriptTurn{Role: "user", CreatedAt: row.CreatedAt, Text: text})
		case "PLANNER_RESPONSE":
			collected = append(collected, transcriptTurn{Role: "assistant", CreatedAt: row.CreatedAt, Text: text})
		case "CHECKPOINT":
			res.LatestCheckpoint = text
		}
	}
	if err := scanner.Err(); err != nil {
		return res, err
	}
	if len(collected) > maxTurns {
		collected = collected[len(collected)-maxTurns:]
	}
	res.Turns = collected

	var hasNeon, hasArgon, hasExec bool
	var lastModel string
	for _, m := range recentModels {
		lastModel = m
		low := strings.ToLower(m)
		if strings.Contains(low, "neon") {
			hasNeon = true
		}
		if strings.Contains(low, "argon") {
			hasArgon = true
		}
		if strings.Contains(low, "hydrogen") || strings.Contains(low, "carbon") {
			hasExec = true
		}
	}
	switch {
	case sawPlanMode || (hasNeon && hasExec):
		switch {
		case hasNeon:
			res.DetectedModel = "gemini-pro-orchestrator-neon"
		case hasArgon:
			res.DetectedModel = "gemini-pro-orchestrator-argon"
		default:
			res.DetectedModel = "gemini-pro-orchestrator"
		}
	case lastModel != "":
		res.DetectedModel = lastModel
	}

	bestCount := 0
	for p, cnt := range projCounts {
		if cnt > bestCount {
			if info, stErr := os.Stat(p); stErr == nil && info.IsDir() {
				bestCount = cnt
				res.DetectedWorkspace = p
			}
		}
	}
	return res, nil
}

func readTranscriptTurns(convID string, maxTurns int) (turns []transcriptTurn, latestCheckpoint string, sourceFound string, err error) {
	d, err := readTranscriptDetails(convID, maxTurns)
	return d.Turns, d.LatestCheckpoint, d.Source, err
}

func (r *localToolRunner) readConversation(rawArgs json.RawMessage) (string, error) {
	var p struct {
		ConversationID string `json:"conversation_id"`
		Limit          int    `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return "", err
	}
	convID := strings.TrimSpace(p.ConversationID)
	if convID == "" {
		return "", errors.New("conversation_id is required")
	}
	details, err := readTranscriptDetails(convID, p.Limit)
	if err != nil {
		return "", err
	}
	title, metaSrc, wsPath := lookupConversationMeta(convID)
	srcFound := details.Source
	if srcFound == "" {
		srcFound = metaSrc
	}
	if wsPath == "" {
		wsPath = details.DetectedWorkspace
	}
	out, _ := json.MarshalIndent(map[string]any{
		"conversationId":   convID,
		"title":            title,
		"source":           srcFound,
		"resumableByCli":   isCliConversation(convID),
		"workspacePath":    wsPath,
		"detectedModel":    details.DetectedModel,
		"activeSkills":     details.ActiveSkills,
		"latestCheckpoint": details.LatestCheckpoint,
		"messages":         details.Turns,
	}, "", "  ")
	return string(out), nil
}

func newJobID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "job_" + hex.EncodeToString(b)
}

func (r *localToolRunner) startAntigravityPrompt(rawArgs json.RawMessage) (string, error) {
	var p struct {
		ConversationID             string `json:"conversation_id"`
		Project                    string `json:"project"`
		WorkspaceDir               string `json:"workspace_dir"`
		Model                      string `json:"model"`
		Effort                     string `json:"effort"`
		Prompt                     string `json:"prompt"`
		DangerouslySkipPermissions bool   `json:"dangerously_skip_permissions"`
		SessionID                  string `json:"session_id"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return "", err
	}
	prompt := strings.TrimSpace(p.Prompt)
	if prompt == "" {
		return "", errors.New("prompt is required")
	}
	convID := strings.TrimSpace(p.ConversationID)
	proj := strings.TrimSpace(p.Project)
	if convID == "" && proj == "" {
		return "", errors.New("provide conversation_id or project")
	}

	agyBin := antigravityBinPath()
	if _, err := os.Stat(agyBin); err != nil {
		return "", fmt.Errorf("agy binary not found at %s", agyBin)
	}
	if loggedIn, statusMsg := checkAgyLoginStatus(context.Background(), agyBin); !loggedIn {
		return "", fmt.Errorf("Antigravity CLI is not signed in (%s). Call antigravity_login_start first to generate a login link.", statusMsg)
	}

	jobID := newJobID()
	title, _, wsPath := lookupConversationMeta(convID)
	if title == "" && proj != "" {
		title = proj
	}
	if title == "" {
		title = convID
	}

	workDir := strings.TrimSpace(p.WorkspaceDir)
	if workDir == "" {
		workDir = wsPath
	}
	selectedModel := normalizeAgyModel(p.Model)
	selectedEffort := normalizeAgyEffort(p.Effort)

	cliResumable := isCliConversation(convID)
	runMode := "cli_resume"
	effectivePrompt := prompt
	targetConvID := convID
	var carriedSkills []string

	if convID != "" && !cliResumable {
		// Conversation exists in Antigravity Desktop App (`~/.gemini/antigravity`) rather than `agy` CLI (`~/.gemini/antigravity-cli`).
		// Start a new resumable CLI session preloaded with the Desktop App transcript context, detected model, workspace, and active skills.
		runMode = "new_cli_from_app_context"
		targetConvID = ""
		var ctxBuf strings.Builder
		ctxBuf.WriteString(fmt.Sprintf("[Context from Antigravity Desktop App conversation %q (%s)]\n", title, convID))
		if details, tErr := readTranscriptDetails(convID, 6); tErr == nil {
			if selectedModel == "" && details.DetectedModel != "" {
				selectedModel = details.DetectedModel
			}
			if workDir == "" && details.DetectedWorkspace != "" {
				workDir = details.DetectedWorkspace
			}
			carriedSkills = details.ActiveSkills
			if details.LatestCheckpoint != "" {
				ctxBuf.WriteString("Latest checkpoint summary: " + details.LatestCheckpoint + "\n")
			}
			if len(details.ActiveSkills) > 0 {
				ctxBuf.WriteString("Previously active skills (SKILL.md paths you already read in the source session — re-read with read_file if relevant):\n")
				for _, sk := range details.ActiveSkills {
					ctxBuf.WriteString("- " + sk + "\n")
				}
			}
			for _, t := range details.Turns {
				ctxBuf.WriteString(fmt.Sprintf("%s: %s\n", t.Role, t.Text))
			}
		}
		ctxBuf.WriteString("\nUser request:\n")
		ctxBuf.WriteString(prompt)
		effectivePrompt = ctxBuf.String()
	} else if convID == "" {
		runMode = "new_cli_project"
	}

	st := &localJobState{
		JobID:          jobID,
		SessionID:      p.SessionID,
		ConversationID: targetConvID,
		Title:          title,
		Status:         "running",
		StartedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	r.mu.Lock()
	r.jobs[jobID] = st
	r.mu.Unlock()

	if r.emitJobEvent != nil {
		r.emitJobEvent(agenthub.JobEvent{
			JobID:          jobID,
			SessionID:      p.SessionID,
			DeviceID:       r.effectiveDeviceID(),
			Status:         "running",
			Title:          title,
			ConversationID: targetConvID,
			Summary:        "Antigravity prompt running in background on MacBook.",
			Timestamp:      time.Now().UTC().Format(time.RFC3339),
		})
	}

	go r.runAntigravityJob(agyBin, st, effectivePrompt, proj, workDir, runMode, selectedModel, selectedEffort, p.DangerouslySkipPermissions)

	out, _ := json.MarshalIndent(map[string]any{
		"jobId":               jobID,
		"status":              "started",
		"mode":                runMode,
		"conversationId":      targetConvID,
		"title":               title,
		"workspaceDir":        workDir,
		"model":               selectedModel,
		"effort":              selectedEffort,
		"activeSkillsCarried": carriedSkills,
		"message":             "Prompt dispatched to Antigravity in the background (10m timeout). You will receive the result here and via push notification when complete.",
	}, "", "  ")
	return string(out), nil
}

func (r *localToolRunner) runAntigravityJob(agyBin string, st *localJobState, prompt, project, workDir, runMode, model, effort string, skipPerms bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	args := make([]string, 0, 14)
	if st.ConversationID != "" {
		args = append(args, "--resume", st.ConversationID)
	} else if project != "" {
		args = append(args, "--project", project)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	args = append(args, "--print", prompt, "--output-format", "json", "--print-timeout", "10m")
	if skipPerms {
		args = append(args, "--dangerously-skip-permissions")
	}

	cmd := exec.CommandContext(ctx, agyBin, args...)
	cmd.Env = agyEnv()
	if workDir != "" {
		if info, err := os.Stat(workDir); err == nil && info.IsDir() {
			cmd.Dir = workDir
		}
	}

	rawOut, runErr := cmd.CombinedOutput()
	finished := time.Now().UTC().Format(time.RFC3339)

	outputStr, parsedConvID, parsedSummary := parseAgyPrintOutput(string(rawOut))
	if parsedConvID == "" {
		parsedConvID = st.ConversationID
	} else if runMode == "new_cli_from_app_context" && parsedSummary != "" {
		parsedSummary += fmt.Sprintf("\n\n(Resumable agy CLI conversation ID: `%s`)", parsedConvID)
	}

	r.mu.Lock()
	st.FinishedAt = finished
	st.ConversationID = parsedConvID
	st.Output = outputStr
	st.Summary = parsedSummary
	if runErr != nil {
		st.Status = "failed"
		st.Error = runErr.Error()
		if outputStr != "" && len(st.Error) < 120 {
			st.Error = st.Error + "\n" + outputStr
		}
	} else {
		st.Status = "completed"
	}
	snapshot := *st
	r.mu.Unlock()

	if r.emitJobEvent != nil {
		r.emitJobEvent(agenthub.JobEvent{
			JobID:          snapshot.JobID,
			SessionID:      snapshot.SessionID,
			DeviceID:       r.effectiveDeviceID(),
			Status:         snapshot.Status,
			Title:          snapshot.Title,
			ConversationID: snapshot.ConversationID,
			Summary:        snapshot.Summary,
			Output:         snapshot.Output,
			Error:          snapshot.Error,
			Timestamp:      finished,
		})
	}
}

func parseAgyPrintOutput(raw string) (full string, convID string, summary string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", ""
	}
	jsonCandidate := trimmed
	if !strings.HasPrefix(jsonCandidate, "{") {
		if idx := strings.LastIndex(trimmed, "\n{"); idx != -1 {
			jsonCandidate = strings.TrimSpace(trimmed[idx+1:])
		}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(jsonCandidate), &obj); err == nil && obj != nil {
		if cid, _ := obj["conversationId"].(string); cid != "" {
			convID = cid
		} else if cid, _ := obj["conversation_id"].(string); cid != "" {
			convID = cid
		}
		for _, k := range []string{"response", "result", "text", "output", "message"} {
			if val, ok := obj[k].(string); ok && strings.TrimSpace(val) != "" {
				full = strings.TrimSpace(val)
				break
			}
		}
		if full == "" {
			full = trimmed
		}
	} else {
		full = trimmed
	}
	summary = full
	if len(summary) > 900 {
		summary = summary[:900] + "..."
	}
	return full, convID, summary
}

func (r *localToolRunner) getJobStatus(rawArgs json.RawMessage) (string, error) {
	var p struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal(rawArgs, &p)

	r.mu.Lock()
	defer r.mu.Unlock()
	if p.JobID != "" {
		st, ok := r.jobs[p.JobID]
		if !ok {
			return "", errors.New("job not found on current MacBook agent session")
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		return string(b), nil
	}
	list := make([]*localJobState, 0, len(r.jobs))
	for _, st := range r.jobs {
		list = append(list, st)
	}
	b, _ := json.MarshalIndent(list, "", "  ")
	return string(b), nil
}

func (r *localToolRunner) runMacShell(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil || strings.TrimSpace(p.Command) == "" {
		return "", errors.New("command is required")
	}
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "/bin/zsh", "-c", p.Command)
	if strings.TrimSpace(p.Cwd) != "" {
		cmd.Dir = strings.TrimSpace(p.Cwd)
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		cmd.Env = append(os.Environ(),
			"HOME="+home,
			"PATH="+filepath.Join(home, ".local", "bin")+":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		)
	}
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text != "" {
			return "", fmt.Errorf("%v: %s", err, text)
		}
		return "", err
	}
	if text == "" {
		return "(exit 0, no output)", nil
	}
	return text, nil
}

var (
	urlSchemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://`)
	appAliases  = map[string]string{
		"wa":     "whatsapp",
		"vscode": "visual studio code",
		"vs code": "visual studio code",
		"chrome": "google chrome",
		"brave":  "brave browser",
		"excel":  "microsoft excel",
		"word":   "microsoft word",
		"ppt":    "microsoft powerpoint",
		"powerpoint": "microsoft powerpoint",
		"teams":  "microsoft teams",
	}
)

func looksLikeURL(target string) bool {
	return urlSchemeRe.MatchString(target)
}

func resolvePathTarget(target string) (string, bool) {
	if strings.HasPrefix(target, "~/") || target == "~" {
		home, _ := os.UserHomeDir()
		if home != "" {
			if target == "~" {
				return home, true
			}
			return filepath.Join(home, target[2:]), true
		}
	}
	if strings.HasPrefix(target, "/") || strings.HasPrefix(target, "./") || strings.HasPrefix(target, "../") {
		return target, true
	}
	if _, err := os.Stat(target); err == nil {
		return target, true
	}
	return "", false
}

func defaultAppSearchDirs() []string {
	dirs := []string{
		"/Applications",
		"/System/Applications",
		"/System/Applications/Utilities",
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, "Applications"))
	}
	return dirs
}

type discoveredApp struct {
	Name string
	Path string
}

func scanInstalledApps(dirs []string) []discoveredApp {
	apps := make([]discoveredApp, 0, 32)
	seen := make(map[string]struct{})
	scanDir := func(dir string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			full := filepath.Join(dir, name)
			if strings.HasSuffix(strings.ToLower(name), ".app") {
				display := strings.TrimSuffix(name, filepath.Ext(name))
				if _, ok := seen[full]; !ok {
					seen[full] = struct{}{}
					apps = append(apps, discoveredApp{Name: display, Path: full})
				}
				continue
			}
			if depth == 0 && e.IsDir() {
				entries2, err2 := os.ReadDir(full)
				if err2 != nil {
					continue
				}
				for _, e2 := range entries2 {
					if strings.HasSuffix(strings.ToLower(e2.Name()), ".app") {
						full2 := filepath.Join(full, e2.Name())
						display2 := strings.TrimSuffix(e2.Name(), filepath.Ext(e2.Name()))
						if _, ok := seen[full2]; !ok {
							seen[full2] = struct{}{}
							apps = append(apps, discoveredApp{Name: display2, Path: full2})
						}
					}
				}
			}
		}
	}
	for _, d := range dirs {
		scanDir(d, 0)
	}
	return apps
}

func normalizeAppToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".app")
	return s
}

func findMatchingApp(target string, dirs []string) (discoveredApp, []string) {
	apps := scanInstalledApps(dirs)
	query := normalizeAppToken(target)
	if alias, ok := appAliases[query]; ok {
		query = alias
	}
	queryCompact := strings.ReplaceAll(query, " ", "")

	sample := make([]string, 0, 15)
	for _, a := range apps {
		if len(sample) < 15 {
			sample = append(sample, a.Name)
		}
		if normalizeAppToken(a.Name) == query || strings.ReplaceAll(normalizeAppToken(a.Name), " ", "") == queryCompact {
			return a, sample
		}
	}
	for _, a := range apps {
		low := normalizeAppToken(a.Name)
		if strings.HasPrefix(low, query) || strings.HasPrefix(strings.ReplaceAll(low, " ", ""), queryCompact) {
			return a, sample
		}
	}
	for _, a := range apps {
		low := normalizeAppToken(a.Name)
		if strings.Contains(low, query) || (queryCompact != "" && strings.Contains(strings.ReplaceAll(low, " ", ""), queryCompact)) {
			return a, sample
		}
	}
	return discoveredApp{}, sample
}

func clampInt(v, minVal, maxVal, defVal int) int {
	if v == 0 {
		return defVal
	}
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func readBundleIDFromAppPath(ctx context.Context, appPath string) string {
	appPath = strings.TrimSpace(appPath)
	if appPath == "" {
		return ""
	}
	plistPath := filepath.Join(appPath, "Contents", "Info.plist")
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(pctx, "/usr/bin/plutil", "-extract", "CFBundleIdentifier", "raw", plistPath).CombinedOutput()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

const jxaResolveAppScript = `ObjC.import("AppKit");
function run(argv) {
  var mode = argv[0] || "file";
  var target = argv[1] || "";
  if (!target) return JSON.stringify({});
  var ws = $.NSWorkspace.sharedWorkspace;
  var u = mode === "url" ? $.NSURL.URLWithString(target) : $.NSURL.fileURLWithPath(target);
  if (!u || u.isNil()) return JSON.stringify({});
  var appURL = ws.URLForApplicationToOpenURL(u);
  if (!appURL || appURL.isNil()) return JSON.stringify({});
  var appPath = ObjC.unwrap(appURL.path) || "";
  var bid = "";
  var name = "";
  if (appPath) {
    var bundle = $.NSBundle.bundleWithPath(appPath);
    if (bundle && !bundle.isNil()) {
      bid = ObjC.unwrap(bundle.bundleIdentifier) || "";
      var info = bundle.infoDictionary;
      if (info && !info.isNil()) {
        var dn = info.objectForKey("CFBundleDisplayName");
        var bn = info.objectForKey("CFBundleName");
        if (dn && !dn.isNil()) name = ObjC.unwrap(dn) || "";
        if (!name && bn && !bn.isNil()) name = ObjC.unwrap(bn) || "";
      }
    }
  }
  return JSON.stringify({appPath: appPath, bundleId: bid, appName: name});
}`

func resolveDefaultAppForTarget(ctx context.Context, target string, isURL bool) macAppTarget {
	mode := "file"
	if isURL {
		mode = "url"
	}
	rctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(rctx, "/usr/bin/osascript", "-l", "JavaScript", "-", mode, target)
	cmd.Stdin = strings.NewReader(jxaResolveAppScript)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return macAppTarget{}
	}
	var parsed macAppTarget
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &parsed); err != nil {
		return macAppTarget{}
	}
	if parsed.AppName == "" && parsed.AppPath != "" {
		parsed.AppName = strings.TrimSuffix(filepath.Base(parsed.AppPath), filepath.Ext(parsed.AppPath))
	}
	return parsed
}

const jxaProbeWindowScript = `ObjC.import("AppKit");
ObjC.import("CoreGraphics");
function run(argv) {
  var targetBid = (argv[0] || "").toLowerCase().trim();
  var targetName = (argv[1] || "").toLowerCase().trim();
  var targetCompact = targetName.replace(/\s+/g, "");

  var ws = $.NSWorkspace.sharedWorkspace;
  var front = ws.frontmostApplication;
  var frontName = front && !front.isNil() ? (ObjC.unwrap(front.localizedName) || "") : "";
  var frontBid = front && !front.isNil() ? (ObjC.unwrap(front.bundleIdentifier) || "") : "";
  var frontPid = front && !front.isNil() ? front.processIdentifier : 0;

  var bestScore = -1;
  var matchedPid = 0;
  var matchedName = "";
  var matchedBid = "";
  var finishedLaunching = false;
  var isFrontmost = false;

  if (targetBid || targetName) {
    var apps = ws.runningApplications;
    var count = apps.count;
    for (var i = 0; i < count; i++) {
      var a = apps.objectAtIndex(i);
      var bid = ObjC.unwrap(a.bundleIdentifier) || "";
      var name = ObjC.unwrap(a.localizedName) || "";
      var bidLow = bid.toLowerCase();
      var nameLow = name.toLowerCase();
      var nameCompact = nameLow.replace(/\s+/g, "");

      var score = 0;
      if (targetBid && bidLow === targetBid) {
        score = 100;
      } else if (targetName) {
        if (nameLow === targetName || (targetCompact && nameCompact === targetCompact)) {
          score = 80;
        } else if (nameLow.length >= 3 && (nameLow.indexOf(targetName) !== -1 || targetName.indexOf(nameLow) !== -1)) {
          score = 50;
        } else if (nameCompact.length >= 3 && targetCompact && (nameCompact.indexOf(targetCompact) !== -1 || targetCompact.indexOf(nameCompact) !== -1)) {
          score = 40;
        }
      }
      if (score === 0) continue;
      var pid = a.processIdentifier;
      if (pid === frontPid) score += 10;
      if (score > bestScore) {
        bestScore = score;
        matchedPid = pid;
        matchedName = name;
        matchedBid = bid;
        finishedLaunching = !!a.isFinishedLaunching;
        isFrontmost = (pid === frontPid);
      }
    }
  }

  var winCount = 0;
  var maxW = 0;
  var maxH = 0;
  if (matchedPid > 0) {
    var raw = $.CGWindowListCopyWindowInfo($.kCGWindowListOptionOnScreenOnly | $.kCGWindowListExcludeDesktopElements, $.kCGNullWindowID);
    var arr = ObjC.deepUnwrap(ObjC.castRefToObject(raw)) || [];
    for (var j = 0; j < arr.length; j++) {
      var w = arr[j];
      if (w.kCGWindowOwnerPID !== matchedPid || w.kCGWindowLayer !== 0) continue;
      if (typeof w.kCGWindowAlpha === "number" && w.kCGWindowAlpha <= 0.01) continue;
      var b = w.kCGWindowBounds;
      if (!b || b.Width < 200 || b.Height < 150) continue;
      winCount++;
      if (b.Width * b.Height > maxW * maxH) {
        maxW = Math.round(b.Width);
        maxH = Math.round(b.Height);
      }
    }
  }

  return JSON.stringify({
    frontmostName: frontName,
    frontmostBundleId: frontBid,
    running: matchedPid > 0,
    pid: matchedPid,
    matchedName: matchedName,
    matchedBundleId: matchedBid,
    finishedLaunching: finishedLaunching,
    frontmost: isFrontmost,
    windowCount: winCount,
    largestWidth: maxW,
    largestHeight: maxH
  });
}`

func defaultProbeMacAppWindowState(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, "/usr/bin/osascript", "-l", "JavaScript", "-", bundleID, appName)
	cmd.Stdin = strings.NewReader(jxaProbeWindowScript)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return macAppWindowState{}, fmt.Errorf("app probe failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	var st macAppWindowState
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &st); err != nil {
		return macAppWindowState{}, err
	}
	return st, nil
}

func defaultActivateMacApp(ctx context.Context, bundleID, appName string) error {
	actx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if strings.TrimSpace(bundleID) != "" {
		return exec.CommandContext(actx, "/usr/bin/open", "-b", bundleID).Run()
	}
	if strings.TrimSpace(appName) != "" {
		return exec.CommandContext(actx, "/usr/bin/open", "-a", appName).Run()
	}
	return nil
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *localToolRunner) resolveNamedAppTarget(ctx context.Context, query string) (macAppTarget, discoveredApp, []string) {
	query = strings.TrimSpace(query)
	if query == "" {
		return macAppTarget{}, discoveredApp{}, nil
	}
	// Accept reverse-DNS bundle identifiers directly (e.g. "com.netacad.PacketTracer8.2.2").
	if !strings.Contains(query, " ") && strings.Count(query, ".") >= 2 && !strings.HasSuffix(strings.ToLower(query), ".app") {
		return macAppTarget{BundleID: query}, discoveredApp{}, nil
	}
	matched, sample := findMatchingApp(query, defaultAppSearchDirs())
	if matched.Path != "" {
		return macAppTarget{
			AppName:  matched.Name,
			AppPath:  matched.Path,
			BundleID: readBundleIDFromAppPath(ctx, matched.Path),
		}, matched, sample
	}
	appCandidate := strings.TrimSuffix(query, ".app")
	if alias, ok := appAliases[strings.ToLower(appCandidate)]; ok {
		appCandidate = alias
	}
	return macAppTarget{AppName: appCandidate}, discoveredApp{}, sample
}

func (r *localToolRunner) waitForMacAppReady(ctx context.Context, target macAppTarget, before macAppWindowState, opts appWaitOptions) appWaitResult {
	probeFn := r.probeAppState
	if probeFn == nil {
		if r.desktop != nil {
			probeFn = r.desktop.ProbeApp
		} else {
			probeFn = defaultProbeMacAppWindowState
		}
	}
	activateFn := r.activateApp
	if activateFn == nil {
		if r.desktop != nil {
			activateFn = r.desktop.ActivateApp
		} else {
			activateFn = defaultActivateMacApp
		}
	}
	pollEvery := r.pollInterval
	if pollEvery <= 0 {
		pollEvery = 250 * time.Millisecond
	}
	splashMax := r.splashWaitMax
	if splashMax <= 0 {
		splashMax = 8 * time.Second
	}
	canvasSettle := r.canvasSettle
	if canvasSettle <= 0 {
		if pollEvery >= 100*time.Millisecond {
			canvasSettle = 600 * time.Millisecond
		} else {
			canvasSettle = 2 * pollEvery
		}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		if !before.Running {
			timeout = defaultColdStartTimeout
		} else {
			timeout = defaultWarmSwitchTimeout
		}
	}

	hasTarget := strings.TrimSpace(target.BundleID) != "" || strings.TrimSpace(target.AppName) != ""
	start := time.Now()
	deadline := start.Add(timeout)
	if !hasTarget && opts.Kind != "screenshot" && timeout > 4*time.Second {
		deadline = start.Add(4 * time.Second)
	}

	var (
		lastState        macAppWindowState
		smallWindowSince time.Time
		largeWindowSince time.Time
		prevInteractive  int
		axStablePolls    int
		nudged           bool
		ready            bool
		polls            int
		note             string
	)

	for {
		if ctx.Err() != nil {
			break
		}
		polls++
		if st, err := probeFn(ctx, target.BundleID, target.AppName); err == nil {
			lastState = st
		}

		elapsed := time.Since(start)
		if !hasTarget {
			if opts.Kind == "screenshot" {
				ready = true
				break
			}
			if lastState.FrontmostBundleID != "" && lastState.FrontmostBundleID != before.FrontmostBundleID && elapsed >= 1500*time.Millisecond {
				ready = true
				break
			}
			if !time.Now().Before(deadline) {
				ready = true
				note = "Default handler app could not be identified explicitly; waited briefly for window change."
				break
			}
		} else {
			titleLow := strings.ToLower(strings.TrimSpace(lastState.WindowTitle))
			isLoading := lastState.HasProgressOnly || strings.Contains(titleLow, "starting") || strings.Contains(titleLow, "loading")
			nonSplashSize := lastState.LargestWidth >= 300 && lastState.LargestHeight >= 200

			if lastState.Running && lastState.FinishedLaunching && lastState.Frontmost && lastState.WindowCount > 0 && nonSplashSize && !isLoading {
				isSplashSized := !before.Running && (lastState.LargestWidth < 600 || lastState.LargestHeight < 420)
				if isSplashSized {
					largeWindowSince = time.Time{}
					axStablePolls = 0
					prevInteractive = 0
					if smallWindowSince.IsZero() {
						smallWindowSince = time.Now()
					}
					if time.Since(smallWindowSince) >= splashMax {
						ready = true
						break
					}
				} else if lastState.InteractiveCount >= 5 {
					if prevInteractive == lastState.InteractiveCount {
						axStablePolls++
					} else {
						prevInteractive = lastState.InteractiveCount
						axStablePolls = 0
					}
					if axStablePolls >= 1 {
						ready = true
						break
					}
				} else if lastState.LargestWidth >= 600 && lastState.LargestHeight >= 400 {
					// On cold start with Accessibility enabled, Electron/WebView apps (Teams, Slack, VS Code, WhatsApp)
					// often create a full-size splash window containing only the 3 macOS titlebar buttons (<=4 elements)
					// for several seconds before DOM/UI hydration completes. Wait up to splashMax before treating it as canvas.
					if largeWindowSince.IsZero() {
						largeWindowSince = time.Now()
					}
					needWait := canvasSettle
					if lastState.AccessibilityTrusted && !before.Running && lastState.InteractiveCount <= 4 {
						if splashMax > needWait {
							needWait = splashMax
						}
					}
					if lastState.InteractiveCount > 0 && prevInteractive == lastState.InteractiveCount {
						axStablePolls++
					} else {
						prevInteractive = lastState.InteractiveCount
						axStablePolls = 0
					}
					if time.Since(largeWindowSince) >= needWait {
						ready = true
						break
					}
				} else {
					if prevInteractive > 0 && prevInteractive == lastState.InteractiveCount {
						axStablePolls++
						if axStablePolls >= 1 {
							ready = true
							break
						}
					} else {
						prevInteractive = lastState.InteractiveCount
					}
				}
			} else {
				largeWindowSince = time.Time{}
				axStablePolls = 0
				prevInteractive = 0
				if lastState.Running && lastState.FinishedLaunching && !lastState.Frontmost && !nudged && activateFn != nil {
					nudgeAfter := r.activateDelay
					if nudgeAfter <= 0 {
						nudgeAfter = 2 * time.Second
					}
					if elapsed >= nudgeAfter {
						_ = activateFn(ctx, firstNonEmpty(lastState.MatchedBundleID, target.BundleID), firstNonEmpty(lastState.MatchedName, target.AppName))
						nudged = true
					}
				}
			}
		}

		now := time.Now()
		if !now.Before(deadline) || ctx.Err() != nil {
			break
		}
		waitStep := pollEvery
		if rem := deadline.Sub(now); rem < waitStep {
			waitStep = rem
		}
		if err := sleepWithContext(ctx, waitStep); err != nil {
			break
		}
	}

	if ready && !r.skipSettle && !opts.SkipSettle {
		var settle time.Duration
		switch {
		case opts.Kind == "screenshot":
			if polls > 1 {
				settle = 800 * time.Millisecond
			}
		case opts.Kind == "url":
			settle = 2000 * time.Millisecond
		case !before.Running || opts.Kind == "file":
			settle = 1500 * time.Millisecond
		default:
			settle = 600 * time.Millisecond
		}
		_ = sleepWithContext(ctx, settle)
	}

	appDisplay := firstNonEmpty(lastState.MatchedName, target.AppName, lastState.FrontmostName)
	bundleDisplay := firstNonEmpty(lastState.MatchedBundleID, target.BundleID)
	frontDisplay := firstNonEmpty(lastState.FrontmostName, lastState.FrontmostBundleID)

	if !ready {
		switch {
		case lastState.ScreenLocked:
			note = "Workstation screen is locked; unlock the screen to interact with apps."
		case !lastState.Running:
			note = fmt.Sprintf("Target app (%s) is not running yet after waiting %s; currently frontmost: %s. Pass wait_for_app=%q to mac_take_screenshot to wait longer.", appDisplay, time.Since(start).Round(100*time.Millisecond), frontDisplay, firstNonEmpty(bundleDisplay, appDisplay))
		case !lastState.Frontmost:
			note = fmt.Sprintf("App (%s) is running (windows=%d) but not frontmost; currently frontmost: %s. Pass wait_for_app=%q to mac_take_screenshot.", appDisplay, lastState.WindowCount, frontDisplay, firstNonEmpty(bundleDisplay, appDisplay))
		case lastState.WindowCount == 0:
			note = fmt.Sprintf("App (%s) is still initializing without a main window on screen yet (frontmost=%s). Pass wait_for_app=%q to mac_take_screenshot.", appDisplay, frontDisplay, firstNonEmpty(bundleDisplay, appDisplay))
		default:
			note = fmt.Sprintf("App (%s) window (%dx%d) may still be finishing a splash screen; pass wait_for_app=%q to mac_take_screenshot if needed.", appDisplay, lastState.LargestWidth, lastState.LargestHeight, firstNonEmpty(bundleDisplay, appDisplay))
		}
	}

	return appWaitResult{
		Ready:         ready,
		Frontmost:     lastState.Frontmost,
		Running:       lastState.Running,
		AppName:       appDisplay,
		BundleID:      bundleDisplay,
		WindowCount:   lastState.WindowCount,
		LargestWidth:  lastState.LargestWidth,
		LargestHeight: lastState.LargestHeight,
		FrontmostApp:  frontDisplay,
		ScreenLocked:  lastState.ScreenLocked,
		WaitedSeconds: fmt.Sprintf("%.1fs", time.Since(start).Seconds()),
		Note:          note,
	}
}

func (r *localToolRunner) openTarget(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Target             string `json:"target"`
		WaitUntilReady     *bool  `json:"wait_until_ready"`
		WaitTimeoutSeconds int    `json:"wait_timeout_seconds"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil || strings.TrimSpace(p.Target) == "" {
		return "", errors.New("target is required")
	}
	target := strings.TrimSpace(p.Target)
	waitUntilReady := true
	if p.WaitUntilReady != nil {
		waitUntilReady = *p.WaitUntilReady
	}

	var (
		kind        string
		openArgs    []string
		displayPath = target
		appTarget   macAppTarget
	)

	if looksLikeURL(target) {
		kind = "url"
		openArgs = []string{target}
		appTarget = resolveDefaultAppForTarget(ctx, target, true)
	} else if resolvedPath, isPath := resolvePathTarget(target); isPath {
		if _, err := os.Stat(resolvedPath); err != nil {
			return "", fmt.Errorf("path not found: %s (%v)", resolvedPath, err)
		}
		displayPath = resolvedPath
		openArgs = []string{resolvedPath}
		if strings.HasSuffix(strings.ToLower(resolvedPath), ".app") {
			kind = "app"
			appTarget = macAppTarget{
				AppName:  strings.TrimSuffix(filepath.Base(resolvedPath), filepath.Ext(resolvedPath)),
				AppPath:  resolvedPath,
				BundleID: readBundleIDFromAppPath(ctx, resolvedPath),
			}
		} else {
			kind = "file"
			appTarget = resolveDefaultAppForTarget(ctx, resolvedPath, false)
		}
	} else {
		kind = "app"
		resolvedTarget, matched, sample := r.resolveNamedAppTarget(ctx, target)
		appTarget = resolvedTarget
		if matched.Path != "" {
			openArgs = []string{matched.Path}
			displayPath = matched.Path
		} else if appTarget.BundleID != "" {
			openArgs = []string{"-b", appTarget.BundleID}
		} else {
			appCandidate := strings.TrimSuffix(target, ".app")
			if alias, ok := appAliases[strings.ToLower(appCandidate)]; ok {
				appCandidate = alias
			}
			appTarget.AppName = appCandidate
			// Probe `open -a` fallback only when /Applications scan found nothing; if missing, surface available apps.
			openCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := exec.CommandContext(openCtx, "/usr/bin/open", "-a", appCandidate).Run()
			cancel()
			if err != nil {
				return "", fmt.Errorf("application %q not found in /Applications. Available examples: %s", target, strings.Join(sample, ", "))
			}
			openArgs = nil
		}
	}

	probeFn := r.probeAppState
	if probeFn == nil {
		probeFn = defaultProbeMacAppWindowState
	}
	var before macAppWindowState
	if waitUntilReady {
		before, _ = probeFn(ctx, appTarget.BundleID, appTarget.AppName)
	}

	if len(openArgs) > 0 {
		openCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := exec.CommandContext(openCtx, "/usr/bin/open", openArgs...).CombinedOutput()
		cancel()
		if err != nil {
			return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
	}

	if !waitUntilReady {
		payload, _ := json.MarshalIndent(map[string]any{
			"opened":        true,
			"target":        displayPath,
			"kind":          kind,
			"appName":       appTarget.AppName,
			"bundleId":      appTarget.BundleID,
			"ready":         true,
			"waitedSeconds": "0.0s",
			"note":          "wait_until_ready=false; returned immediately after open.",
		}, "", "  ")
		return string(payload), nil
	}

	waitTimeout := defaultColdStartTimeout
	if p.WaitTimeoutSeconds > 0 {
		waitTimeout = time.Duration(clampInt(p.WaitTimeoutSeconds, 1, 45, 20)) * time.Second
	} else if before.Running {
		waitTimeout = defaultWarmSwitchTimeout
	}

	opCtx, cleanup, _, _ := r.beginDesktopOp(ctx)
	defer cleanup()

	res := r.waitForMacAppReady(opCtx, appTarget, before, appWaitOptions{
		Timeout: waitTimeout,
		Kind:    kind,
	})

	resp := map[string]any{
		"opened":        true,
		"target":        displayPath,
		"kind":          kind,
		"appName":       firstNonEmpty(res.AppName, appTarget.AppName),
		"bundleId":      firstNonEmpty(res.BundleID, appTarget.BundleID),
		"ready":         res.Ready,
		"frontmost":     res.Frontmost,
		"running":       res.Running,
		"windowCount":   res.WindowCount,
		"frontmostApp":  res.FrontmostApp,
		"screenLocked":  res.ScreenLocked,
		"waitedSeconds": res.WaitedSeconds,
	}
	if res.LargestWidth > 0 && res.LargestHeight > 0 {
		resp["largestWindow"] = fmt.Sprintf("%dx%d", res.LargestWidth, res.LargestHeight)
	}
	if res.Note != "" {
		resp["note"] = res.Note
	}
	outBytes, _ := json.MarshalIndent(resp, "", "  ")
	return string(outBytes), nil
}

var (
	sipsWidthRe  = regexp.MustCompile(`pixelWidth:\s*(\d+)`)
	sipsHeightRe = regexp.MustCompile(`pixelHeight:\s*(\d+)`)
)

func (r *localToolRunner) takeScreenshot(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		WaitForApp         string `json:"wait_for_app"`
		WaitTimeoutSeconds int    `json:"wait_timeout_seconds"`
		DelaySeconds       int    `json:"delay_seconds"`
		Display            int    `json:"display"`
		Caption            string `json:"caption"`
	}
	_ = json.Unmarshal(rawArgs, &p)

	var waitedRes *appWaitResult
	if waitApp := strings.TrimSpace(p.WaitForApp); waitApp != "" {
		waitTimeoutSec := clampInt(p.WaitTimeoutSeconds, 3, 45, 25)
		appTarget, _, _ := r.resolveNamedAppTarget(ctx, waitApp)
		res := r.waitForMacAppReady(ctx, appTarget, macAppWindowState{Running: false}, appWaitOptions{
			Timeout: time.Duration(waitTimeoutSec) * time.Second,
			Kind:    "screenshot",
		})
		waitedRes = &res
	}

	delaySec := p.DelaySeconds
	if delaySec < 0 {
		delaySec = 0
	}
	if delaySec > 30 {
		delaySec = 30
	}
	if delaySec > 0 {
		if err := sleepWithContext(ctx, time.Duration(delaySec)*time.Second); err != nil {
			return "", err
		}
	}

	probeFn := r.probeAppState
	if probeFn == nil {
		probeFn = defaultProbeMacAppWindowState
	}
	frontState, _ := probeFn(ctx, "", "")
	frontApp := firstNonEmpty(frontState.FrontmostName, frontState.FrontmostBundleID)

	tmpDir := os.TempDir()
	token := newJobID()
	pngPath := filepath.Join(tmpDir, "opsdeck_ss_"+token+".png")
	jpgPath := filepath.Join(tmpDir, "opsdeck_ss_"+token+".jpg")
	defer func() {
		_ = os.Remove(pngPath)
		_ = os.Remove(jpgPath)
	}()

	capCtx, cancelCap := context.WithTimeout(ctx, 15*time.Second)
	defer cancelCap()

	capArgs := []string{"-x", "-t", "png"}
	if p.Display >= 1 && p.Display <= 4 {
		capArgs = append(capArgs, "-D", strconv.Itoa(p.Display))
	}
	capArgs = append(capArgs, pngPath)

	capCmd := exec.CommandContext(capCtx, "/usr/sbin/screencapture", capArgs...)
	if out, err := capCmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("screencapture failed (%s). Ensure Screen Recording permission is granted for opsdeck-agent in System Settings -> Privacy & Security -> Screen Recording", msg)
	}

	sipsCtx, cancelSips := context.WithTimeout(ctx, 15*time.Second)
	defer cancelSips()

	sipsCmd := exec.CommandContext(sipsCtx, "/usr/bin/sips", "-Z", "1600", "-s", "format", "jpeg", "-s", "formatOptions", "78", pngPath, "--out", jpgPath)
	if out, err := sipsCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("sips resize/compress failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	jpgBytes, err := os.ReadFile(jpgPath)
	if err != nil {
		return "", err
	}
	if len(jpgBytes) == 0 || len(jpgBytes) > 3<<20 {
		return "", fmt.Errorf("screenshot JPEG invalid or exceeds 3 MiB (%d bytes)", len(jpgBytes))
	}

	var width, height int
	infoCmd := exec.CommandContext(sipsCtx, "/usr/bin/sips", "-g", "pixelWidth", "-g", "pixelHeight", jpgPath)
	if infoOut, infoErr := infoCmd.CombinedOutput(); infoErr == nil {
		infoStr := string(infoOut)
		if m := sipsWidthRe.FindStringSubmatch(infoStr); len(m) == 2 {
			width, _ = strconv.Atoi(m[1])
		}
		if m := sipsHeightRe.FindStringSubmatch(infoStr); len(m) == 2 {
			height, _ = strconv.Atoi(m[1])
		}
	}

	caption := strings.TrimSpace(p.Caption)
	if caption == "" {
		caption = "MacBook screen capture"
	}
	filename := fmt.Sprintf("macbook-%s.jpg", time.Now().Format("20060102-150405"))
	summary := fmt.Sprintf("Captured MacBook screenshot (%dx%d).", width, height)
	if frontApp != "" {
		summary = fmt.Sprintf("Captured MacBook screenshot (%dx%d). Frontmost app: %s.", width, height, frontApp)
	}
	if waitedRes != nil && !waitedRes.Ready && waitedRes.Note != "" {
		summary += " Note: " + waitedRes.Note
	}

	respMap := map[string]any{
		"summary":      summary,
		"frontmostApp": frontApp,
		"__opsdeck_media__": map[string]any{
			"mimeType":   "image/jpeg",
			"filename":   filename,
			"width":      width,
			"height":     height,
			"caption":    caption,
			"dataBase64": base64.StdEncoding.EncodeToString(jpgBytes),
		},
	}
	if waitedRes != nil {
		respMap["waitedForApp"] = waitedRes
	}
	payload, err := json.Marshal(respMap)
	if err != nil {
		return "", err
	}
	return string(payload), nil
}

var oauthURLRe = regexp.MustCompile(`https://accounts\.google\.com/o/oauth2/auth\S+`)

func agyEnv() []string {
	home, _ := os.UserHomeDir()
	if home == "" {
		home = os.Getenv("HOME")
	}
	return append(os.Environ(),
		"HOME="+home,
		"PATH="+filepath.Join(home, ".local", "bin")+":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin",
	)
}

func checkAgyLoginStatus(ctx context.Context, agyBin string) (bool, string) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, agyBin, "login", "--status")
	cmd.Env = agyEnv()
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if text == "" && err != nil {
		text = err.Error()
	}
	return err == nil, text
}

func (r *localToolRunner) getAgyAuthStatus(ctx context.Context) (string, error) {
	agyBin := antigravityBinPath()
	if _, err := os.Stat(agyBin); err != nil {
		return "", fmt.Errorf("agy binary not found at %s", agyBin)
	}
	loggedIn, out := checkAgyLoginStatus(ctx, agyBin)

	r.mu.Lock()
	var pendingID, pendingURL string
	if r.pendingLogin != nil {
		pendingID = r.pendingLogin.id
		pendingURL = r.pendingLogin.authURL
	}
	r.mu.Unlock()

	b, _ := json.MarshalIndent(map[string]any{
		"loggedIn":        loggedIn,
		"output":          out,
		"hasPendingLogin": pendingID != "",
		"pendingLoginId":  pendingID,
		"pendingAuthUrl":  pendingURL,
	}, "", "  ")
	return string(b), nil
}

func (r *localToolRunner) startAgyLogin(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		OpenInMacBrowser *bool `json:"open_in_mac_browser"`
	}
	_ = json.Unmarshal(rawArgs, &p)
	openBrowser := true
	if p.OpenInMacBrowser != nil {
		openBrowser = *p.OpenInMacBrowser
	}

	agyBin := antigravityBinPath()
	if _, err := os.Stat(agyBin); err != nil {
		return "", fmt.Errorf("agy binary not found at %s", agyBin)
	}

	// Cancel any stale pending login process first.
	r.mu.Lock()
	if r.pendingLogin != nil {
		if r.pendingLogin.stdin != nil {
			_ = r.pendingLogin.stdin.Close()
		}
		if r.pendingLogin.cancel != nil {
			r.pendingLogin.cancel()
		}
		r.pendingLogin = nil
	}
	r.mu.Unlock()

	loggedOutPrevious := false
	if loggedIn, _ := checkAgyLoginStatus(ctx, agyBin); loggedIn {
		lctx, lcancel := context.WithTimeout(ctx, 8*time.Second)
		lcmd := exec.CommandContext(lctx, agyBin, "logout")
		lcmd.Env = agyEnv()
		_, lerr := lcmd.CombinedOutput()
		lcancel()
		if lerr == nil {
			loggedOutPrevious = true
		}
	}

	loginCtx, cancelLogin := context.WithTimeout(context.Background(), 5*time.Minute)
	cmd := exec.CommandContext(loginCtx, agyBin, "login", "--no-browser")
	cmd.Env = agyEnv()

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		cancelLogin()
		return "", err
	}
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = pr.Close()
		_ = pw.Close()
		cancelLogin()
		return "", err
	}

	loginID := "agy_" + strings.TrimPrefix(newJobID(), "job_")
	st := &pendingAgyLogin{
		id:        loginID,
		stdin:     stdinPipe,
		cancel:    cancelLogin,
		doneCh:    make(chan error, 1),
		startedAt: time.Now(),
	}
	urlReadyCh := make(chan string, 1)

	go func() {
		buf := make([]byte, 2048)
		found := false
		for {
			n, rerr := pr.Read(buf)
			if n > 0 {
				st.bufMu.Lock()
				st.outBuf.Write(buf[:n])
				full := st.outBuf.String()
				st.bufMu.Unlock()
				if !found {
					if m := oauthURLRe.FindString(full); m != "" {
						found = true
						urlReadyCh <- m
					}
				}
			}
			if rerr != nil {
				break
			}
		}
		_ = pr.Close()
	}()

	go func() {
		werr := cmd.Wait()
		_ = pw.Close()
		st.doneCh <- werr
		close(st.doneCh)
	}()

	var authURL string
	waitTimer := time.NewTimer(15 * time.Second)
	defer waitTimer.Stop()

	select {
	case authURL = <-urlReadyCh:
	case werr := <-st.doneCh:
		cancelLogin()
		st.bufMu.Lock()
		outText := strings.TrimSpace(st.outBuf.String())
		st.bufMu.Unlock()
		return "", fmt.Errorf("agy login exited early (%v): %s", werr, outText)
	case <-waitTimer.C:
		cancelLogin()
		return "", errors.New("timed out waiting for Antigravity OAuth URL")
	case <-ctx.Done():
		cancelLogin()
		return "", ctx.Err()
	}

	st.authURL = authURL
	r.mu.Lock()
	r.pendingLogin = st
	r.mu.Unlock()

	openedBrowser := false
	if openBrowser {
		octx, ocancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := exec.CommandContext(octx, "/usr/bin/open", authURL).Run(); err == nil {
			openedBrowser = true
		}
		ocancel()
	}

	b, _ := json.MarshalIndent(map[string]any{
		"loginId":            loginID,
		"authUrl":            authURL,
		"loggedOutPrevious":  loggedOutPrevious,
		"openedInMacBrowser": openedBrowser,
		"expiresInSeconds":   300,
		"nextStep":           "Ask the user to sign in with their Google account using the link and paste the authorization code (or full callback URL) back in chat, then pass it to antigravity_login_submit_code.",
	}, "", "  ")
	return string(b), nil
}

func (r *localToolRunner) submitAgyLoginCode(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil || strings.TrimSpace(p.Code) == "" {
		return "", errors.New("code is required")
	}

	r.mu.Lock()
	active := r.pendingLogin
	r.mu.Unlock()
	if active == nil {
		return "", errors.New("no pending Antigravity login session found; call antigravity_login_start first")
	}

	codeLine := strings.TrimSpace(p.Code) + "\n"
	if _, err := io.WriteString(active.stdin, codeLine); err != nil {
		return "", fmt.Errorf("failed to write authorization code to agy stdin: %w", err)
	}
	_ = active.stdin.Close()

	var waitErr error
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()

	select {
	case waitErr = <-active.doneCh:
	case <-timer.C:
		active.cancel()
		r.mu.Lock()
		if r.pendingLogin == active {
			r.pendingLogin = nil
		}
		r.mu.Unlock()
		return "", errors.New("timed out waiting for agy login to verify authorization code")
	case <-ctx.Done():
		return "", ctx.Err()
	}

	r.mu.Lock()
	if r.pendingLogin == active {
		r.pendingLogin = nil
	}
	r.mu.Unlock()
	active.cancel()

	active.bufMu.Lock()
	loginOut := strings.TrimSpace(active.outBuf.String())
	active.bufMu.Unlock()

	agyBin := antigravityBinPath()
	loggedIn, statusOut := checkAgyLoginStatus(ctx, agyBin)

	if waitErr != nil || !loggedIn {
		return "", fmt.Errorf("agy login failed (err=%v, status=%s): %s", waitErr, statusOut, loginOut)
	}

	b, _ := json.MarshalIndent(map[string]any{
		"ok":           true,
		"loggedIn":     true,
		"statusOutput": statusOut,
		"loginOutput":  loginOut,
	}, "", "  ")
	return string(b), nil
}

func sanitizeLocalSaveFilename(name string) string {
	normalized := strings.ReplaceAll(name, "\\", "/")
	base := filepath.Base(normalized)
	if base == "." || base == "/" || base == ".." {
		base = ""
	}
	var b strings.Builder
	b.Grow(len(base))
	for _, ch := range base {
		if ch < 0x20 || ch == 0x7f || ch == '"' || ch == '/' || ch == '\\' {
			continue
		}
		b.WriteRune(ch)
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" || clean == "." || clean == ".." {
		return ""
	}
	if len(clean) > 180 {
		clean = clean[:180]
	}
	return clean
}

func resolveDestDir(raw string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		home = os.Getenv("HOME")
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("could not resolve user home directory")
	}
	dir := strings.TrimSpace(raw)
	switch {
	case dir == "":
		dir = filepath.Join(home, "Downloads")
	case dir == "~":
		dir = home
	case strings.HasPrefix(dir, "~/"):
		dir = filepath.Join(home, dir[2:])
	}
	abs, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return "", err
	}
	return abs, nil
}

func findNonClobberingPath(destDir, filename string) (string, error) {
	candidate := filepath.Join(destDir, filename)
	if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate, nil
	}
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	if stem == "" {
		stem = "file"
	}
	for i := 1; i <= 999; i++ {
		next := filepath.Join(destDir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(next); errors.Is(err, os.ErrNotExist) {
			return next, nil
		}
	}
	return "", fmt.Errorf("too many existing copies of %s in %s", filename, destDir)
}

func (r *localToolRunner) saveUploadedFileToMac(rawArgs json.RawMessage) (string, error) {
	var p struct {
		Filename       string `json:"filename"`
		DestinationDir string `json:"destination_dir"`
		DataBase64     string `json:"data_base64"`
		Overwrite      bool   `json:"overwrite"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return "", err
	}
	cleanName := sanitizeLocalSaveFilename(p.Filename)
	if cleanName == "" {
		return "", errors.New("valid filename is required")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(p.DataBase64))
	if err != nil {
		return "", fmt.Errorf("invalid base64 payload: %w", err)
	}
	const maxSaveBytes = 10 << 20
	if len(data) == 0 || len(data) > maxSaveBytes {
		return "", fmt.Errorf("file payload must be between 1 byte and %d MiB", maxSaveBytes>>20)
	}

	destDir, err := resolveDestDir(p.DestinationDir)
	if err != nil {
		return "", fmt.Errorf("invalid destination directory: %w", err)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", fmt.Errorf("failed to create directory %s: %w", destDir, err)
	}

	finalPath := filepath.Join(destDir, cleanName)
	_, statErr := os.Stat(finalPath)
	existed := statErr == nil
	if !p.Overwrite {
		finalPath, err = findNonClobberingPath(destDir, cleanName)
		if err != nil {
			return "", err
		}
	}

	tmp, err := os.CreateTemp(destDir, ".opsdeck-save-*")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file in %s: %w", destDir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", err
	}
	cleanup = false

	b, _ := json.MarshalIndent(map[string]any{
		"saved":       true,
		"path":        finalPath,
		"directory":   destDir,
		"filename":    filepath.Base(finalPath),
		"sizeBytes":   len(data),
		"overwritten": existed && p.Overwrite,
	}, "", "  ")
	return string(b), nil
}
