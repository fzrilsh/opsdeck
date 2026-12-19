//go:build !darwin && !windows

package main

import (
	"context"
	"errors"
)

func desktopPermissionStatus() (axTrusted bool, screenRecordingTrusted bool) {
	return false, false
}

type stubDesktopBackend struct{}

func newDefaultDesktopBackend() desktopBackend {
	return &stubDesktopBackend{}
}

func (s *stubDesktopBackend) Permissions() (bool, bool) {
	return false, false
}

func (s *stubDesktopBackend) DisplayBounds() (float64, float64) {
	return 1440, 900
}

func (s *stubDesktopBackend) MouseLocation() (float64, float64) {
	return 0, 0
}

func (s *stubDesktopBackend) ListWindows(ctx context.Context) (WindowsListResult, error) {
	return WindowsListResult{}, errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) ProbeApp(ctx context.Context, bundleID, appName string) (macAppWindowState, error) {
	return macAppWindowState{}, errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) ActivateApp(ctx context.Context, bundleID, appName string) error {
	return errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) ObserveUI(ctx context.Context, targetPID, maxElements, maxDepth int) (ObserveUIResult, error) {
	return ObserveUIResult{}, errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) Click(x, y float64, clickCount int, rightButton bool) error {
	return errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) Drag(x1, y1, x2, y2 float64) error {
	return errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) Scroll(x, y float64, moveFirst bool, dx, dy int) error {
	return errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) TypeText(text string) error {
	return errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) KeyChord(chord []string) error {
	return errors.New("desktop automation is only supported on macOS (darwin)")
}

func (s *stubDesktopBackend) ReleaseModifiers() {}

func (s *stubDesktopBackend) CaptureScreenJPEG(ctx context.Context, roi *NormalizedRect) (ObserveScreenResult, error) {
	return ObserveScreenResult{}, errors.New("desktop automation is only supported on macOS (darwin)")
}
