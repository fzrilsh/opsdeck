//go:build darwin

package main

import (
	"context"
	"testing"
)

func TestDarwinDesktopBridgeJSONParsing(t *testing.T) {
	ctx := context.Background()
	b := &darwinDesktopBackend{}

	winRes, err := b.ListWindows(ctx)
	if err != nil {
		t.Fatalf("ListWindows failed: %v", err)
	}
	if winRes.FrontmostApp == "" {
		t.Fatalf("expected non-empty frontmostApp from ListWindows, got %+v", winRes)
	}

	probeRes, err := b.ProbeApp(ctx, "com.apple.finder", "Finder")
	if err != nil {
		t.Fatalf("ProbeApp failed: %v", err)
	}
	if probeRes.FrontmostName == "" {
		t.Fatalf("expected non-empty FrontmostName from ProbeApp, got %+v", probeRes)
	}

	obsRes, err := b.ObserveUI(ctx, 0, 30, 12)
	if err != nil {
		t.Fatalf("ObserveUI failed: %v", err)
	}
	if obsRes.FrontmostApp == "" {
		t.Fatalf("expected non-empty frontmostApp from ObserveUI, got %+v", obsRes)
	}

	if !winRes.ScreenLocked && (winRes.FrontmostApp == "loginwindow" || probeRes.FrontmostName == "loginwindow" || obsRes.FrontmostApp == "loginwindow") {
		t.Fatalf("expected non-loginwindow frontmost app when screenLocked=false, got win=%q probe=%q obs=%q",
			winRes.FrontmostApp, probeRes.FrontmostName, obsRes.FrontmostApp)
	}

	missingRes, err := b.ProbeApp(ctx, "com.opsdeck.nonexistent.testapp", "NonExistentOpsDeckTestApp")
	if err != nil {
		t.Fatalf("ProbeApp missing failed: %v", err)
	}
	if missingRes.Running {
		t.Fatalf("expected nonexistent app to report Running=false, got %+v", missingRes)
	}
}
