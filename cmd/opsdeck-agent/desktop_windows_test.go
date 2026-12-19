//go:build windows

package main

import (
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
