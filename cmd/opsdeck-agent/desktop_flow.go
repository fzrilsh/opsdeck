package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultObserveMaxElements = 120
	defaultObserveMaxDepth    = 28
	defaultSnapshotCacheLimit = 10
	defaultColdStartTimeout   = 20 * time.Second
	defaultWarmSwitchTimeout  = 3 * time.Second
	defaultFlowColdLocator    = 15 * time.Second
	defaultFlowWarmLocator    = 3 * time.Second
	defaultActSettleDelay     = 220 * time.Millisecond
	takeoverThresholdPt       = 14.0
	takeoverFreshWindow       = 20 * time.Second
)

type NormalizedRect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type NormalizedPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type PixelRect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type SemanticLocator struct {
	AppBundleID  string           `json:"appBundleId,omitempty"`
	Role         string           `json:"role,omitempty"`
	Subrole      string           `json:"subrole,omitempty"`
	Identifier   string           `json:"identifier,omitempty"`
	Label        string           `json:"label,omitempty"`
	Placeholder  string           `json:"placeholder,omitempty"`
	TextContains string           `json:"textContains,omitempty"`
	ZoneHint     *NormalizedPoint `json:"zoneHint,omitempty"`
}

type UIElement struct {
	Ref         string          `json:"ref"`
	Role        string          `json:"role"`
	Subrole     string          `json:"subrole,omitempty"`
	Identifier  string          `json:"identifier,omitempty"`
	Label       string          `json:"label,omitempty"`
	Value       string          `json:"value,omitempty"`
	Placeholder string          `json:"placeholder,omitempty"`
	Enabled     bool            `json:"enabled"`
	Focused     bool            `json:"focused,omitempty"`
	HasPress    bool            `json:"hasPress,omitempty"`
	BoundsNorm  NormalizedRect  `json:"boundsNorm"`
	BoundsPt    PixelRect       `json:"boundsPt,omitempty"`
	CenterPt    NormalizedPoint `json:"centerPt,omitempty"`
	Locator     SemanticLocator `json:"locator"`
}

type WindowInfo struct {
	WindowID    int            `json:"windowId"`
	PID         int            `json:"pid"`
	AppName     string         `json:"appName"`
	BundleID    string         `json:"bundleId,omitempty"`
	Title       string         `json:"title,omitempty"`
	Layer       int            `json:"layer"`
	IsFrontmost bool           `json:"isFrontmost"`
	Bounds      PixelRect      `json:"bounds"`
	BoundsNorm  NormalizedRect `json:"boundsNorm"`
}

type WindowsListResult struct {
	FrontmostApp           string       `json:"frontmostApp"`
	FrontmostBundleID      string       `json:"frontmostBundleId"`
	FrontmostPID           int          `json:"frontmostPid"`
	ScreenLocked           bool         `json:"screenLocked"`
	ScreenWidth            float64      `json:"screenWidth"`
	ScreenHeight           float64      `json:"screenHeight"`
	AccessibilityTrusted   bool         `json:"accessibilityTrusted"`
	ScreenRecordingTrusted bool         `json:"screenRecordingTrusted"`
	Windows                []WindowInfo `json:"windows"`
	DurationMs             int64        `json:"durationMs"`
}

type ObserveUIResult struct {
	OK                   bool           `json:"ok"`
	SnapshotID           string         `json:"snapshotId"`
	FrontmostApp         string         `json:"frontmostApp"`
	FrontmostBundleID    string         `json:"frontmostBundleId"`
	FrontmostPID         int            `json:"frontmostPid"`
	ScreenLocked         bool           `json:"screenLocked"`
	WindowTitle          string         `json:"windowTitle,omitempty"`
	WindowBounds         PixelRect      `json:"windowBounds"`
	WindowBoundsNorm     NormalizedRect `json:"windowBoundsNorm"`
	ScreenWidth          float64        `json:"screenWidth"`
	ScreenHeight         float64        `json:"screenHeight"`
	AccessibilityTrusted bool           `json:"accessibilityTrusted"`
	InteractiveCount     int            `json:"interactiveCount"`
	CanvasLikely         bool           `json:"canvasLikely"`
	HasProgressIndicator bool           `json:"hasProgressIndicator,omitempty"`
	TreeHash             string         `json:"treeHash"`
	Elements             []UIElement    `json:"elements"`
	WaitedApp            *appWaitResult `json:"waitedApp,omitempty"`
	Note                 string         `json:"note,omitempty"`
}

type ObserveScreenResult struct {
	OK                     bool    `json:"ok"`
	MediaBase64            string  `json:"mediaBase64"`
	MimeType               string  `json:"mimeType"`
	Width                  int     `json:"width,omitempty"`
	Height                 int     `json:"height,omitempty"`
	FrontmostApp           string  `json:"frontmostApp"`
	FrontmostBundleID      string  `json:"frontmostBundleId,omitempty"`
	WindowTitle            string  `json:"windowTitle,omitempty"`
	ScreenWidth            float64 `json:"screenWidth"`
	ScreenHeight           float64 `json:"screenHeight"`
	ScreenRecordingTrusted bool    `json:"screenRecordingTrusted"`
	VisionOnly             bool    `json:"visionOnly"`
}

type FlowStep struct {
	Action       string           `json:"action"`
	App          string           `json:"app,omitempty"`
	Locator      *SemanticLocator `json:"locator,omitempty"`
	X            *float64         `json:"x,omitempty"`
	Y            *float64         `json:"y,omitempty"`
	ToX          *float64         `json:"toX,omitempty"`
	ToY          *float64         `json:"toY,omitempty"`
	Text         string           `json:"text,omitempty"`
	TextTemplate string           `json:"textTemplate,omitempty"`
	ClearFirst   bool             `json:"clearFirst,omitempty"`
	Chord        []string         `json:"chord,omitempty"`
	Direction    string           `json:"direction,omitempty"`
	Delta        int              `json:"delta,omitempty"`
	Amount       int              `json:"amount,omitempty"`
	Risky        bool             `json:"risky,omitempty"`
	WaitMs       int              `json:"waitMs,omitempty"`
	Note         string           `json:"note,omitempty"`
}

type desktopBackend interface {
	Permissions() (axTrusted bool, screenRecordingTrusted bool)
	DisplayBounds() (width float64, height float64)
	MouseLocation() (x float64, y float64)
	ListWindows(ctx context.Context) (WindowsListResult, error)
	ProbeApp(ctx context.Context, bundleID, appName string) (macAppWindowState, error)
	ActivateApp(ctx context.Context, bundleID, appName string) error
	ObserveUI(ctx context.Context, targetPID, maxElements, maxDepth int) (ObserveUIResult, error)
	Click(x, y float64, clickCount int, rightButton bool) error
	Drag(x1, y1, x2, y2 float64) error
	Scroll(x, y float64, moveFirst bool, dx, dy int) error
	TypeText(text string) error
	KeyChord(chord []string) error
	ReleaseModifiers()
	CaptureScreenJPEG(ctx context.Context, roi *NormalizedRect) (ObserveScreenResult, error)
}

type cachedSnapshot struct {
	id       string
	result   ObserveUIResult
	elements map[string]UIElement
}

type desktopEngineState struct {
	mu               sync.Mutex
	snapshots        []cachedSnapshot
	latestSnapshotID string
	snapshotSeq      uint64

	abortGen         uint64
	activeCancels    map[uint64]context.CancelFunc
	nextOpID         uint64
	hasLastSynthetic bool
	lastSyntheticPt  NormalizedPoint
	lastSyntheticAt  time.Time
}

func (r *localToolRunner) ensureDesktopBackend() desktopBackend {
	if r.desktop != nil {
		return r.desktop
	}
	b := newDefaultDesktopBackend()
	r.desktop = b
	return b
}

func (r *localToolRunner) ensureDesktopState() *desktopEngineState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.desktopState == nil {
		r.desktopState = &desktopEngineState{
			activeCancels: make(map[uint64]context.CancelFunc),
		}
	}
	return r.desktopState
}

func (r *localToolRunner) beginDesktopOp(parent context.Context) (context.Context, func(), uint64, uint64) {
	st := r.ensureDesktopState()
	opCtx, cancel := context.WithCancel(parent)
	st.mu.Lock()
	st.nextOpID++
	opID := st.nextOpID
	gen := st.abortGen
	st.activeCancels[opID] = cancel
	st.mu.Unlock()

	cleanup := func() {
		cancel()
		st.mu.Lock()
		delete(st.activeCancels, opID)
		st.mu.Unlock()
	}
	return opCtx, cleanup, gen, opID
}

func (r *localToolRunner) isDesktopAborted(startGen uint64) bool {
	st := r.ensureDesktopState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.abortGen != startGen
}

func (r *localToolRunner) recordSyntheticPoint(x, y float64) {
	st := r.ensureDesktopState()
	st.mu.Lock()
	st.hasLastSynthetic = true
	st.lastSyntheticPt = NormalizedPoint{X: x, Y: y}
	st.lastSyntheticAt = time.Now()
	st.mu.Unlock()
}

func (r *localToolRunner) clearSyntheticPoint() {
	st := r.ensureDesktopState()
	st.mu.Lock()
	st.hasLastSynthetic = false
	st.mu.Unlock()
}

func (r *localToolRunner) checkPhysicalTakeover(startGen uint64) (bool, string) {
	if r.isDesktopAborted(startGen) {
		r.ensureDesktopBackend().ReleaseModifiers()
		return true, "Desktop automation aborted."
	}
	st := r.ensureDesktopState()
	st.mu.Lock()
	hasLast := st.hasLastSynthetic
	lastPt := st.lastSyntheticPt
	lastAt := st.lastSyntheticAt
	st.mu.Unlock()

	if !hasLast || time.Since(lastAt) > takeoverFreshWindow {
		return false, ""
	}
	mx, my := r.ensureDesktopBackend().MouseLocation()
	dist := math.Hypot(mx-lastPt.X, my-lastPt.Y)
	if dist > takeoverThresholdPt {
		r.ensureDesktopBackend().ReleaseModifiers()
		r.clearSyntheticPoint()
		return true, fmt.Sprintf("User moved mouse manually (%.0fpt away from last target); desktop automation paused.", dist)
	}
	return false, ""
}

func (r *localToolRunner) cacheObserveSnapshot(res ObserveUIResult) ObserveUIResult {
	st := r.ensureDesktopState()
	st.mu.Lock()
	defer st.mu.Unlock()

	st.snapshotSeq++
	snapID := fmt.Sprintf("snap_%d", st.snapshotSeq)
	res.SnapshotID = snapID

	elemMap := make(map[string]UIElement, len(res.Elements))
	for _, el := range res.Elements {
		if el.Ref != "" {
			elemMap[el.Ref] = el
		}
	}

	st.snapshots = append(st.snapshots, cachedSnapshot{
		id:       snapID,
		result:   res,
		elements: elemMap,
	})
	if len(st.snapshots) > defaultSnapshotCacheLimit {
		st.snapshots = st.snapshots[len(st.snapshots)-defaultSnapshotCacheLimit:]
	}
	st.latestSnapshotID = snapID
	return res
}

func (r *localToolRunner) lookupCachedElement(snapshotID, ref string) (UIElement, ObserveUIResult, bool) {
	st := r.ensureDesktopState()
	st.mu.Lock()
	defer st.mu.Unlock()

	targetID := strings.TrimSpace(snapshotID)
	if targetID == "" {
		targetID = st.latestSnapshotID
	}
	for i := len(st.snapshots) - 1; i >= 0; i-- {
		if st.snapshots[i].id == targetID {
			el, ok := st.snapshots[i].elements[ref]
			return el, st.snapshots[i].result, ok
		}
	}
	return UIElement{}, ObserveUIResult{}, false
}

func computeUITreeHash(res ObserveUIResult) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%s|%d\n", res.FrontmostBundleID, res.WindowTitle, len(res.Elements))
	for _, el := range res.Elements {
		_, _ = fmt.Fprintf(h, "%s|%s|%s|%s|%.3f,%.3f,%.3f,%.3f\n",
			el.Role, el.Label, el.Value, el.Identifier,
			el.BoundsNorm.X, el.BoundsNorm.Y, el.BoundsNorm.W, el.BoundsNorm.H)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (r *localToolRunner) desktopListWindows(ctx context.Context) (string, error) {
	backend := r.ensureDesktopBackend()
	res, err := backend.ListWindows(ctx)
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	return string(b), nil
}

func (r *localToolRunner) desktopObserveUI(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		App                string `json:"app"`
		WaitForApp         string `json:"wait_for_app"`
		WaitTimeoutSeconds int    `json:"wait_timeout_seconds"`
		MaxElements        int    `json:"max_elements"`
		MaxDepth           int    `json:"max_depth"`
	}
	_ = json.Unmarshal(rawArgs, &p)

	opCtx, cleanup, startGen, _ := r.beginDesktopOp(ctx)
	defer cleanup()

	var waited *appWaitResult
	waitApp := firstNonEmpty(p.WaitForApp, p.App)
	if waitApp != "" {
		res, err := r.focusOrWaitApp(opCtx, waitApp, p.WaitTimeoutSeconds, false)
		if err != nil {
			return "", err
		}
		waited = &res
	}

	if r.isDesktopAborted(startGen) {
		return marshalJSONString(map[string]any{
			"ok":           false,
			"pausedByUser": true,
			"reason":       "Desktop observation aborted.",
		}), nil
	}

	maxElems := clampInt(p.MaxElements, 10, 250, defaultObserveMaxElements)
	maxDepth := clampInt(p.MaxDepth, 4, 40, defaultObserveMaxDepth)

	backend := r.ensureDesktopBackend()
	obs, err := backend.ObserveUI(opCtx, 0, maxElems, maxDepth)
	if err != nil {
		return "", err
	}
	if obs.TreeHash == "" {
		obs.TreeHash = computeUITreeHash(obs)
	}
	obs.WaitedApp = waited
	obs = r.cacheObserveSnapshot(obs)
	if obs.AccessibilityTrusted && obs.InteractiveCount <= 4 && obs.Note == "" {
		obs.Note = fmt.Sprintf("Only %d AX interactive elements found (app may still be finishing splash/hydration). If this app was just launched, call desktop_act(action=\"wait\", ms=3000) and then call desktop_observe_ui again before assuming canvas.", obs.InteractiveCount)
	}
	return marshalCompactJSONString(compactObserveUI(obs)), nil
}

func (r *localToolRunner) desktopObserveScreen(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		ROI *NormalizedRect `json:"roi"`
	}
	_ = json.Unmarshal(rawArgs, &p)

	backend := r.ensureDesktopBackend()
	res, err := backend.CaptureScreenJPEG(ctx, p.ROI)
	if err != nil {
		return "", err
	}
	return marshalJSONString(res), nil
}

func (r *localToolRunner) desktopAbort() (string, error) {
	st := r.ensureDesktopState()
	st.mu.Lock()
	st.abortGen++
	cancels := make([]context.CancelFunc, 0, len(st.activeCancels))
	for _, fn := range st.activeCancels {
		cancels = append(cancels, fn)
	}
	st.hasLastSynthetic = false
	st.mu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	r.ensureDesktopBackend().ReleaseModifiers()

	return marshalJSONString(map[string]any{
		"ok":      true,
		"aborted": true,
	}), nil
}

func (r *localToolRunner) focusOrWaitApp(ctx context.Context, appQuery string, timeoutSec int, launchIfNotRunning bool) (appWaitResult, error) {
	target, matched, _ := r.resolveNamedAppTarget(ctx, appQuery)
	probeFn := r.probeAppState
	if probeFn == nil {
		probeFn = r.ensureDesktopBackend().ProbeApp
	}
	before, _ := probeFn(ctx, target.BundleID, target.AppName)
	if !before.Running && launchIfNotRunning {
		if matched.Path != "" {
			_ = r.ensureDesktopBackend().ActivateApp(ctx, target.BundleID, target.AppName)
		} else {
			activateFn := r.activateApp
			if activateFn == nil {
				activateFn = r.ensureDesktopBackend().ActivateApp
			}
			_ = activateFn(ctx, target.BundleID, target.AppName)
		}
	} else if before.Running && !before.Frontmost {
		activateFn := r.activateApp
		if activateFn == nil {
			activateFn = r.ensureDesktopBackend().ActivateApp
		}
		_ = activateFn(ctx, firstNonEmpty(before.MatchedBundleID, target.BundleID), firstNonEmpty(before.MatchedName, target.AppName))
	}

	var timeout time.Duration
	if timeoutSec > 0 {
		timeout = time.Duration(clampInt(timeoutSec, 1, 45, 20)) * time.Second
	} else if !before.Running {
		timeout = defaultColdStartTimeout
	} else {
		timeout = defaultWarmSwitchTimeout
	}

	res := r.waitForMacAppReady(ctx, target, before, appWaitOptions{
		Timeout: timeout,
		Kind:    "app",
	})
	return res, nil
}

type desktopActArgs struct {
	Action             string   `json:"action"`
	Ref                string   `json:"ref"`
	SnapshotID         string   `json:"snapshot_id"`
	X                  *float64 `json:"x"`
	Y                  *float64 `json:"y"`
	ToRef              string   `json:"to_ref"`
	ToX                *float64 `json:"to_x"`
	ToY                *float64 `json:"to_y"`
	Text               string   `json:"text"`
	ClearFirst         bool     `json:"clear_first"`
	Chord              []string `json:"chord"`
	Direction          string   `json:"direction"`
	Amount             int      `json:"amount"`
	Ticks              int      `json:"ticks"`
	DX                 int      `json:"dx"`
	DY                 int      `json:"dy"`
	App                string   `json:"app"`
	WaitMs             int      `json:"wait_ms"`
	WaitTimeoutSeconds int      `json:"wait_timeout_seconds"`
}

func (r *localToolRunner) desktopAct(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p desktopActArgs
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return "", fmt.Errorf("invalid desktop_act arguments: %w", err)
	}
	action := strings.ToLower(strings.TrimSpace(p.Action))
	if action == "" {
		return "", errors.New("action is required")
	}

	opCtx, cleanup, startGen, _ := r.beginDesktopOp(ctx)
	defer cleanup()

	res, err := r.executeDesktopAct(opCtx, startGen, p, nil)
	if err != nil {
		return "", err
	}
	return marshalJSONString(res), nil
}

func (r *localToolRunner) executeDesktopAct(ctx context.Context, startGen uint64, p desktopActArgs, overrideEl *UIElement) (map[string]any, error) {
	action := strings.ToLower(strings.TrimSpace(p.Action))
	backend := r.ensureDesktopBackend()
	defer backend.ReleaseModifiers()

	if paused, reason := r.checkPhysicalTakeover(startGen); paused {
		return map[string]any{
			"ok":           false,
			"action":       action,
			"pausedByUser": true,
			"reason":       reason,
		}, nil
	}

	sw, sh := backend.DisplayBounds()

	var (
		hasPoint         bool
		targetPt         NormalizedPoint
		targetBoundsNorm *NormalizedRect
		targetLabel      string
		targetLocator    *SemanticLocator
	)

	if overrideEl != nil {
		hasPoint = true
		targetPt = logicalCenterFromElement(*overrideEl, sw, sh)
		bn := overrideEl.BoundsNorm
		targetBoundsNorm = &bn
		targetLabel = overrideEl.Label
		loc := overrideEl.Locator
		targetLocator = &loc
	} else if strings.TrimSpace(p.Ref) != "" {
		el, _, ok := r.lookupCachedElement(p.SnapshotID, strings.TrimSpace(p.Ref))
		if !ok {
			return nil, fmt.Errorf("element ref %q not found in snapshot cache; call desktop_observe_ui first", p.Ref)
		}
		hasPoint = true
		targetPt = logicalCenterFromElement(el, sw, sh)
		bn := el.BoundsNorm
		targetBoundsNorm = &bn
		targetLabel = el.Label
		loc := el.Locator
		targetLocator = &loc
	} else if p.X != nil && p.Y != nil {
		nx := clampFloat(*p.X, 0, 1)
		ny := clampFloat(*p.Y, 0, 1)
		hasPoint = true
		targetPt = NormalizedPoint{X: nx * sw, Y: ny * sh}
		targetBoundsNorm = &NormalizedRect{X: clampFloat(nx-0.015, 0, 1), Y: clampFloat(ny-0.015, 0, 1), W: 0.03, H: 0.03}
	}

	beforeObs, _ := backend.ObserveUI(ctx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
	if beforeObs.TreeHash == "" {
		beforeObs.TreeHash = computeUITreeHash(beforeObs)
	}

	switch action {
	case "focus_window":
		appName := strings.TrimSpace(p.App)
		if appName == "" {
			return nil, errors.New("app is required for focus_window")
		}
		waitRes, err := r.focusOrWaitApp(ctx, appName, p.WaitTimeoutSeconds, true)
		if err != nil {
			return nil, err
		}
		if r.isDesktopAborted(startGen) || ctx.Err() != nil {
			return map[string]any{
				"ok":           false,
				"action":       action,
				"pausedByUser": true,
				"reason":       "Desktop focus_window cancelled.",
			}, nil
		}
		afterObs, _ := backend.ObserveUI(ctx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
		if afterObs.TreeHash == "" {
			afterObs.TreeHash = computeUITreeHash(afterObs)
		}
		afterObs = r.cacheObserveSnapshot(afterObs)
		changed := afterObs.TreeHash != beforeObs.TreeHash || afterObs.FrontmostBundleID != beforeObs.FrontmostBundleID
		return map[string]any{
			"ok":            waitRes.Ready,
			"action":        action,
			"screenChanged": changed,
			"pausedByUser":  false,
			"targetLabel":   firstNonEmpty(waitRes.AppName, appName),
			"locator": SemanticLocator{
				AppBundleID: firstNonEmpty(waitRes.BundleID, afterObs.FrontmostBundleID),
			},
			"waitedApp": waitRes,
			"deltaUI": map[string]any{
				"frontmostApp":      afterObs.FrontmostApp,
				"frontmostBundleId": afterObs.FrontmostBundleID,
				"screenLocked":      afterObs.ScreenLocked,
				"windowTitle":       afterObs.WindowTitle,
				"beforeCount":       len(beforeObs.Elements),
				"afterCount":        len(afterObs.Elements),
				"elementCountDelta": len(afterObs.Elements) - len(beforeObs.Elements),
				"snapshotId":        afterObs.SnapshotID,
			},
		}, nil

	case "wait":
		ms := clampInt(p.WaitMs, 50, 10000, 500)
		if err := sleepWithContext(ctx, time.Duration(ms)*time.Millisecond); err != nil {
			return map[string]any{
				"ok":           false,
				"action":       action,
				"pausedByUser": true,
				"reason":       "Wait interrupted.",
			}, nil
		}
		if paused, reason := r.checkPhysicalTakeover(startGen); paused {
			return map[string]any{"ok": false, "action": action, "pausedByUser": true, "reason": reason}, nil
		}
		afterObs, _ := backend.ObserveUI(ctx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
		if afterObs.TreeHash == "" {
			afterObs.TreeHash = computeUITreeHash(afterObs)
		}
		afterObs = r.cacheObserveSnapshot(afterObs)
		return map[string]any{
			"ok":            true,
			"action":        action,
			"screenChanged": afterObs.TreeHash != beforeObs.TreeHash,
			"pausedByUser":  false,
			"deltaUI": map[string]any{
				"frontmostApp":      afterObs.FrontmostApp,
				"screenLocked":      afterObs.ScreenLocked,
				"windowTitle":       afterObs.WindowTitle,
				"beforeCount":       len(beforeObs.Elements),
				"afterCount":        len(afterObs.Elements),
				"elementCountDelta": len(afterObs.Elements) - len(beforeObs.Elements),
				"snapshotId":        afterObs.SnapshotID,
			},
		}, nil

	case "click", "double_click", "right_click":
		if !hasPoint {
			return nil, fmt.Errorf("%s requires ref or normalized (x, y)", action)
		}
		r.recordSyntheticPoint(targetPt.X, targetPt.Y)
		clicks := 1
		rightBtn := false
		if action == "double_click" {
			clicks = 2
		} else if action == "right_click" {
			rightBtn = true
		}
		if err := backend.Click(targetPt.X, targetPt.Y, clicks, rightBtn); err != nil {
			return nil, err
		}

	case "type":
		if hasPoint {
			r.recordSyntheticPoint(targetPt.X, targetPt.Y)
			if err := backend.Click(targetPt.X, targetPt.Y, 1, false); err != nil {
				return nil, err
			}
			_ = sleepWithContext(ctx, 80*time.Millisecond)
		}
		if paused, reason := r.checkPhysicalTakeover(startGen); paused {
			return map[string]any{"ok": false, "action": action, "pausedByUser": true, "reason": reason}, nil
		}
		if p.ClearFirst {
			if err := backend.KeyChord(selectAllChord()); err != nil {
				return nil, err
			}
			_ = sleepWithContext(ctx, 40*time.Millisecond)
			if err := backend.KeyChord([]string{"Backspace"}); err != nil {
				return nil, err
			}
			_ = sleepWithContext(ctx, 40*time.Millisecond)
		}
		if err := backend.TypeText(p.Text); err != nil {
			return nil, err
		}

	case "key":
		if len(p.Chord) == 0 {
			return nil, errors.New("chord is required for key action")
		}
		if err := backend.KeyChord(p.Chord); err != nil {
			return nil, err
		}

	case "scroll":
		dx, dy := p.DX, p.DY
		amt := p.Amount
		if amt == 0 {
			amt = p.Ticks
		}
		if amt == 0 {
			amt = 5
		}
		if amt < 0 {
			amt = -amt
		}
		if dx == 0 && dy == 0 {
			switch strings.ToLower(strings.TrimSpace(p.Direction)) {
			case "up":
				dy = amt
			case "down", "":
				dy = -amt
			case "left":
				dx = amt
			case "right":
				dx = -amt
			}
		}
		if hasPoint {
			r.recordSyntheticPoint(targetPt.X, targetPt.Y)
		}
		if err := backend.Scroll(targetPt.X, targetPt.Y, hasPoint, dx, dy); err != nil {
			return nil, err
		}

	case "drag":
		if !hasPoint {
			return nil, errors.New("drag requires start ref or (x, y)")
		}
		var endPt NormalizedPoint
		if strings.TrimSpace(p.ToRef) != "" {
			el2, _, ok := r.lookupCachedElement(p.SnapshotID, strings.TrimSpace(p.ToRef))
			if !ok {
				return nil, fmt.Errorf("to_ref %q not found in snapshot cache", p.ToRef)
			}
			endPt = logicalCenterFromElement(el2, sw, sh)
		} else if p.ToX != nil && p.ToY != nil {
			endPt = NormalizedPoint{X: clampFloat(*p.ToX, 0, 1) * sw, Y: clampFloat(*p.ToY, 0, 1) * sh}
		} else {
			return nil, errors.New("drag requires to_ref or (to_x, to_y)")
		}
		r.recordSyntheticPoint(endPt.X, endPt.Y)
		if err := backend.Drag(targetPt.X, targetPt.Y, endPt.X, endPt.Y); err != nil {
			return nil, err
		}

	default:
		return nil, fmt.Errorf("unsupported desktop_act action %q", action)
	}

	settle := r.actSettleDelay
	if settle <= 0 {
		settle = defaultActSettleDelay
	}
	if err := sleepWithContext(ctx, settle); err != nil {
		return map[string]any{
			"ok":           false,
			"action":       action,
			"pausedByUser": true,
			"reason":       "Action interrupted.",
		}, nil
	}
	if paused, reason := r.checkPhysicalTakeover(startGen); paused {
		return map[string]any{
			"ok":               false,
			"action":           action,
			"pausedByUser":     true,
			"reason":           reason,
			"targetBoundsNorm": targetBoundsNorm,
			"targetLabel":      targetLabel,
			"locator":          targetLocator,
		}, nil
	}

	afterObs, _ := backend.ObserveUI(ctx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
	if afterObs.TreeHash == "" {
		afterObs.TreeHash = computeUITreeHash(afterObs)
	}
	afterObs = r.cacheObserveSnapshot(afterObs)

	changed := afterObs.TreeHash != beforeObs.TreeHash ||
		afterObs.FrontmostBundleID != beforeObs.FrontmostBundleID ||
		afterObs.WindowTitle != beforeObs.WindowTitle

	var targetValueAfter string
	if targetLocator != nil {
		if matched, _, err := MatchSemanticLocator(afterObs.Elements, *targetLocator, nil); err == nil {
			targetValueAfter = matched.Value
		}
	}

	deltaUI := map[string]any{
		"frontmostApp":      afterObs.FrontmostApp,
		"frontmostBundleId": afterObs.FrontmostBundleID,
		"screenLocked":      afterObs.ScreenLocked,
		"windowTitle":       afterObs.WindowTitle,
		"beforeCount":       len(beforeObs.Elements),
		"afterCount":        len(afterObs.Elements),
		"elementCountDelta": len(afterObs.Elements) - len(beforeObs.Elements),
		"snapshotId":        afterObs.SnapshotID,
	}
	if targetValueAfter != "" {
		deltaUI["targetValueAfter"] = targetValueAfter
	}

	out := map[string]any{
		"ok":            true,
		"action":        action,
		"screenChanged": changed,
		"pausedByUser":  false,
		"deltaUI":       deltaUI,
	}
	if len(afterObs.Elements) >= 5 && (action == "wait" || len(beforeObs.Elements) < 5 || (p.Ref == "" && (action == "click" || action == "double_click" || action == "right_click"))) {
		out["hint"] = fmt.Sprintf("AX UI tree is now ready with %d interactive elements (snapshotId=%s). Call desktop_observe_ui next to inspect element labels and use exact ref IDs (e1, e2...) instead of guessing x/y coordinates or taking screenshots.", len(afterObs.Elements), afterObs.SnapshotID)
	}
	if targetBoundsNorm != nil {
		out["targetBoundsNorm"] = targetBoundsNorm
	}
	if targetLabel != "" {
		out["targetLabel"] = targetLabel
	}
	if targetLocator != nil {
		out["locator"] = targetLocator
	}
	return out, nil
}

func logicalCenterFromElement(el UIElement, sw, sh float64) NormalizedPoint {
	if el.CenterPt.X > 0 || el.CenterPt.Y > 0 {
		return el.CenterPt
	}
	cx := (el.BoundsNorm.X + el.BoundsNorm.W/2.0) * sw
	cy := (el.BoundsNorm.Y + el.BoundsNorm.H/2.0) * sh
	return NormalizedPoint{X: cx, Y: cy}
}

func clampFloat(v, minVal, maxVal float64) float64 {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func marshalJSONString(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func marshalCompactJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type compactUIElement struct {
	Ref         string         `json:"ref"`
	Role        string         `json:"role"`
	Subrole     string         `json:"subrole,omitempty"`
	Identifier  string         `json:"identifier,omitempty"`
	Label       string         `json:"label,omitempty"`
	Value       string         `json:"value,omitempty"`
	Placeholder string         `json:"placeholder,omitempty"`
	Enabled     bool           `json:"enabled"`
	Focused     bool           `json:"focused,omitempty"`
	BoundsNorm  NormalizedRect `json:"boundsNorm"`
}

type compactObserveUIResult struct {
	OK                   bool               `json:"ok"`
	SnapshotID           string             `json:"snapshotId"`
	FrontmostApp         string             `json:"frontmostApp"`
	FrontmostBundleID    string             `json:"frontmostBundleId"`
	FrontmostPID         int                `json:"frontmostPid"`
	WindowTitle          string             `json:"windowTitle,omitempty"`
	WindowBounds         PixelRect          `json:"windowBounds"`
	WindowBoundsNorm     NormalizedRect     `json:"windowBoundsNorm"`
	ScreenWidth          float64            `json:"screenWidth"`
	ScreenHeight         float64            `json:"screenHeight"`
	AccessibilityTrusted bool               `json:"accessibilityTrusted"`
	InteractiveCount     int                `json:"interactiveCount"`
	CanvasLikely         bool               `json:"canvasLikely"`
	HasProgressIndicator bool               `json:"hasProgressIndicator,omitempty"`
	TreeHash             string             `json:"treeHash"`
	Elements             []compactUIElement `json:"elements"`
	WaitedApp            *appWaitResult     `json:"waitedApp,omitempty"`
	Note                 string             `json:"note,omitempty"`
}

func compactObserveUI(obs ObserveUIResult) compactObserveUIResult {
	elems := make([]compactUIElement, 0, len(obs.Elements))
	for _, el := range obs.Elements {
		elems = append(elems, compactUIElement{
			Ref:         el.Ref,
			Role:        el.Role,
			Subrole:     el.Subrole,
			Identifier:  el.Identifier,
			Label:       el.Label,
			Value:       el.Value,
			Placeholder: el.Placeholder,
			Enabled:     el.Enabled,
			Focused:     el.Focused,
			BoundsNorm:  el.BoundsNorm,
		})
	}
	return compactObserveUIResult{
		OK:                   obs.OK,
		SnapshotID:           obs.SnapshotID,
		FrontmostApp:         obs.FrontmostApp,
		FrontmostBundleID:    obs.FrontmostBundleID,
		FrontmostPID:         obs.FrontmostPID,
		WindowTitle:          obs.WindowTitle,
		WindowBounds:         obs.WindowBounds,
		WindowBoundsNorm:     obs.WindowBoundsNorm,
		ScreenWidth:          obs.ScreenWidth,
		ScreenHeight:         obs.ScreenHeight,
		AccessibilityTrusted: obs.AccessibilityTrusted,
		InteractiveCount:     obs.InteractiveCount,
		CanvasLikely:         obs.CanvasLikely,
		HasProgressIndicator: obs.HasProgressIndicator,
		TreeHash:             obs.TreeHash,
		Elements:             elems,
		WaitedApp:            obs.WaitedApp,
		Note:                 obs.Note,
	}
}

var templatePlaceholderRe = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.-]+)\s*\}\}`)

func substituteTemplateParams(raw string, params map[string]string) (string, error) {
	if !strings.Contains(raw, "{{") {
		return raw, nil
	}
	var missing []string
	out := templatePlaceholderRe.ReplaceAllStringFunc(raw, func(match string) string {
		sub := templatePlaceholderRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		key := sub[1]
		if val, ok := params[key]; ok {
			return val
		}
		// Case-insensitive fallback lookup
		for k, v := range params {
			if strings.EqualFold(k, key) {
				return v
			}
		}
		missing = append(missing, key)
		return match
	})
	if len(missing) > 0 {
		return out, fmt.Errorf("missing flow parameter(s): %s", strings.Join(missing, ", "))
	}
	return out, nil
}

func selectAllChord() []string {
	if runtime.GOOS == "windows" {
		return []string{"Control", "a"}
	}
	return []string{"Command", "a"}
}

// MatchSemanticLocator resolves a semantic AX/UIA locator against live UI elements using weighted scoring.
func MatchSemanticLocator(elements []UIElement, locator SemanticLocator, params map[string]string) (UIElement, int, error) {
	if len(elements) == 0 {
		return UIElement{}, 0, errors.New("no UI elements available to match locator")
	}

	resolved := locator
	var err error
	if resolved.Label != "" {
		if resolved.Label, err = substituteTemplateParams(resolved.Label, params); err != nil {
			return UIElement{}, 0, err
		}
	}
	if resolved.TextContains != "" {
		if resolved.TextContains, err = substituteTemplateParams(resolved.TextContains, params); err != nil {
			return UIElement{}, 0, err
		}
	}
	if resolved.Placeholder != "" {
		if resolved.Placeholder, err = substituteTemplateParams(resolved.Placeholder, params); err != nil {
			return UIElement{}, 0, err
		}
	}

	wantBundle := strings.ToLower(strings.TrimSpace(resolved.AppBundleID))
	wantRole := strings.TrimSpace(resolved.Role)
	wantSubrole := strings.TrimSpace(resolved.Subrole)
	wantID := strings.TrimSpace(resolved.Identifier)
	wantLabel := strings.ToLower(strings.TrimSpace(resolved.Label))
	wantPlaceholder := strings.ToLower(strings.TrimSpace(resolved.Placeholder))
	wantContains := strings.ToLower(strings.TrimSpace(resolved.TextContains))
	hasTextOrIDSpec := wantID != "" || wantLabel != "" || wantPlaceholder != "" || wantContains != ""

	type scoredCandidate struct {
		el    UIElement
		score int
	}
	var best scoredCandidate
	var second scoredCandidate

	for _, el := range elements {
		if wantBundle != "" && el.Locator.AppBundleID != "" && !strings.EqualFold(el.Locator.AppBundleID, wantBundle) {
			continue
		}

		score := 0
		matchedTextOrID := false

		if wantID != "" && el.Identifier != "" && strings.EqualFold(el.Identifier, wantID) {
			score += 50
			matchedTextOrID = true
		}

		elLabel := strings.ToLower(strings.TrimSpace(el.Label))
		elPlaceholder := strings.ToLower(strings.TrimSpace(el.Placeholder))
		elValue := strings.ToLower(strings.TrimSpace(el.Value))

		if wantLabel != "" {
			if elLabel == wantLabel || elPlaceholder == wantLabel || ((el.Role == "AXStaticText" || el.Role == "StaticText") && elValue == wantLabel) {
				score += 35
				matchedTextOrID = true
			}
		} else if wantPlaceholder != "" {
			if elPlaceholder == wantPlaceholder || elLabel == wantPlaceholder {
				score += 35
				matchedTextOrID = true
			}
		}

		if wantContains != "" {
			if (elLabel != "" && strings.Contains(elLabel, wantContains)) ||
				(elValue != "" && strings.Contains(elValue, wantContains)) ||
				(elPlaceholder != "" && strings.Contains(elPlaceholder, wantContains)) {
				score += 25
				matchedTextOrID = true
			}
		}

		if hasTextOrIDSpec && !matchedTextOrID {
			continue
		}

		if wantRole != "" && strings.EqualFold(el.Role, wantRole) {
			score += 15
		}
		if wantSubrole != "" && strings.EqualFold(el.Subrole, wantSubrole) {
			score += 10
		}
		if resolved.ZoneHint != nil {
			cx := el.BoundsNorm.X + el.BoundsNorm.W/2.0
			cy := el.BoundsNorm.Y + el.BoundsNorm.H/2.0
			dist := math.Hypot(cx-resolved.ZoneHint.X, cy-resolved.ZoneHint.Y)
			if dist <= 0.15 {
				score += 10
			} else if dist <= 0.28 {
				score += 5
			}
		}

		if score > best.score {
			second = best
			best = scoredCandidate{el: el, score: score}
		} else if score > second.score {
			second = scoredCandidate{el: el, score: score}
		}
	}

	const minMatchScore = 35
	if best.score < minMatchScore {
		return UIElement{}, best.score, fmt.Errorf("no UI element matched locator (bestScore=%d, label=%q, textContains=%q, role=%q)",
			best.score, resolved.Label, resolved.TextContains, resolved.Role)
	}
	if second.score >= minMatchScore && best.score-second.score < 5 {
		return UIElement{}, best.score, fmt.Errorf("ambiguous locator match: %q (%s) and %q (%s) tied at score %d",
			best.el.Label, best.el.Ref, second.el.Label, second.el.Ref, best.score)
	}
	return best.el, best.score, nil
}

func resolveFlowStepParams(step FlowStep, params map[string]string) (FlowStep, error) {
	out := step
	var err error
	if out.App != "" {
		if out.App, err = substituteTemplateParams(out.App, params); err != nil {
			return out, err
		}
	}
	if out.TextTemplate != "" {
		if out.TextTemplate, err = substituteTemplateParams(out.TextTemplate, params); err != nil {
			return out, err
		}
	}
	if out.Text != "" {
		if out.Text, err = substituteTemplateParams(out.Text, params); err != nil {
			return out, err
		}
	}
	if out.Locator != nil {
		loc := *out.Locator
		if loc.Label != "" {
			if loc.Label, err = substituteTemplateParams(loc.Label, params); err != nil {
				return out, err
			}
		}
		if loc.TextContains != "" {
			if loc.TextContains, err = substituteTemplateParams(loc.TextContains, params); err != nil {
				return out, err
			}
		}
		if loc.Placeholder != "" {
			if loc.Placeholder, err = substituteTemplateParams(loc.Placeholder, params); err != nil {
				return out, err
			}
		}
		out.Locator = &loc
	}
	return out, nil
}

func describePendingFlowStep(step FlowStep) string {
	action := strings.ToLower(strings.TrimSpace(step.Action))
	if step.Note != "" {
		return step.Note
	}
	switch action {
	case "key":
		return fmt.Sprintf("Press key chord %s", strings.Join(step.Chord, "+"))
	case "type":
		txt := firstNonEmpty(step.TextTemplate, step.Text)
		if len(txt) > 60 {
			txt = txt[:60] + "..."
		}
		return fmt.Sprintf("Type %q", txt)
	default:
		if step.Locator != nil {
			lbl := firstNonEmpty(step.Locator.Label, step.Locator.TextContains, step.Locator.Identifier, step.Locator.Role)
			if lbl != "" {
				return fmt.Sprintf("%s on %q", action, lbl)
			}
		}
		if step.App != "" {
			return fmt.Sprintf("%s (%s)", action, step.App)
		}
		return action
	}
}

func (r *localToolRunner) desktopRunFlow(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var args struct {
		FlowID       string            `json:"flow_id"`
		App          string            `json:"app"`
		Steps        []FlowStep        `json:"steps"`
		Params       map[string]string `json:"params"`
		ApproveRisky bool              `json:"approve_risky"`
		StartIndex   int               `json:"start_index"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", fmt.Errorf("invalid desktop_run_flow arguments: %w", err)
	}
	if len(args.Steps) == 0 {
		return "", errors.New("steps is required and must be non-empty")
	}
	if args.StartIndex < 0 || args.StartIndex >= len(args.Steps) {
		return "", fmt.Errorf("start_index %d out of bounds for %d steps", args.StartIndex, len(args.Steps))
	}

	opCtx, cleanup, startGen, _ := r.beginDesktopOp(ctx)
	defer cleanup()
	r.clearSyntheticPoint()

	backend := r.ensureDesktopBackend()
	defer backend.ReleaseModifiers()

	justColdStarted := false
	completed := args.StartIndex
	approveRisky := args.ApproveRisky

	for i := args.StartIndex; i < len(args.Steps); i++ {
		if r.isDesktopAborted(startGen) || opCtx.Err() != nil {
			return marshalJSONString(map[string]any{
				"ok":             false,
				"status":         "paused_by_user",
				"pausedByUser":   true,
				"completedSteps": completed,
				"reason":         "Flow aborted or cancelled.",
			}), nil
		}
		if paused, reason := r.checkPhysicalTakeover(startGen); paused {
			return marshalJSONString(map[string]any{
				"ok":             false,
				"status":         "paused_by_user",
				"pausedByUser":   true,
				"completedSteps": completed,
				"reason":         reason,
			}), nil
		}

		step, err := resolveFlowStepParams(args.Steps[i], args.Params)
		if err != nil {
			curUI, _ := backend.ObserveUI(opCtx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
			return marshalCompactJSONString(map[string]any{
				"ok":              false,
				"status":          "needs_heal",
				"completedSteps":  completed,
				"failedStepIndex": i,
				"reason":          err.Error(),
				"currentUI":       compactObserveUI(curUI),
			}), nil
		}

		if step.Risky {
			if !approveRisky {
				var targetBounds *NormalizedRect
				var targetLabel string
				if step.Locator != nil {
					obs, _ := backend.ObserveUI(opCtx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
					if el, _, merr := MatchSemanticLocator(obs.Elements, *step.Locator, args.Params); merr == nil {
						bn := el.BoundsNorm
						targetBounds = &bn
						targetLabel = el.Label
					} else {
						targetLabel = firstNonEmpty(step.Locator.Label, step.Locator.TextContains)
					}
				} else if step.X != nil && step.Y != nil {
					nx := clampFloat(*step.X, 0, 1)
					ny := clampFloat(*step.Y, 0, 1)
					targetBounds = &NormalizedRect{X: clampFloat(nx-0.02, 0, 1), Y: clampFloat(ny-0.02, 0, 1), W: 0.04, H: 0.04}
				}
				return marshalJSONString(map[string]any{
					"ok":                 true,
					"status":             "confirm_risky",
					"completedSteps":     completed,
					"pendingStepIndex":   i,
					"pendingStepSummary": describePendingFlowStep(step),
					"targetBoundsNorm":   targetBounds,
					"targetLabel":        targetLabel,
				}), nil
			}
			// Consume single-step risky approval so subsequent risky steps require fresh confirmation.
			approveRisky = false
		}

		action := strings.ToLower(strings.TrimSpace(step.Action))
		switch action {
		case "open_app", "focus_window":
			appTarget := firstNonEmpty(step.App, args.App)
			if appTarget == "" {
				curUI, _ := backend.ObserveUI(opCtx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
				return marshalCompactJSONString(map[string]any{
					"ok":              false,
					"status":          "needs_heal",
					"completedSteps":  completed,
					"failedStepIndex": i,
					"reason":          "app name is required for open_app/focus_window step",
					"currentUI":       compactObserveUI(curUI),
				}), nil
			}
			resolvedTarget, _, _ := r.resolveNamedAppTarget(opCtx, appTarget)
			probeFn := r.probeAppState
			if probeFn == nil {
				probeFn = backend.ProbeApp
			}
			before, _ := probeFn(opCtx, resolvedTarget.BundleID, resolvedTarget.AppName)
			waitRes, werr := r.focusOrWaitApp(opCtx, appTarget, 0, true)
			if werr != nil || !waitRes.Ready {
				curUI, _ := backend.ObserveUI(opCtx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
				reason := waitRes.Note
				if werr != nil {
					reason = werr.Error()
				}
				if reason == "" {
					reason = fmt.Sprintf("app %q did not become ready", appTarget)
				}
				return marshalCompactJSONString(map[string]any{
					"ok":              false,
					"status":          "needs_heal",
					"completedSteps":  completed,
					"failedStepIndex": i,
					"reason":          reason,
					"currentUI":       compactObserveUI(curUI),
				}), nil
			}
			if !before.Running {
				justColdStarted = true
			}

		case "wait":
			ms := clampInt(step.WaitMs, 50, 10000, 500)
			if err := sleepWithContext(opCtx, time.Duration(ms)*time.Millisecond); err != nil {
				return marshalJSONString(map[string]any{
					"ok":             false,
					"status":         "paused_by_user",
					"pausedByUser":   true,
					"completedSteps": completed,
					"reason":         "Wait interrupted.",
				}), nil
			}

		default:
			var matchedEl *UIElement
			if step.Locator != nil {
				waitBudget := r.flowWarmTimeout
				if waitBudget <= 0 {
					waitBudget = defaultFlowWarmLocator
				}
				if justColdStarted {
					coldBudget := r.flowColdTimeout
					if coldBudget <= 0 {
						coldBudget = defaultFlowColdLocator
					}
					waitBudget = coldBudget
				}
				el, lastObs, merr := r.pollForLocator(opCtx, startGen, *step.Locator, args.Params, waitBudget)
				if merr != nil {
					if r.isDesktopAborted(startGen) || opCtx.Err() != nil {
						return marshalJSONString(map[string]any{
							"ok":             false,
							"status":         "paused_by_user",
							"pausedByUser":   true,
							"completedSteps": completed,
							"reason":         "Flow aborted while waiting for UI element.",
						}), nil
					}
					return marshalCompactJSONString(map[string]any{
						"ok":              false,
						"status":          "needs_heal",
						"completedSteps":  completed,
						"failedStepIndex": i,
						"reason":          merr.Error(),
						"currentUI":       compactObserveUI(lastObs),
					}), nil
				}
				matchedEl = &el
				justColdStarted = false
			}

			amt := step.Amount
			if amt == 0 {
				amt = step.Delta
			}
			actArgs := desktopActArgs{
				Action:     action,
				X:          step.X,
				Y:          step.Y,
				ToX:        step.ToX,
				ToY:        step.ToY,
				Text:       firstNonEmpty(step.TextTemplate, step.Text),
				ClearFirst: step.ClearFirst,
				Chord:      step.Chord,
				Direction:  step.Direction,
				Amount:     amt,
				WaitMs:     step.WaitMs,
			}
			actRes, actErr := r.executeDesktopAct(opCtx, startGen, actArgs, matchedEl)
			if actErr != nil {
				curUI, _ := backend.ObserveUI(opCtx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
				return marshalCompactJSONString(map[string]any{
					"ok":              false,
					"status":          "needs_heal",
					"completedSteps":  completed,
					"failedStepIndex": i,
					"reason":          actErr.Error(),
					"currentUI":       compactObserveUI(curUI),
				}), nil
			}
			if paused, _ := actRes["pausedByUser"].(bool); paused {
				return marshalJSONString(map[string]any{
					"ok":             false,
					"status":         "paused_by_user",
					"pausedByUser":   true,
					"completedSteps": completed,
					"reason":         actRes["reason"],
				}), nil
			}
			if step.WaitMs > 0 {
				if err := sleepWithContext(opCtx, time.Duration(clampInt(step.WaitMs, 10, 10000, 200))*time.Millisecond); err != nil {
					return marshalJSONString(map[string]any{
						"ok":             false,
						"status":         "paused_by_user",
						"pausedByUser":   true,
						"completedSteps": completed,
						"reason":         "Flow interrupted during post-step wait.",
					}), nil
				}
			}
		}

		completed = i + 1
	}

	return marshalJSONString(map[string]any{
		"ok":             true,
		"status":         "completed",
		"flowId":         args.FlowID,
		"completedSteps": completed,
		"totalSteps":     len(args.Steps),
	}), nil
}

func (r *localToolRunner) pollForLocator(ctx context.Context, startGen uint64, loc SemanticLocator, params map[string]string, budget time.Duration) (UIElement, ObserveUIResult, error) {
	backend := r.ensureDesktopBackend()
	pollEvery := r.pollInterval
	if pollEvery <= 0 {
		pollEvery = 250 * time.Millisecond
	}
	deadline := time.Now().Add(budget)
	var lastObs ObserveUIResult
	var lastErr error

	for {
		if r.isDesktopAborted(startGen) || ctx.Err() != nil {
			return UIElement{}, lastObs, errors.New("aborted")
		}
		obs, err := backend.ObserveUI(ctx, 0, defaultObserveMaxElements, defaultObserveMaxDepth)
		if err == nil {
			if obs.TreeHash == "" {
				obs.TreeHash = computeUITreeHash(obs)
			}
			obs = r.cacheObserveSnapshot(obs)
			lastObs = obs
			el, _, merr := MatchSemanticLocator(obs.Elements, loc, params)
			if merr == nil {
				return el, lastObs, nil
			}
			lastErr = merr
		} else {
			lastErr = err
		}

		now := time.Now()
		if !now.Before(deadline) {
			break
		}
		step := pollEvery
		if rem := deadline.Sub(now); rem < step {
			step = rem
		}
		if err := sleepWithContext(ctx, step); err != nil {
			return UIElement{}, lastObs, err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("locator timed out")
	}
	return UIElement{}, lastObs, lastErr
}
