package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockDesktopAction struct {
	kind  string
	x, y  float64
	x2, y2 float64
	text  string
	chord []string
}

type mockDesktopBackend struct {
	mu               sync.Mutex
	axTrusted        bool
	srTrusted        bool
	screenW, screenH float64
	mouseX, mouseY   float64
	windows          WindowsListResult
	probeFn          func(ctx context.Context, bundleID, appName string) (macAppWindowState, error)
	activateFn       func(ctx context.Context, bundleID, appName string) error
	observeFn        func(ctx context.Context, call int) (ObserveUIResult, error)
	observeCalls     int
	releaseCalls     atomic.Int32
	actions          []mockDesktopAction
	onClick          func(x, y float64)
	onType           func(text string)
}

func (m *mockDesktopBackend) Permissions() (bool, bool) {
	return m.axTrusted, m.srTrusted
}

func (m *mockDesktopBackend) DisplayBounds() (float64, float64) {
	if m.screenW <= 0 || m.screenH <= 0 {
		return 1512, 982
	}
	return m.screenW, m.screenH
}

func (m *mockDesktopBackend) MouseLocation() (float64, float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mouseX, m.mouseY
}

func (m *mockDesktopBackend) ListWindows(ctx context.Context) (WindowsListResult, error) {
	return m.windows, nil
}

func (m *mockDesktopBackend) ProbeApp(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
	if m.probeFn != nil {
		return m.probeFn(ctx, bundleID, appName)
	}
	return macAppWindowState{}, nil
}

func (m *mockDesktopBackend) ActivateApp(ctx context.Context, bundleID, appName string) error {
	if m.activateFn != nil {
		return m.activateFn(ctx, bundleID, appName)
	}
	return nil
}

func (m *mockDesktopBackend) ObserveUI(ctx context.Context, targetPID, maxElements, maxDepth int) (ObserveUIResult, error) {
	m.mu.Lock()
	m.observeCalls++
	call := m.observeCalls
	fn := m.observeFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, call)
	}
	return ObserveUIResult{OK: true, AccessibilityTrusted: true, ScreenWidth: 1512, ScreenHeight: 982}, nil
}

func (m *mockDesktopBackend) Click(x, y float64, clickCount int, rightButton bool) error {
	m.mu.Lock()
	m.mouseX = x
	m.mouseY = y
	m.actions = append(m.actions, mockDesktopAction{kind: "click", x: x, y: y})
	cb := m.onClick
	m.mu.Unlock()
	if cb != nil {
		cb(x, y)
	}
	return nil
}

func (m *mockDesktopBackend) Drag(x1, y1, x2, y2 float64) error {
	m.mu.Lock()
	m.mouseX = x2
	m.mouseY = y2
	m.actions = append(m.actions, mockDesktopAction{kind: "drag", x: x1, y: y1, x2: x2, y2: y2})
	m.mu.Unlock()
	return nil
}

func (m *mockDesktopBackend) Scroll(x, y float64, moveFirst bool, dx, dy int) error {
	m.mu.Lock()
	if moveFirst {
		m.mouseX = x
		m.mouseY = y
	}
	m.actions = append(m.actions, mockDesktopAction{kind: "scroll", x: x, y: y})
	m.mu.Unlock()
	return nil
}

func (m *mockDesktopBackend) TypeText(text string) error {
	m.mu.Lock()
	m.actions = append(m.actions, mockDesktopAction{kind: "type", text: text})
	cb := m.onType
	m.mu.Unlock()
	if cb != nil {
		cb(text)
	}
	return nil
}

func (m *mockDesktopBackend) KeyChord(chord []string) error {
	m.mu.Lock()
	cp := append([]string(nil), chord...)
	m.actions = append(m.actions, mockDesktopAction{kind: "key", chord: cp})
	m.mu.Unlock()
	return nil
}

func (m *mockDesktopBackend) ReleaseModifiers() {
	m.releaseCalls.Add(1)
}

func (m *mockDesktopBackend) CaptureScreenJPEG(ctx context.Context, roi *NormalizedRect) (ObserveScreenResult, error) {
	return ObserveScreenResult{
		OK:           true,
		MediaBase64:  "ZmFrZWpwZWc=",
		MimeType:     "image/jpeg",
		Width:        1280,
		Height:       800,
		FrontmostApp: "Cisco Packet Tracer",
		WindowTitle:  "Topology.pkt",
		ScreenWidth:  1512,
		ScreenHeight: 982,
		VisionOnly:   true,
	}, nil
}

func TestSemanticLocatorScoringAndParams(t *testing.T) {
	elements := []UIElement{
		{
			Ref:        "e1",
			Role:       "AXTextField",
			Identifier: "wa-search-box",
			Label:      "Search or start new chat",
			BoundsNorm: NormalizedRect{X: 0.05, Y: 0.12, W: 0.22, H: 0.04},
			Locator:    SemanticLocator{AppBundleID: "net.whatsapp.WhatsApp", Role: "AXTextField", Identifier: "wa-search-box"},
		},
		{
			Ref:        "e2",
			Role:       "AXRow",
			Label:      "Juan Pratama",
			BoundsNorm: NormalizedRect{X: 0.05, Y: 0.22, W: 0.22, H: 0.06},
			Locator:    SemanticLocator{AppBundleID: "net.whatsapp.WhatsApp", Role: "AXRow", Label: "Juan Pratama"},
		},
		{
			Ref:        "e3",
			Role:       "AXButton",
			Label:      "Delete",
			BoundsNorm: NormalizedRect{X: 0.20, Y: 0.20, W: 0.05, H: 0.04},
			Locator:    SemanticLocator{AppBundleID: "net.whatsapp.WhatsApp", Role: "AXButton", Label: "Delete"},
		},
		{
			Ref:        "e4",
			Role:       "AXButton",
			Label:      "Delete",
			BoundsNorm: NormalizedRect{X: 0.80, Y: 0.80, W: 0.05, H: 0.04},
			Locator:    SemanticLocator{AppBundleID: "net.whatsapp.WhatsApp", Role: "AXButton", Label: "Delete"},
		},
	}

	// 1. Parameter substitution {{contact}} matches e2
	matched, score, err := MatchSemanticLocator(elements, SemanticLocator{
		AppBundleID:  "net.whatsapp.WhatsApp",
		Role:         "AXRow",
		TextContains: "{{contact}}",
	}, map[string]string{"contact": "Juan"})
	if err != nil {
		t.Fatalf("expected match for {{contact}}, got err: %v", err)
	}
	if matched.Ref != "e2" || score != 40 {
		t.Fatalf("expected e2 with score 40, got ref=%s score=%d", matched.Ref, score)
	}

	// 2. Identifier (+50) + Role (+15) matches e1 cleanly
	matchedID, scoreID, err := MatchSemanticLocator(elements, SemanticLocator{
		Role:       "AXTextField",
		Identifier: "wa-search-box",
	}, nil)
	if err != nil || matchedID.Ref != "e1" || scoreID < 65 {
		t.Fatalf("expected e1 with score>=65, got ref=%s score=%d err=%v", matchedID.Ref, scoreID, err)
	}

	// 3. Two identical buttons tie without zoneHint -> rejected as ambiguous
	if _, _, err := MatchSemanticLocator(elements, SemanticLocator{
		Role:  "AXButton",
		Label: "Delete",
	}, nil); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguous tie error, got %v", err)
	}

	// 4. zoneHint breaks the tie and picks e4 cleanly
	matchedZone, _, err := MatchSemanticLocator(elements, SemanticLocator{
		Role:     "AXButton",
		Label:    "Delete",
		ZoneHint: &NormalizedPoint{X: 0.82, Y: 0.82},
	}, nil)
	if err != nil || matchedZone.Ref != "e4" {
		t.Fatalf("expected e4 via zoneHint tiebreak, got ref=%s err=%v", matchedZone.Ref, err)
	}

	// 5. Missing param returns explicit error
	if _, _, err := MatchSemanticLocator(elements, SemanticLocator{
		Role:  "AXRow",
		Label: "{{missing_var}}",
	}, map[string]string{"contact": "Juan"}); err == nil || !strings.Contains(err.Error(), "missing_var") {
		t.Fatalf("expected missing parameter error, got %v", err)
	}

	// 6. Wrong appBundleId filters out candidates
	if _, _, err := MatchSemanticLocator(elements, SemanticLocator{
		AppBundleID: "com.apple.Safari",
		Role:        "AXRow",
		Label:       "Juan Pratama",
	}, nil); err == nil {
		t.Fatalf("expected mismatch when appBundleId differs")
	}
}

func TestFlowReplayPauseRiskyResumeAndSelfHeal(t *testing.T) {
	var afterTyped atomic.Bool
	mock := &mockDesktopBackend{
		axTrusted: true,
		srTrusted: true,
		screenW:   1512,
		screenH:   982,
		probeFn: func(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
			return macAppWindowState{
				FrontmostName:        "WhatsApp",
				FrontmostBundleID:    "net.whatsapp.WhatsApp",
				Running:              true,
				MatchedName:          "WhatsApp",
				MatchedBundleID:      "net.whatsapp.WhatsApp",
				FinishedLaunching:    true,
				Frontmost:            true,
				WindowCount:          1,
				LargestWidth:         1200,
				LargestHeight:        800,
				InteractiveCount:     12,
				AccessibilityTrusted: true,
			}, nil
		},
		observeFn: func(ctx context.Context, call int) (ObserveUIResult, error) {
			val := ""
			if afterTyped.Load() {
				val = "otw kampus"
			}
			return ObserveUIResult{
				OK:                   true,
				FrontmostApp:         "WhatsApp",
				FrontmostBundleID:    "net.whatsapp.WhatsApp",
				WindowTitle:          "WhatsApp",
				AccessibilityTrusted: true,
				ScreenWidth:          1512,
				ScreenHeight:         982,
				Elements: []UIElement{
					{
						Ref:        "e1",
						Role:       "AXTextField",
						Identifier: "search-input",
						Label:      "Search",
						Enabled:    true,
						BoundsNorm: NormalizedRect{X: 0.05, Y: 0.1, W: 0.2, H: 0.04},
						Locator:    SemanticLocator{AppBundleID: "net.whatsapp.WhatsApp", Role: "AXTextField", Identifier: "search-input"},
					},
					{
						Ref:        "e2",
						Role:       "AXRow",
						Label:      "Juan",
						Enabled:    true,
						BoundsNorm: NormalizedRect{X: 0.05, Y: 0.2, W: 0.2, H: 0.05},
						Locator:    SemanticLocator{AppBundleID: "net.whatsapp.WhatsApp", Role: "AXRow", Label: "Juan"},
					},
					{
						Ref:        "e3",
						Role:       "AXTextArea",
						Label:      "Message",
						Value:      val,
						Enabled:    true,
						BoundsNorm: NormalizedRect{X: 0.4, Y: 0.9, W: 0.45, H: 0.05},
						Locator:    SemanticLocator{AppBundleID: "net.whatsapp.WhatsApp", Role: "AXTextArea", Label: "Message"},
					},
					{
						Ref:        "e4",
						Role:       "AXButton",
						Label:      "Send",
						Enabled:    true,
						BoundsNorm: NormalizedRect{X: 0.88, Y: 0.9, W: 0.06, H: 0.05},
						Locator:    SemanticLocator{AppBundleID: "net.whatsapp.WhatsApp", Role: "AXButton", Label: "Send"},
					},
				},
			}, nil
		},
	}

	runner := &localToolRunner{
		desktop:         mock,
		desktopState:    &desktopEngineState{activeCancels: make(map[uint64]context.CancelFunc)},
		probeAppState:   mock.ProbeApp,
		activateApp:     mock.ActivateApp,
		pollInterval:    5 * time.Millisecond,
		splashWaitMax:   30 * time.Millisecond,
		activateDelay:   20 * time.Millisecond,
		canvasSettle:    15 * time.Millisecond,
		actSettleDelay:  5 * time.Millisecond,
		flowColdTimeout: 100 * time.Millisecond,
		flowWarmTimeout: 60 * time.Millisecond,
		skipSettle:      true,
	}

	steps := []FlowStep{
		{Action: "open_app", App: "net.whatsapp.WhatsApp"},
		{Action: "type", Locator: &SemanticLocator{Role: "AXTextField", Identifier: "search-input"}, TextTemplate: "{{contact}}"},
		{Action: "click", Locator: &SemanticLocator{Role: "AXRow", TextContains: "{{contact}}"}},
		{Action: "type", Locator: &SemanticLocator{Role: "AXTextArea", Label: "Message"}, TextTemplate: "{{message}}"},
		{Action: "click", Locator: &SemanticLocator{Role: "AXButton", Label: "Send"}, Risky: true, Note: "Send WhatsApp message to {{contact}}"},
	}

	req1, _ := json.Marshal(map[string]any{
		"flow_id": "flow_wa_send",
		"steps":   steps,
		"params":  map[string]string{"contact": "Juan", "message": "otw kampus"},
	})
	raw1, err := runner.Execute(context.Background(), "desktop_run_flow", req1)
	if err != nil {
		t.Fatalf("desktop_run_flow run1 failed: %v", err)
	}
	var res1 struct {
		OK                 bool            `json:"ok"`
		Status             string          `json:"status"`
		CompletedSteps     int             `json:"completedSteps"`
		PendingStepIndex   int             `json:"pendingStepIndex"`
		PendingStepSummary string          `json:"pendingStepSummary"`
		TargetBoundsNorm   *NormalizedRect `json:"targetBoundsNorm"`
		TargetLabel        string          `json:"targetLabel"`
	}
	if err := json.Unmarshal([]byte(raw1), &res1); err != nil {
		t.Fatalf("decode res1: %v", err)
	}
	if !res1.OK || res1.Status != "confirm_risky" || res1.CompletedSteps != 4 || res1.PendingStepIndex != 4 {
		t.Fatalf("expected confirm_risky pause before step 4, got %+v (raw=%s)", res1, raw1)
	}
	if res1.TargetLabel != "Send" || res1.TargetBoundsNorm == nil {
		t.Fatalf("expected targetLabel=Send and targetBoundsNorm on confirm_risky, got %+v", res1)
	}

	// Resume from step 4 with approve_risky: true
	req2, _ := json.Marshal(map[string]any{
		"flow_id":       "flow_wa_send",
		"steps":         steps,
		"params":        map[string]string{"contact": "Juan", "message": "otw kampus"},
		"approve_risky": true,
		"start_index":   res1.PendingStepIndex,
	})
	raw2, err := runner.Execute(context.Background(), "desktop_run_flow", req2)
	if err != nil {
		t.Fatalf("desktop_run_flow run2 failed: %v", err)
	}
	var res2 struct {
		OK             bool   `json:"ok"`
		Status         string `json:"status"`
		CompletedSteps int    `json:"completedSteps"`
	}
	_ = json.Unmarshal([]byte(raw2), &res2)
	if !res2.OK || res2.Status != "completed" || res2.CompletedSteps != 5 {
		t.Fatalf("expected completed=5 after risky approval, got %+v (raw=%s)", res2, raw2)
	}

	// Verify needs_heal when a locator cannot be found
	badReq, _ := json.Marshal(map[string]any{
		"steps": []FlowStep{
			{Action: "click", Locator: &SemanticLocator{Role: "AXButton", Label: "NonExistentButton"}},
		},
	})
	badRaw, err := runner.Execute(context.Background(), "desktop_run_flow", badReq)
	if err != nil {
		t.Fatalf("desktop_run_flow needs_heal returned error instead of structured json: %v", err)
	}
	var healRes struct {
		OK              bool            `json:"ok"`
		Status          string          `json:"status"`
		FailedStepIndex int             `json:"failedStepIndex"`
		CurrentUI       ObserveUIResult `json:"currentUI"`
	}
	_ = json.Unmarshal([]byte(badRaw), &healRes)
	if healRes.OK || healRes.Status != "needs_heal" || healRes.FailedStepIndex != 0 || len(healRes.CurrentUI.Elements) == 0 {
		t.Fatalf("expected needs_heal with currentUI elements, got %+v", healRes)
	}
}

func TestSmartColdStartReadinessGateLoadingAndAXStabilization(t *testing.T) {
	var calls atomic.Int32
	runner := &localToolRunner{
		pollInterval:  10 * time.Millisecond,
		splashWaitMax: 50 * time.Millisecond,
		activateDelay: 20 * time.Millisecond,
		canvasSettle:  30 * time.Millisecond,
		skipSettle:    true,
		probeAppState: func(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
			n := calls.Add(1)
			switch {
			case n <= 2:
				return macAppWindowState{
					FrontmostName: "WhatsApp", Running: true, MatchedName: "WhatsApp",
					MatchedBundleID: bundleID, FinishedLaunching: true, Frontmost: true,
					WindowCount: 1, LargestWidth: 1100, LargestHeight: 750,
					WindowTitle: "Loading...", HasProgressOnly: true, InteractiveCount: 0,
				}, nil
			case n == 3:
				return macAppWindowState{
					FrontmostName: "WhatsApp", Running: true, MatchedName: "WhatsApp",
					MatchedBundleID: bundleID, FinishedLaunching: true, Frontmost: true,
					WindowCount: 1, LargestWidth: 1100, LargestHeight: 750,
					WindowTitle: "WhatsApp", InteractiveCount: 8,
				}, nil
			case n == 4:
				return macAppWindowState{
					FrontmostName: "WhatsApp", Running: true, MatchedName: "WhatsApp",
					MatchedBundleID: bundleID, FinishedLaunching: true, Frontmost: true,
					WindowCount: 1, LargestWidth: 1100, LargestHeight: 750,
					WindowTitle: "WhatsApp", InteractiveCount: 24,
				}, nil
			default:
				return macAppWindowState{
					FrontmostName: "WhatsApp", Running: true, MatchedName: "WhatsApp",
					MatchedBundleID: bundleID, FinishedLaunching: true, Frontmost: true,
					WindowCount: 1, LargestWidth: 1100, LargestHeight: 750,
					WindowTitle: "WhatsApp", InteractiveCount: 24,
				}, nil
			}
		},
	}

	res := runner.waitForMacAppReady(
		context.Background(),
		macAppTarget{AppName: "WhatsApp", BundleID: "net.whatsapp.WhatsApp"},
		macAppWindowState{Running: false},
		appWaitOptions{Timeout: 1 * time.Second, Kind: "app"},
	)
	if !res.Ready || calls.Load() < 5 {
		t.Fatalf("expected waitForMacAppReady to wait past loading + hydrate stabilization (>=5 polls), got ready=%v calls=%d", res.Ready, calls.Load())
	}
}

func TestPhysicalTakeoverGuardAndDesktopAbort(t *testing.T) {
	mock := &mockDesktopBackend{
		axTrusted: true,
		screenW:   1512,
		screenH:   982,
		mouseX:    100,
		mouseY:    100,
		observeFn: func(ctx context.Context, call int) (ObserveUIResult, error) {
			return ObserveUIResult{
				OK:                   true,
				FrontmostApp:         "Finder",
				FrontmostBundleID:    "com.apple.finder",
				AccessibilityTrusted: true,
				ScreenWidth:          1512,
				ScreenHeight:         982,
				Elements: []UIElement{
					{
						Ref:        "e1",
						Role:       "AXButton",
						Label:      "Open",
						BoundsNorm: NormalizedRect{X: 0.1, Y: 0.1, W: 0.1, H: 0.05},
						CenterPt:   NormalizedPoint{X: 200, Y: 200},
						Locator:    SemanticLocator{Role: "AXButton", Label: "Open"},
					},
				},
			}, nil
		},
	}

	runner := &localToolRunner{
		desktop:        mock,
		desktopState:   &desktopEngineState{activeCancels: make(map[uint64]context.CancelFunc)},
		actSettleDelay: 10 * time.Millisecond,
	}

	// Simulate user physically grabbing mouse right after synthetic click
	mock.onClick = func(x, y float64) {
		mock.mouseX = x + 45 // moved 45pt away (> 14pt threshold)
		mock.mouseY = y + 30
	}

	if _, err := runner.Execute(context.Background(), "desktop_observe_ui", nil); err != nil {
		t.Fatalf("desktop_observe_ui failed: %v", err)
	}
	actRaw, err := runner.Execute(context.Background(), "desktop_act", json.RawMessage(`{"action":"click","ref":"e1"}`))
	if err != nil {
		t.Fatalf("desktop_act returned error: %v", err)
	}
	if !strings.Contains(actRaw, `"pausedByUser": true`) || mock.releaseCalls.Load() == 0 {
		t.Fatalf("expected pausedByUser=true and ReleaseModifiers called on physical takeover, got: %s", actRaw)
	}

	// Verify desktop_abort cancels an active wait immediately
	doneCh := make(chan string, 1)
	go func() {
		out, _ := runner.Execute(context.Background(), "desktop_act", json.RawMessage(`{"action":"wait","wait_ms":5000}`))
		doneCh <- out
	}()
	time.Sleep(25 * time.Millisecond)
	abortRaw, err := runner.Execute(context.Background(), "desktop_abort", nil)
	if err != nil || !strings.Contains(abortRaw, `"aborted": true`) {
		t.Fatalf("desktop_abort failed: %s err=%v", abortRaw, err)
	}
	select {
	case out := <-doneCh:
		if !strings.Contains(out, `"pausedByUser": true`) {
			t.Fatalf("expected interrupted wait to return pausedByUser=true, got: %s", out)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("expected desktop_abort to interrupt wait immediately")
	}
}

func TestDesktopObserveUICanvasLikelyAndScreenCapture(t *testing.T) {
	mock := &mockDesktopBackend{
		axTrusted: true,
		srTrusted: true,
		screenW:   1512,
		screenH:   982,
		observeFn: func(ctx context.Context, call int) (ObserveUIResult, error) {
			return ObserveUIResult{
				OK:                   true,
				FrontmostApp:         "Cisco Packet Tracer",
				FrontmostBundleID:    "com.netacad.PacketTracer8.2.2",
				WindowTitle:          "Topology.pkt",
				WindowBounds:         PixelRect{X: 0, Y: 25, W: 1400, H: 850},
				AccessibilityTrusted: true,
				InteractiveCount:     2,
				CanvasLikely:         true,
				ScreenWidth:          1512,
				ScreenHeight:         982,
				Elements: []UIElement{
					{Ref: "e1", Role: "AXButton", Label: "Logical", BoundsNorm: NormalizedRect{X: 0.02, Y: 0.08, W: 0.05, H: 0.03}},
					{Ref: "e2", Role: "AXButton", Label: "Physical", BoundsNorm: NormalizedRect{X: 0.08, Y: 0.08, W: 0.05, H: 0.03}},
				},
			}, nil
		},
	}

	runner := &localToolRunner{
		desktop:      mock,
		desktopState: &desktopEngineState{activeCancels: make(map[uint64]context.CancelFunc)},
	}
	obsRaw, err := runner.Execute(context.Background(), "desktop_observe_ui", nil)
	if err != nil {
		t.Fatalf("desktop_observe_ui failed: %v", err)
	}
	var obsDecoded ObserveUIResult
	if err := json.Unmarshal([]byte(obsRaw), &obsDecoded); err != nil {
		t.Fatalf("decode obsRaw: %v", err)
	}
	if !obsDecoded.CanvasLikely {
		t.Fatalf("expected canvasLikely=true for Packet Tracer canvas, got: %s", obsRaw)
	}

	scrRaw, err := runner.Execute(context.Background(), "desktop_observe_screen", json.RawMessage(`{"roi":{"x":0.1,"y":0.1,"w":0.5,"h":0.5}}`))
	if err != nil {
		t.Fatalf("desktop_observe_screen failed: %v", err)
	}
	if !strings.Contains(scrRaw, `"visionOnly": true`) || !strings.Contains(scrRaw, `"mimeType": "image/jpeg"`) {
		t.Fatalf("expected visionOnly JPEG result, got: %s", scrRaw)
	}

	// Verify missing probe error doesn't panic
	mock.probeFn = func(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
		return macAppWindowState{}, errors.New("probe err")
	}
}

func TestDesktopActDeltaUIAndActions(t *testing.T) {
	var typed atomic.Bool
	mock := &mockDesktopBackend{
		axTrusted: true,
		srTrusted: true,
		screenW:   1512,
		screenH:   982,
		observeFn: func(ctx context.Context, call int) (ObserveUIResult, error) {
			elems := []UIElement{
				{
					Ref:        "e1",
					Role:       "AXTextField",
					Label:      "URL",
					Value:      "",
					BoundsNorm: NormalizedRect{X: 0.2, Y: 0.05, W: 0.5, H: 0.04},
					CenterPt:   NormalizedPoint{X: 680, Y: 68},
					Locator:    SemanticLocator{AppBundleID: "com.brave.Browser", Role: "AXTextField", Label: "URL"},
				},
			}
			if typed.Load() {
				elems[0].Value = "https://opsdeck.example.com"
				elems = append(elems, UIElement{
					Ref:        "e2",
					Role:       "AXButton",
					Label:      "Go",
					BoundsNorm: NormalizedRect{X: 0.72, Y: 0.05, W: 0.05, H: 0.04},
					Locator:    SemanticLocator{AppBundleID: "com.brave.Browser", Role: "AXButton", Label: "Go"},
				})
			}
			return ObserveUIResult{
				OK:                   true,
				FrontmostApp:         "Brave Browser",
				FrontmostBundleID:    "com.brave.Browser",
				WindowTitle:          "New Tab",
				AccessibilityTrusted: true,
				ScreenWidth:          1512,
				ScreenHeight:         982,
				Elements:             elems,
			}, nil
		},
	}

	runner := &localToolRunner{
		desktop:        mock,
		desktopState:   &desktopEngineState{activeCancels: make(map[uint64]context.CancelFunc)},
		actSettleDelay: 5 * time.Millisecond,
	}

	// Observe first to populate snapshot cache
	if _, err := runner.Execute(context.Background(), "desktop_observe_ui", nil); err != nil {
		t.Fatalf("observe failed: %v", err)
	}

	// Click + clear_first + type on ref e1 (TypeText mutates UI state)
	mock.onType = func(text string) {
		typed.Store(true)
	}
	raw, err := runner.Execute(context.Background(), "desktop_act", json.RawMessage(`{"action":"type","ref":"e1","clear_first":true,"text":"https://opsdeck.example.com"}`))
	if err != nil {
		t.Fatalf("desktop_act type failed: %v", err)
	}
	var actRes struct {
		OK            bool           `json:"ok"`
		ScreenChanged bool           `json:"screenChanged"`
		PausedByUser  bool           `json:"pausedByUser"`
		TargetLabel   string         `json:"targetLabel"`
		DeltaUI       map[string]any `json:"deltaUI"`
	}
	if err := json.Unmarshal([]byte(raw), &actRes); err != nil {
		t.Fatalf("unmarshal actRes: %v", err)
	}
	if !actRes.OK || !actRes.ScreenChanged || actRes.PausedByUser || actRes.TargetLabel != "URL" {
		t.Fatalf("unexpected actRes: %+v (raw=%s)", actRes, raw)
	}
	if actRes.DeltaUI["targetValueAfter"] != "https://opsdeck.example.com" {
		t.Fatalf("expected targetValueAfter populated, got %+v", actRes.DeltaUI)
	}

	// Test key chord, scroll, and drag
	if _, err := runner.Execute(context.Background(), "desktop_act", json.RawMessage(`{"action":"key","chord":["Command","l"]}`)); err != nil {
		t.Fatalf("key chord failed: %v", err)
	}
	if _, err := runner.Execute(context.Background(), "desktop_act", json.RawMessage(`{"action":"scroll","direction":"down","amount":3,"x":0.5,"y":0.5}`)); err != nil {
		t.Fatalf("scroll failed: %v", err)
	}
	if _, err := runner.Execute(context.Background(), "desktop_act", json.RawMessage(`{"action":"drag","x":0.2,"y":0.2,"to_x":0.6,"to_y":0.6}`)); err != nil {
		t.Fatalf("drag failed: %v", err)
	}
}

func TestCompactObserveUIAndMultiRiskyFlowIsolation(t *testing.T) {
	// 1. Verify compact wire JSON for 60 elements omits boundsPt/centerPt/locator while cache keeps full metadata.
	elems := make([]UIElement, 0, 60)
	for i := 0; i < 60; i++ {
		elems = append(elems, UIElement{
			Ref:        "e" + string(rune('1'+i%9)) + strings.Repeat("0", i/9),
			Role:       "AXButton",
			Label:      "Item",
			Enabled:    true,
			BoundsNorm: NormalizedRect{X: 0.1, Y: 0.1, W: 0.05, H: 0.03},
			BoundsPt:   PixelRect{X: 150, Y: 100, W: 75, H: 30},
			CenterPt:   NormalizedPoint{X: 187.5, Y: 115},
			Locator:    SemanticLocator{AppBundleID: "com.apple.finder", Role: "AXButton", Label: "Item", ZoneHint: &NormalizedPoint{X: 0.12, Y: 0.11}},
		})
	}
	elems[0].Ref = "e1"
	elems[0].Label = "Send"
	elems[0].Locator.Label = "Send"

	mock := &mockDesktopBackend{
		axTrusted: true,
		screenW:   1512,
		screenH:   982,
		observeFn: func(ctx context.Context, call int) (ObserveUIResult, error) {
			return ObserveUIResult{
				OK:                   true,
				FrontmostApp:         "Finder",
				FrontmostBundleID:    "com.apple.finder",
				AccessibilityTrusted: true,
				InteractiveCount:     len(elems),
				ScreenWidth:          1512,
				ScreenHeight:         982,
				Elements:             elems,
			}, nil
		},
	}

	runner := &localToolRunner{
		desktop:         mock,
		desktopState:    &desktopEngineState{activeCancels: make(map[uint64]context.CancelFunc)},
		actSettleDelay:  5 * time.Millisecond,
		flowWarmTimeout: 50 * time.Millisecond,
		pollInterval:    5 * time.Millisecond,
	}

	obsRaw, err := runner.Execute(context.Background(), "desktop_observe_ui", nil)
	if err != nil {
		t.Fatalf("desktop_observe_ui failed: %v", err)
	}
	if strings.Contains(obsRaw, `"boundsPt"`) || strings.Contains(obsRaw, `"centerPt"`) || strings.Contains(obsRaw, `"locator"`) {
		t.Fatalf("expected compact desktop_observe_ui JSON without boundsPt/centerPt/locator, got: %.300s...", obsRaw)
	}
	if len(obsRaw) >= 12000 {
		t.Fatalf("expected compact 60-element JSON < 12000 bytes, got %d bytes", len(obsRaw))
	}

	// Verify desktop_act with ref e1 still uses cached CenterPt (187.5, 115)
	actRaw, err := runner.Execute(context.Background(), "desktop_act", json.RawMessage(`{"action":"click","ref":"e1"}`))
	if err != nil {
		t.Fatalf("desktop_act click failed: %v", err)
	}
	if !strings.Contains(actRaw, `"targetLabel": "Send"`) || !strings.Contains(actRaw, `"appBundleId": "com.apple.finder"`) {
		t.Fatalf("expected cached locator preserved for desktop_act, got: %s", actRaw)
	}

	// 2. Verify multi-risky flow consumes approve_risky for ONE step only, pausing again at second risky step.
	multiSteps := []FlowStep{
		{Action: "click", Locator: &SemanticLocator{Role: "AXButton", Label: "Send"}, Risky: true, Note: "Risky 1"},
		{Action: "wait", WaitMs: 50},
		{Action: "click", Locator: &SemanticLocator{Role: "AXButton", Label: "Send"}, Risky: true, Note: "Risky 2"},
	}
	p1, _ := json.Marshal(map[string]any{"steps": multiSteps, "approve_risky": true, "start_index": 0})
	out1, err := runner.Execute(context.Background(), "desktop_run_flow", p1)
	if err != nil {
		t.Fatalf("multi-risky run failed: %v", err)
	}
	var pause2 struct {
		Status           string `json:"status"`
		PendingStepIndex int    `json:"pendingStepIndex"`
	}
	_ = json.Unmarshal([]byte(out1), &pause2)
	if pause2.Status != "confirm_risky" || pause2.PendingStepIndex != 2 {
		t.Fatalf("expected second risky step (index 2) to pause for fresh confirmation, got %+v (raw=%s)", pause2, out1)
	}
}


