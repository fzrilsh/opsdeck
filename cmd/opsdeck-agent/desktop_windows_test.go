//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"
)

func TestWindowsABIStructSizes(t *testing.T) {
	if got := unsafe.Sizeof(winInput{}); got != 40 {
		t.Fatalf("expected winInput size 40 bytes on 64-bit Windows, got %d", got)
	}
	if got := unsafe.Sizeof(comVariant{}); got != 24 {
		t.Fatalf("expected comVariant size 24 bytes on 64-bit Windows, got %d", got)
	}
	if got := unsafe.Sizeof(winBitmapInfoHeader{}); got != 40 {
		t.Fatalf("expected winBitmapInfoHeader size 40 bytes, got %d", got)
	}
	if got := unsafe.Sizeof(winRect{}); got != 16 {
		t.Fatalf("expected winRect size 16 bytes, got %d", got)
	}
	if got := unsafe.Sizeof(winPoint{}); got != 8 {
		t.Fatalf("expected winPoint size 8 bytes, got %d", got)
	}
}

func TestWinControlTypeToRole(t *testing.T) {
	cases := []struct {
		id          int32
		wantRole    string
		interactive bool
	}{
		{50000, "Button", true},
		{50004, "TextField", true},
		{50005, "Link", true},
		{50012, "ProgressIndicator", false},
		{50019, "TabItem", true},
		{50020, "StaticText", false},
		{50032, "Window", false},
	}
	for _, tc := range cases {
		role, inter := winControlTypeToRole(tc.id)
		if role != tc.wantRole || inter != tc.interactive {
			t.Fatalf("controlType %d: got (%q, %v), want (%q, %v)", tc.id, role, inter, tc.wantRole, tc.interactive)
		}
	}
}

func TestWinKeyNameToVK(t *testing.T) {
	cases := []struct {
		name  string
		want  uint16
		isMod bool
		ok    bool
	}{
		{"Control", 0x11, true, true},
		{"Ctrl", 0x11, true, true},
		{"Shift", 0x10, true, true},
		{"Alt", 0x12, true, true},
		{"Win", 0x5B, true, true},
		{"Enter", 0x0D, false, true},
		{"Escape", 0x1B, false, true},
		{"l", 'L', false, true},
		{"F4", 0x73, false, true},
		{"0", '0', false, true},
		{"unknownkey99", 0, false, false},
	}
	for _, tc := range cases {
		vk, isMod, ok := winKeyNameToVK(tc.name)
		if vk != tc.want || isMod != tc.isMod || ok != tc.ok {
			t.Fatalf("key %q: got (0x%x, %v, %v), want (0x%x, %v, %v)", tc.name, vk, isMod, ok, tc.want, tc.isMod, tc.ok)
		}
	}
}

func TestNormalizeWinMouseCoord(t *testing.T) {
	nx, ny := normalizeWinMouseCoord(0, 0, 0, 0, 1920, 1080)
	if nx != 0 || ny != 0 {
		t.Fatalf("expected (0, 0), got (%d, %d)", nx, ny)
	}
	nx, ny = normalizeWinMouseCoord(1919, 1079, 0, 0, 1920, 1080)
	if nx != 65535 || ny != 65535 {
		t.Fatalf("expected (65535, 65535), got (%d, %d)", nx, ny)
	}
	// Multi-monitor negative origin
	nx, ny = normalizeWinMouseCoord(-1920, 0, -1920, 0, 3840, 1080)
	if nx != 0 || ny != 0 {
		t.Fatalf("expected negative origin mapped to (0, 0), got (%d, %d)", nx, ny)
	}
	nx, ny = normalizeWinMouseCoord(1919, 1079, -1920, 0, 3840, 1080)
	if nx != 65535 || ny != 65535 {
		t.Fatalf("expected far edge mapped to (65535, 65535), got (%d, %d)", nx, ny)
	}
}

func TestParseAndMatchStartApps(t *testing.T) {
	// Single JSON object returned by ConvertTo-Json when only 1 app matches.
	singleRaw := []byte(`{"Name":"VoxiType","AppID":"com.voxitype.app"}`)
	singleList, err := parseStartAppsJSON(singleRaw)
	if err != nil || len(singleList) != 1 || singleList[0].AppID != "com.voxitype.app" {
		t.Fatalf("expected single start app parsed, got %+v (err=%v)", singleList, err)
	}

	// Array JSON output.
	arrRaw := []byte(`[
		{"Name":"Google Chrome","AppID":"Chrome"},
		{"Name":"VoxiType","AppID":"com.voxitype.app"},
		{"Name":"Microsoft Teams","AppID":"MSTeams_8wekyb3d8bbwe!MSTeams"}
	]`)
	apps, err := parseStartAppsJSON(arrRaw)
	if err != nil || len(apps) != 3 {
		t.Fatalf("expected 3 apps parsed, got %+v (err=%v)", apps, err)
	}

	// Exact name (case-insensitive)
	if app, ok := matchStartApp(apps, "voxitype"); !ok || app.AppID != "com.voxitype.app" {
		t.Fatalf("expected voxitype -> com.voxitype.app, got (%+v, %v)", app, ok)
	}
	// Exact AppID
	if app, ok := matchStartApp(apps, "com.voxitype.app"); !ok || app.Name != "VoxiType" {
		t.Fatalf("expected AppID match VoxiType, got (%+v, %v)", app, ok)
	}
	// Normalized substring
	if app, ok := matchStartApp(apps, "chrome"); !ok || app.AppID != "Chrome" {
		t.Fatalf("expected substring chrome -> Chrome, got (%+v, %v)", app, ok)
	}
	if _, ok := matchStartApp(apps, "nonexistent-app-xyz"); ok {
		t.Fatalf("expected no match for nonexistent app")
	}
}

func TestFindMatchingShortcutInDirs(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "Tools")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	lnk := filepath.Join(sub, "VoxiType.lnk")
	if err := os.WriteFile(lnk, []byte("mock"), 0o644); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(dir, "Google Chrome.lnk")
	if err := os.WriteFile(partial, []byte("mock"), 0o644); err != nil {
		t.Fatal(err)
	}

	gotPath, gotName, ok := findMatchingShortcutInDirs([]string{dir}, "voxitype")
	if !ok || gotPath != lnk || gotName != "VoxiType" {
		t.Fatalf("expected exact shortcut %q, got (%q, %q, %v)", lnk, gotPath, gotName, ok)
	}
	gotPath, _, ok = findMatchingShortcutInDirs([]string{dir}, "chrome")
	if !ok || gotPath != partial {
		t.Fatalf("expected partial shortcut %q, got (%q, %v)", partial, gotPath, ok)
	}
	if _, _, ok := findMatchingShortcutInDirs([]string{dir}, "doesnotexist"); ok {
		t.Fatalf("expected no shortcut match")
	}
}

func TestIsWinExtendedVK(t *testing.T) {
	for _, vk := range []uint16{0x5B, 0x5C, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28, 0x2D, 0x2E, 0xA3, 0xA5} {
		if !isWinExtendedVK(vk) {
			t.Fatalf("expected VK 0x%x to be extended", vk)
		}
	}
	for _, vk := range []uint16{'D', 'A', 0x11, 0x10, 0x12, 0x0D, 0x1B} {
		if isWinExtendedVK(vk) {
			t.Fatalf("expected VK 0x%x not to be extended", vk)
		}
	}
}
