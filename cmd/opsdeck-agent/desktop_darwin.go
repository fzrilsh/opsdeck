//go:build darwin

package main

/*
#cgo darwin CFLAGS: -fobjc-arc
#cgo darwin LDFLAGS: -framework ApplicationServices -framework CoreGraphics -framework Cocoa

#include <stdint.h>
#include <stdlib.h>

int opsdeck_ax_is_trusted(void);
int opsdeck_screen_recording_trusted(void);
void opsdeck_display_bounds(double *w, double *h);
void opsdeck_mouse_location(double *x, double *y);
int opsdeck_activate_app(const char *bundleId, const char *appName);
char *opsdeck_list_windows_json(void);
char *opsdeck_probe_app_json(const char *bundleId, const char *appName);
char *opsdeck_observe_ui_json(int targetPid, int maxElements, int maxDepth);
void opsdeck_mouse_click(double x, double y, int clickCount, int rightButton);
void opsdeck_mouse_drag(double x1, double y1, double x2, double y2);
void opsdeck_scroll(double x, double y, int moveFirst, int dx, int dy);
void opsdeck_key_chord(int keycode, uint64_t flags);
void opsdeck_release_modifiers(void);
void opsdeck_type_utf16(const uint16_t *units, int len);
*/
import "C"

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"
)

func desktopPermissionStatus() (axTrusted bool, screenRecordingTrusted bool) {
	return C.opsdeck_ax_is_trusted() != 0, C.opsdeck_screen_recording_trusted() != 0
}

type darwinDesktopBackend struct{}

func newDefaultDesktopBackend() desktopBackend {
	return &darwinDesktopBackend{}
}

func (b *darwinDesktopBackend) Permissions() (bool, bool) {
	return desktopPermissionStatus()
}

func (b *darwinDesktopBackend) DisplayBounds() (float64, float64) {
	var w, h C.double
	C.opsdeck_display_bounds(&w, &h)
	sw, sh := float64(w), float64(h)
	if sw <= 0 {
		sw = 1440
	}
	if sh <= 0 {
		sh = 900
	}
	return sw, sh
}

func (b *darwinDesktopBackend) MouseLocation() (float64, float64) {
	var x, y C.double
	C.opsdeck_mouse_location(&x, &y)
	return float64(x), float64(y)
}

func (b *darwinDesktopBackend) ListWindows(ctx context.Context) (WindowsListResult, error) {
	start := time.Now()
	cStr := C.opsdeck_list_windows_json()
	defer C.free(unsafe.Pointer(cStr))
	raw := C.GoString(cStr)

	var res WindowsListResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return WindowsListResult{}, fmt.Errorf("failed to parse windows list: %w", err)
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

func (b *darwinDesktopBackend) ProbeApp(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
	cBid := C.CString(bundleID)
	cName := C.CString(appName)
	defer C.free(unsafe.Pointer(cBid))
	defer C.free(unsafe.Pointer(cName))

	cStr := C.opsdeck_probe_app_json(cBid, cName)
	defer C.free(unsafe.Pointer(cStr))
	raw := C.GoString(cStr)

	var st macAppWindowState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return macAppWindowState{}, fmt.Errorf("failed to parse app probe: %w", err)
	}
	return st, nil
}

func (b *darwinDesktopBackend) ActivateApp(ctx context.Context, bundleID, appName string) error {
	cBid := C.CString(bundleID)
	cName := C.CString(appName)
	defer C.free(unsafe.Pointer(cBid))
	defer C.free(unsafe.Pointer(cName))

	if C.opsdeck_activate_app(cBid, cName) != 0 {
		return nil
	}
	return defaultActivateMacApp(ctx, bundleID, appName)
}

func (b *darwinDesktopBackend) ObserveUI(ctx context.Context, targetPID, maxElements, maxDepth int) (ObserveUIResult, error) {
	cStr := C.opsdeck_observe_ui_json(C.int(targetPID), C.int(maxElements), C.int(maxDepth))
	defer C.free(unsafe.Pointer(cStr))
	raw := C.GoString(cStr)

	var res ObserveUIResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return ObserveUIResult{}, fmt.Errorf("failed to parse AX UI snapshot: %w", err)
	}
	if !res.AccessibilityTrusted {
		res.OK = false
		res.Note = "Accessibility permission not granted for opsdeck-agent in System Settings -> Privacy & Security -> Accessibility. Grant permission or use desktop_observe_screen."
	}
	res.TreeHash = computeUITreeHash(res)
	return res, nil
}

func (b *darwinDesktopBackend) Click(x, y float64, clickCount int, rightButton bool) error {
	rb := 0
	if rightButton {
		rb = 1
	}
	C.opsdeck_mouse_click(C.double(x), C.double(y), C.int(clickCount), C.int(rb))
	return nil
}

func (b *darwinDesktopBackend) Drag(x1, y1, x2, y2 float64) error {
	C.opsdeck_mouse_drag(C.double(x1), C.double(y1), C.double(x2), C.double(y2))
	return nil
}

func (b *darwinDesktopBackend) Scroll(x, y float64, moveFirst bool, dx, dy int) error {
	mf := 0
	if moveFirst {
		mf = 1
	}
	C.opsdeck_scroll(C.double(x), C.double(y), C.int(mf), C.int(dx), C.int(dy))
	return nil
}

func (b *darwinDesktopBackend) TypeText(text string) error {
	if text == "" {
		return nil
	}
	units := utf16.Encode([]rune(text))
	if len(units) == 0 {
		return nil
	}
	C.opsdeck_type_utf16((*C.uint16_t)(unsafe.Pointer(&units[0])), C.int(len(units)))
	return nil
}

func (b *darwinDesktopBackend) KeyChord(chord []string) error {
	keycode, flags, err := keyChordToCodeAndFlags(chord)
	if err != nil {
		return err
	}
	defer C.opsdeck_release_modifiers()
	C.opsdeck_key_chord(C.int(keycode), C.uint64_t(flags))
	return nil
}

func (b *darwinDesktopBackend) ReleaseModifiers() {
	C.opsdeck_release_modifiers()
}

func (b *darwinDesktopBackend) CaptureScreenJPEG(ctx context.Context, roi *NormalizedRect) (ObserveScreenResult, error) {
	sw, sh := b.DisplayBounds()
	winList, _ := b.ListWindows(ctx)

	var windowTitle string
	for _, w := range winList.Windows {
		if w.IsFrontmost && strings.TrimSpace(w.Title) != "" {
			windowTitle = w.Title
			break
		}
	}

	tmpDir := os.TempDir()
	token := newJobID()
	pngPath := filepath.Join(tmpDir, "opsdeck_obs_"+token+".png")
	jpgPath := filepath.Join(tmpDir, "opsdeck_obs_"+token+".jpg")
	defer func() {
		_ = os.Remove(pngPath)
		_ = os.Remove(jpgPath)
	}()

	capCtx, cancelCap := context.WithTimeout(ctx, 12*time.Second)
	defer cancelCap()

	capArgs := []string{"-x", "-t", "png"}
	if roi != nil && roi.W > 0 && roi.H > 0 {
		rx := math.Max(0, math.Min(sw-1, roi.X*sw))
		ry := math.Max(0, math.Min(sh-1, roi.Y*sh))
		rw := math.Max(16, math.Min(sw-rx, roi.W*sw))
		rh := math.Max(16, math.Min(sh-ry, roi.H*sh))
		capArgs = append(capArgs, "-R", fmt.Sprintf("%d,%d,%d,%d", int(math.Round(rx)), int(math.Round(ry)), int(math.Round(rw)), int(math.Round(rh))))
	}
	capArgs = append(capArgs, pngPath)

	if out, err := exec.CommandContext(capCtx, "/usr/sbin/screencapture", capArgs...).CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return ObserveScreenResult{}, fmt.Errorf("screencapture failed (%s). Ensure Screen Recording permission is granted for opsdeck-agent", msg)
	}

	sipsCtx, cancelSips := context.WithTimeout(ctx, 12*time.Second)
	defer cancelSips()

	var origW int
	if infoOut, err := exec.CommandContext(sipsCtx, "/usr/bin/sips", "-g", "pixelWidth", pngPath).CombinedOutput(); err == nil {
		if m := sipsWidthRe.FindStringSubmatch(string(infoOut)); len(m) == 2 {
			origW, _ = strconv.Atoi(m[1])
		}
	}

	sipsArgs := []string{}
	if origW > 1280 || origW == 0 {
		sipsArgs = append(sipsArgs, "--resampleWidth", "1280")
	}
	sipsArgs = append(sipsArgs, "-s", "format", "jpeg", "-s", "formatOptions", "75", pngPath, "--out", jpgPath)
	if out, err := exec.CommandContext(sipsCtx, "/usr/bin/sips", sipsArgs...).CombinedOutput(); err != nil {
		return ObserveScreenResult{}, fmt.Errorf("sips resize/compress failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	jpgBytes, err := os.ReadFile(jpgPath)
	if err != nil {
		return ObserveScreenResult{}, err
	}
	if len(jpgBytes) == 0 || len(jpgBytes) > 3<<20 {
		return ObserveScreenResult{}, fmt.Errorf("captured JPEG invalid or exceeds 3 MiB (%d bytes)", len(jpgBytes))
	}

	var width, height int
	if infoOut, err := exec.CommandContext(sipsCtx, "/usr/bin/sips", "-g", "pixelWidth", "-g", "pixelHeight", jpgPath).CombinedOutput(); err == nil {
		infoStr := string(infoOut)
		if m := sipsWidthRe.FindStringSubmatch(infoStr); len(m) == 2 {
			width, _ = strconv.Atoi(m[1])
		}
		if m := sipsHeightRe.FindStringSubmatch(infoStr); len(m) == 2 {
			height, _ = strconv.Atoi(m[1])
		}
	}

	return ObserveScreenResult{
		OK:                     true,
		MediaBase64:            base64.StdEncoding.EncodeToString(jpgBytes),
		MimeType:               "image/jpeg",
		Width:                  width,
		Height:                 height,
		FrontmostApp:           winList.FrontmostApp,
		FrontmostBundleID:      winList.FrontmostBundleID,
		WindowTitle:            windowTitle,
		ScreenWidth:            sw,
		ScreenHeight:           sh,
		ScreenRecordingTrusted: winList.ScreenRecordingTrusted,
		VisionOnly:             true,
	}, nil
}

const (
	cgFlagShift     uint64 = 0x00020000
	cgFlagControl   uint64 = 0x00040000
	cgFlagAlternate uint64 = 0x00080000
	cgFlagCommand   uint64 = 0x00100000
	cgFlagSecondary uint64 = 0x00800000
)

var macKeycodes = map[string]int{
	"a": 0x00, "s": 0x01, "d": 0x02, "f": 0x03, "h": 0x04, "g": 0x05,
	"z": 0x06, "x": 0x07, "c": 0x08, "v": 0x09, "b": 0x0B, "q": 0x0C,
	"w": 0x0D, "e": 0x0E, "r": 0x0F, "y": 0x10, "t": 0x11,
	"1": 0x12, "2": 0x13, "3": 0x14, "4": 0x15, "6": 0x16, "5": 0x17,
	"=": 0x18, "equal": 0x18, "plus": 0x18,
	"9": 0x19, "7": 0x1A, "-": 0x1B, "minus": 0x1B, "8": 0x1C, "0": 0x1D,
	"]": 0x1E, "o": 0x1F, "u": 0x20, "[": 0x21, "i": 0x22, "p": 0x23,
	"return": 0x24, "enter": 0x24,
	"l": 0x25, "j": 0x26, "'": 0x27, "quote": 0x27, "k": 0x28,
	";": 0x29, "semicolon": 0x29, "\\": 0x2A, "backslash": 0x2A,
	",": 0x2B, "comma": 0x2B, "/": 0x2C, "slash": 0x2C,
	"n": 0x2D, "m": 0x2E, ".": 0x2F, "period": 0x2F,
	"tab": 0x30, "space": 0x31, " ": 0x31,
	"`": 0x32, "grave": 0x32,
	"backspace": 0x33, "delete": 0x33,
	"escape": 0x35, "esc": 0x35,
	"f1": 0x7A, "f2": 0x78, "f3": 0x63, "f4": 0x76, "f5": 0x60, "f6": 0x61,
	"f7": 0x62, "f8": 0x64, "f9": 0x65, "f10": 0x6D, "f11": 0x67, "f12": 0x6F,
	"home": 0x73, "pageup": 0x74, "forwarddelete": 0x75, "del": 0x75,
	"end": 0x77, "pagedown": 0x79,
	"left": 0x7B, "arrowleft": 0x7B,
	"right": 0x7C, "arrowright": 0x7C,
	"down": 0x7D, "arrowdown": 0x7D,
	"up": 0x7E, "arrowup": 0x7E,
}

func keyChordToCodeAndFlags(chord []string) (int, uint64, error) {
	if len(chord) == 0 {
		return 0, 0, errors.New("chord is required for key action")
	}
	var flags uint64
	keyCode := -1
	for _, raw := range chord {
		tok := strings.ToLower(strings.TrimSpace(raw))
		if tok == "" {
			continue
		}
		switch tok {
		case "command", "cmd", "meta", "super":
			flags |= cgFlagCommand
		case "shift":
			flags |= cgFlagShift
		case "option", "opt", "alt":
			flags |= cgFlagAlternate
		case "control", "ctrl":
			flags |= cgFlagControl
		case "fn":
			flags |= cgFlagSecondary
		default:
			code, ok := macKeycodes[tok]
			if !ok {
				return 0, 0, fmt.Errorf("unsupported key token %q in chord", raw)
			}
			keyCode = code
		}
	}
	if keyCode < 0 {
		return 0, 0, errors.New("chord must include a non-modifier key (e.g. [\"Command\",\"L\"] or [\"Return\"])")
	}
	return keyCode, flags, nil
}
